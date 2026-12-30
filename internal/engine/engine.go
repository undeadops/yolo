// Package engine runs one conversation turn: load history, stream the model's
// answer (running tools along the way), and save the new messages.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/instructions"
	"github.com/undeadops/yolo/internal/local"
	"github.com/undeadops/yolo/internal/mcp"
	"github.com/undeadops/yolo/internal/provider"
	"github.com/undeadops/yolo/internal/session"
	"github.com/undeadops/yolo/internal/skills"
	"github.com/undeadops/yolo/internal/snapshot"
	"github.com/undeadops/yolo/internal/tools"
)

const (
	defaultMaxSteps = 50
	// requestOverhead leaves room for the system prompt, tool schemas and reply.
	requestOverhead = 3000
	// contextFill is the share of the window history may use.
	contextFillPercent = 75
)

type Engine struct {
	Config    *config.Config
	Workspace *tools.Workspace
	Store     *session.Store
	MCP       *mcp.Manager // optional; its tools join the built-in ones
	Activity  Activity     // optional; told when turns start and end
	// AgentDone, when set, is called each time a background sub-agent finishes.
	AgentDone func()

	board jobBoard // background sub-agents

	// changes records the files the tools change, so a turn can be undone.
	changes snapshot.Recorder

	limitMu  sync.Mutex
	limiters map[string]*provider.Limiter // per provider id; nil entries mean no limit

	// Models remembers what servers report about their models (context
	// window, vision). Created on first use if nil.
	Models *provider.Catalog
	once   sync.Once
}

func (e *Engine) catalog() *provider.Catalog {
	e.once.Do(func() {
		if e.Models == nil {
			e.Models = provider.NewCatalog()
		}
	})
	return e.Models
}

// Vision reports whether a model accepts images. known is false when nothing
// says: a local server that does not report model types and no `vision`
// setting in the config. Claude models take images. Like ContextWindow it
// never blocks, and starts a background lookup when it has to guess.
func (e *Engine) Vision(modelRef string) (supported, known bool) {
	providerID, modelID, err := config.ParseModelRef(modelRef)
	if err != nil {
		return false, false
	}
	pcfg, ok := e.Config.Provider[providerID]
	if !ok {
		return false, false
	}
	if v := e.Config.ModelHints(providerID, modelID).Vision; v != nil {
		return *v, true
	}
	if pcfg.Type == config.TypeAnthropic {
		return true, true
	}
	if info, ok := e.catalog().Info(providerID, modelID); ok && info.VisionKnown {
		return info.Vision, true
	}
	e.catalog().RefreshAsync(providerID, pcfg)
	return false, false
}

// ContextWindow returns the model's context window in tokens, or 0 when it is
// not known yet. A window set in the config wins; otherwise it is what the
// server reports. It never blocks: an unknown window starts a background
// lookup, and the catalog's update callback fires when the answer arrives.
func (e *Engine) ContextWindow(modelRef string) int {
	providerID, modelID, err := config.ParseModelRef(modelRef)
	if err != nil {
		return 0
	}
	if n := e.Config.ModelHints(providerID, modelID).ContextTokens; n > 0 {
		return n
	}
	if info, ok := e.catalog().Info(providerID, modelID); ok {
		return info.ContextTokens
	}
	if p, ok := e.Config.Provider[providerID]; ok {
		e.catalog().RefreshAsync(providerID, p)
	}
	return 0
}

// Activity is told what the engine is doing, so something outside yolo (the
// herdr terminal multiplexer) can show it. Every method is optional to act on.
type Activity interface {
	Working()
	Idle()
	Session(sessionID, modelRef string)
}

// begin marks the engine busy and returns the function that marks it idle.
func (e *Engine) begin() func() {
	if e.Activity == nil {
		return func() {}
	}
	e.Activity.Working()
	return e.Activity.Idle
}

func (e *Engine) noteSession(sessionID, modelRef string) {
	if e.Activity != nil && sessionID != "" {
		e.Activity.Session(sessionID, modelRef)
	}
}

// Events are optional callbacks fired while a turn runs.
type Events struct {
	Notice      func(text string)
	Text        func(delta string)
	ToolCall    func(name, input string)
	ModelSwitch func(from, to string)
	// Waiting is told when a request has gone to the model and nothing has come
	// back yet (true), and when the first of the reply arrives (false). A local
	// model that is still loading can keep a request waiting for minutes.
	Waiting func(waiting bool)
	// WaitHint is called once if a wait outlasts slowWait, with the server's
	// own explanation (it is loading the model, or it is reading the prompt),
	// or "" when the server does not say.
	WaitHint func(hint string)
	// Steered is called when n messages from Turn.Steer have been delivered to
	// the model, in the order they were queued.
	Steered func(n int)
}

type Turn struct {
	SessionID string // empty starts a new session
	ModelRef  string // provider/model
	Prompt    string
	Images    []fantasy.FilePart // attached to the prompt
	// Steer, when set, holds messages typed while the turn runs; they reach the
	// model at the next step boundary. See Steering.
	Steer *Steering
}

type Result struct {
	SessionID string
	// ContextTokens is how much of the context window the conversation now
	// uses: the provider's count for the last request when it reports one,
	// otherwise an estimate.
	ContextTokens int
}

// Run executes the turn. New messages are saved only if the turn succeeds.
func (e *Engine) Run(ctx context.Context, t Turn, ev Events) (Result, error) {
	defer e.begin()()
	providerID, modelID, err := config.ParseModelRef(t.ModelRef)
	if err != nil {
		return Result{}, err
	}
	pcfg, ok := e.Config.Provider[providerID]
	if !ok {
		return Result{}, fmt.Errorf("unknown provider %q", providerID)
	}
	model, err := e.languageModel(ctx, t.ModelRef)
	if err != nil {
		return Result{}, err
	}

	live, err := e.loadHistory(t, ev)
	if err != nil {
		return Result{}, err
	}
	hints := e.Config.ModelHints(providerID, modelID)
	e.catalog().Refresh(ctx, providerID, pcfg) // a few seconds at most, once
	window := e.ContextWindow(t.ModelRef)
	if vision, known := e.Vision(t.ModelRef); known && !vision {
		if len(t.Images) > 0 {
			return Result{SessionID: t.SessionID}, fmt.Errorf("%s does not accept images; pick a vision model with /model", t.ModelRef)
		}
		live = live.withoutImages()
	}
	live = e.pruneIfFull(t.SessionID, providerID, t.Prompt, live, window)
	live = e.compactIfFull(ctx, t, live, model, window, ev)
	history := fitHistory(live.messages(), t.Prompt, window, ev)
	maxSteps := hints.MaxSteps
	if maxSteps <= 0 {
		maxSteps = defaultMaxSteps
	}
	if e.Workspace.Seen == nil {
		e.Workspace.Seen = tools.NewSeenFiles()
	}
	ws := *e.Workspace
	ws.MaxOutput = hints.ToolOutputBytes
	ws.Changes = &e.changes
	allSkills := e.Skills()
	modelSkills := skills.ForModel(allSkills)
	ws.ReadRoots = skillRoots(allSkills)
	agentTools := ws.All()
	if e.MCP != nil {
		agentTools = append(agentTools, e.MCP.Tools(ws.Approver, &ws)...)
	}
	var promptHints []string
	if len(modelSkills) > 0 {
		agentTools = append(agentTools, e.skillTool(modelSkills))
		promptHints = append(promptHints, skills.Format(modelSkills))
	}
	if _, ok := e.consultAgent(); ok {
		agentTools = append(agentTools, e.consultTool(turnState{modelRef: t.ModelRef, prompt: t.Prompt, live: live, ws: &ws}))
		promptHints = append(promptHints, consultHint)
	}
	if len(e.delegates()) > 0 {
		agentTools = append(agentTools, e.delegateTool(turnState{modelRef: t.ModelRef, prompt: t.Prompt, live: live, ws: &ws}, ev), e.awaitTool())
		promptHints = append(promptHints, e.delegateHint())
	}
	var steer *steerer
	if t.Steer != nil {
		steer = &steerer{queue: t.Steer, ev: ev}
	}
	agent := fantasy.NewAgent(model, append([]fantasy.AgentOption{
		fantasy.WithSystemPrompt(SystemPrompt(e.Workspace, time.Now(), instructions.Format(e.Instructions()), promptHints...)),
		fantasy.WithTools(agentTools...),
		fantasy.WithRepairToolCall(local.RepairToolCall),
		fantasy.WithStopConditions(fantasy.StepCountIs(maxSteps)),
	}, e.stepOptions(providerID, steer, e.newMidTurn(model, window, len(history), ev))...)...)
	slow := newSlowWait(
		func() string { return e.loadHint(ctx, t.ModelRef) },
		func(hint string) {
			if ev.WaitHint != nil {
				ev.WaitHint(hint)
			}
		})
	defer slow.stop()
	waiting := func(on bool) {
		if on {
			slow.start()
		} else {
			slow.stop()
		}
		if ev.Waiting != nil {
			ev.Waiting(on)
		}
	}
	awaiting := false // each step is a request: waiting from its start to its first output
	result, err := agent.Stream(ctx, fantasy.AgentStreamCall{
		Prompt:   t.Prompt,
		Files:    t.Images,
		Messages: history,
		OnStepStart: func(int) error {
			awaiting = true
			waiting(true)
			return nil
		},
		OnChunk: func(fantasy.StreamPart) error {
			if awaiting {
				awaiting = false
				waiting(false)
			}
			return nil
		},
		OnTextDelta: func(_, text string) error {
			if ev.Text != nil {
				ev.Text(text)
			}
			return nil
		},
		OnToolCall: func(tc fantasy.ToolCallContent) error {
			if ev.ToolCall != nil {
				ev.ToolCall(tc.ToolName, tc.Input)
			}
			return nil
		},
	})
	if awaiting {
		waiting(false) // the request failed or was cancelled before any reply
	}
	if err != nil {
		e.keepChanges(t.SessionID) // a cancelled turn may already have edited files
		return Result{SessionID: t.SessionID}, err
	}
	if len(result.Steps) >= maxSteps && endedOnToolCalls(result) {
		notify(ev, fmt.Sprintf("stopped after %d steps; send another message to continue", maxSteps))
	}
	var injected []injection
	if steer != nil {
		injected = steer.done
	}
	res, err := e.save(t, result, injected)
	e.keepChanges(res.SessionID)
	if err == nil {
		e.noteSession(res.SessionID, t.ModelRef)
	}
	return res, err
}

// fitHistory drops old turns when the model's context window is known and the
// history would not fit. Stored history is untouched.
func fitHistory(history []fantasy.Message, prompt string, window int, ev Events) []fantasy.Message {
	if window <= 0 {
		return history
	}
	budget := window*contextFillPercent/100 - requestOverhead - len(prompt)/4
	kept, dropped := local.TrimHistory(history, max(budget, 0))
	if dropped > 0 {
		notify(ev, fmt.Sprintf("context window is small: left out the %d oldest messages", dropped))
	}
	return kept
}

func endedOnToolCalls(result *fantasy.AgentResult) bool {
	if len(result.Steps) == 0 {
		return false
	}
	return len(result.Steps[len(result.Steps)-1].Response.Content.ToolCalls()) > 0
}

func notify(ev Events, text string) {
	if ev.Notice != nil {
		ev.Notice(text)
	}
}

// languageModel builds the model behind a provider/model reference.
func (e *Engine) languageModel(ctx context.Context, modelRef string) (fantasy.LanguageModel, error) {
	providerID, modelID, err := config.ParseModelRef(modelRef)
	if err != nil {
		return nil, err
	}
	pcfg, ok := e.Config.Provider[providerID]
	if !ok {
		return nil, fmt.Errorf("unknown provider %q", providerID)
	}
	p, err := provider.New(pcfg, e.limiter(providerID))
	if err != nil {
		return nil, err
	}
	return p.LanguageModel(ctx, modelID)
}

func (e *Engine) loadHistory(t Turn, ev Events) (liveHistory, error) {
	if t.SessionID == "" {
		return liveHistory{}, nil
	}
	info, err := e.Store.Get(t.SessionID)
	if err != nil {
		return liveHistory{}, err
	}
	if info.Model != t.ModelRef && ev.ModelSwitch != nil {
		ev.ModelSwitch(info.Model, t.ModelRef)
	}
	return e.loadLive(t.SessionID)
}

// compactIfFull summarizes older turns when the conversation is near the
// model's limit. If the summary cannot be made, the turn goes ahead and the
// oldest turns are left out of the request instead (see fitHistory).
func (e *Engine) compactIfFull(ctx context.Context, t Turn, live liveHistory, model fantasy.LanguageModel, window int, ev Events) liveHistory {
	if t.SessionID == "" || !e.shouldCompact(live, t.Prompt, window) {
		return live
	}
	at, keep := e.Config.Compact.Thresholds()
	notify(ev, fmt.Sprintf("context is about %d%% full (limit %d%%): summarizing earlier messages…", live.used(t.Prompt)*100/window, at))
	res, did, err := e.compact(ctx, t.SessionID, live, model, window, window*keep/100)
	switch {
	case err != nil:
		notify(ev, "could not summarize ("+firstLine(err.Error())+"); leaving out the oldest turns instead")
		return live
	case !did:
		return live
	}
	notify(ev, fmt.Sprintf("summarized %d earlier messages; the conversation is now about %d tokens", res.Summarized, res.ContextTokens))
	fresh, err := e.loadLive(t.SessionID)
	if err != nil {
		return live
	}
	return fresh
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

func (e *Engine) save(t Turn, result *fantasy.AgentResult, injected []injection) (Result, error) {
	id := t.SessionID
	if id == "" {
		var err error
		if id, err = e.Store.Create(t.ModelRef, e.Workspace.Root, t.Prompt); err != nil {
			return Result{}, err
		}
	}
	msgs := []fantasy.Message{fantasy.NewUserMessage(t.Prompt, t.Images...)}
	for i, step := range result.Steps {
		for _, in := range injected { // a steering message goes where the model first saw it
			if in.beforeStep == i {
				msgs = append(msgs, fantasy.NewUserMessage(in.text))
			}
		}
		msgs = append(msgs, step.Messages...)
	}
	if err := e.Store.Append(id, t.ModelRef, msgs); err != nil {
		return Result{SessionID: id}, err
	}
	recordUsage(id, result)
	tokens := e.contextTokens(id, result)
	_ = e.Store.SetContextTokens(id, tokens)
	return Result{SessionID: id, ContextTokens: tokens}, nil
}

func (e *Engine) contextTokens(id string, result *fantasy.AgentResult) int {
	if n := len(result.Steps); n > 0 {
		u := result.Steps[n-1].Usage
		if used := u.InputTokens + u.CacheReadTokens + u.CacheCreationTokens + u.OutputTokens; used > 0 {
			return int(used)
		}
	}
	return e.EstimateSessionTokens(id)
}

// EstimateSessionTokens roughly sizes what a session would send now: its
// summary, if it has one, the messages after it, and the system prompt and
// tool schemas. When the provider counted the session's last request, that
// count wins if it is larger. 0 if the session cannot be read.
func (e *Engine) EstimateSessionTokens(id string) int {
	if id == "" {
		return 0
	}
	live, err := e.loadLive(id)
	if err != nil {
		return 0
	}
	return live.used("")
}

// Instructions returns the AGENTS.md and CLAUDE.md files that apply now. They
// are read on every turn, so edits take effect without restarting.
func (e *Engine) Instructions() []instructions.File {
	home, _ := os.UserHomeDir()
	return instructions.Load(e.Workspace.Root, home)
}

// SystemPrompt tells the model where it is and that it can act, so it uses
// its tools instead of asking the user to run commands.
func SystemPrompt(ws *tools.Workspace, now time.Time, standing string, hints ...string) string {
	var b strings.Builder
	b.WriteString("You are yolo, a terse coding assistant running in the user's terminal. ")
	b.WriteString("You can read and change files and run shell commands on their machine through your tools. ")
	b.WriteString("When a question depends on the machine or project (the working directory, files, git state, command output), use a tool to find out; never ask the user to run a command you can run yourself, and never claim you lack access.\n\n")
	fmt.Fprintf(&b, "Working directory: %s\n", ws.Root)
	if len(ws.ExtraRoots) > 0 {
		fmt.Fprintf(&b, "Also allowed: %s\n", strings.Join(ws.ExtraRoots, ", "))
	}
	fmt.Fprintf(&b, "Platform: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&b, "Date: %s\n\n", now.Format("2006-01-02"))
	b.WriteString("Relative paths resolve against the working directory. Writes, edits and shell commands ask the user for approval; if one is denied, do not retry it, ask what they would like instead. Keep answers short.\n\n")
	b.WriteString("Working in codebases:\n")
	b.WriteString("- Match the structure, naming, style and patterns of the surrounding code.\n")
	b.WriteString("- Match the surrounding comment density: where the code has none, add none. Comment only behavior that is not obvious from the code.\n")
	b.WriteString("- Treat unfamiliar files and changes as the user's work in progress. Investigate (read the file, check git status or diff) before deleting or overwriting them.\n")
	b.WriteString("- Instructions from the user or the project take precedence over these defaults.")
	if ws.Asker != nil {
		b.WriteString("\n\nWhenever you need an answer from the user before you can continue (a decision, a missing detail, a confirmation), call the ask_user tool. Do not write the question in your reply and stop: the user answers ask_user questions in a dedicated prompt, and you continue in the same turn. Ask one question per call, with short options when the likely answers are known (the user can still type their own). If a request is ambiguous in a way that changes what you would do, ask first instead of guessing. For example, if asked to create a config file with no format or purpose given, call ask_user with a question and options such as json, yaml and env, rather than replying with a list of questions. Do not ask about anything your tools can find out.")
	}
	for _, h := range hints {
		b.WriteString("\n\n" + h)
	}
	if standing != "" {
		b.WriteString("\n\n" + standing)
	}
	return b.String()
}

// FindSession picks the session to continue: an explicit id, the latest in
// cwd when latest is true, or a zero Info for a fresh start.
func FindSession(store *session.Store, id string, latest bool, cwd string) (session.Info, error) {
	switch {
	case id != "":
		return store.Get(id)
	case latest:
		info, err := store.Latest(cwd)
		if errors.Is(err, session.ErrNotFound) {
			return session.Info{}, nil
		}
		return info, err
	}
	return session.Info{}, nil
}

// PrintEvents streams text to out and reports tool calls and model switches on status.
func PrintEvents(out, status io.Writer) Events {
	var (
		mu      sync.Mutex
		started time.Time
		told    bool
	)
	return Events{
		Notice:   func(text string) { fmt.Fprintf(status, "[note] %s\n", text) },
		Text:     func(d string) { io.WriteString(out, d) },
		ToolCall: func(name, input string) { fmt.Fprintf(status, "\n[tool] %s %s\n", name, input) },
		ModelSwitch: func(from, to string) {
			fmt.Fprintf(status, "[model] %s -> %s\n", from, to)
		},
		Waiting: func(waiting bool) {
			mu.Lock()
			defer mu.Unlock()
			if waiting {
				started, told = time.Now(), false
				return
			}
			if told {
				fmt.Fprintf(status, "[note] the model answered after %s\n", time.Since(started).Round(time.Second))
				told = false
			}
		},
		WaitHint: func(hint string) {
			mu.Lock()
			defer mu.Unlock()
			told = true
			if hint == "" {
				hint = "a local model may still be loading"
			}
			fmt.Fprintf(status, "[note] waiting for the model... (%s)\n", hint)
		},
	}
}
