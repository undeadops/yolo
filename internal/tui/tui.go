// Package tui is the interactive terminal UI.
package tui

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/engine"
	"github.com/undeadops/yolo/internal/mcp"
	"github.com/undeadops/yolo/internal/provider"
)

// Messages produced by background work.
type (
	textMsg   string
	toolMsg   struct{ name, input string }
	noticeMsg string
	switchMsg struct{ from, to string }
	doneMsg   struct {
		sessionID     string
		contextTokens int
		err           error
	}
	infoMsg     struct{} // a server reported model details
	consultDone struct {
		res      engine.ConsultResult
		question string
		err      error
	}
	compactDone struct {
		res engine.CompactResult
		err error
	}
	modelsMsg struct {
		models, problems []string
	}
)

type Model struct {
	eng  *engine.Engine
	send func(tea.Msg)

	sessionID string
	modelRef  string
	undoNote  string // told to the model with the next prompt after /undo or /redo

	blocks   []block
	vp       viewport.Model
	plain    []string  // the transcript's lines without colors, for selecting
	sel      selection // text picked with the mouse
	flash    string    // a short note in the status line, until the next key
	input    textarea.Model
	history  inputHistory    // inputs the up arrow recalls
	steer    engine.Steering // messages typed while a turn runs, for the engine to take
	steerQ   []histEntry     // the same messages as shown above the input, until the model has them
	running  bool            // a model turn (not a consult or compaction) is in progress
	width    int
	height   int
	ready    bool
	cancel   context.CancelFunc
	pending  *approvalMsg  // the approval being asked now
	queued   []approvalMsg // others waiting behind it, from sub-agents running at the same time
	picker   *picker
	question *questionState

	pastes     pastes
	images     attachments
	vision     visionState // what the selected model can do, resolved when it was selected
	appr       *Approver   // set by Run; /trust changes what it allows
	md         mdCache
	showTools  bool
	paneOn     bool // the side pane is switched on; it also needs a wide terminal
	paneCached paneKey
	paneRep    engine.ContextReport

	changes       []fileDiff
	changesCached changesKey
	changesKnown  bool
	dirty         bool      // streamed text is waiting to be drawn on the next tick
	frame         int       // spinner position
	waitingAt     time.Time // when the model was last asked something and has not yet answered; zero otherwise
	waitHint      string    // the server's explanation for a slow wait, if it gave one
	now           func() time.Time
	ctxTokens     int

	// The slash popup is derived from the input text; these hold its cursor,
	// its matches for the text it last saw, and the text esc closed it on.
	slashCursor    int
	slashSeen      string
	slashRowsCache []slashRow
	slashDismissed string
}

// Run starts the TUI and blocks until it exits, then reports the session it
// ended on.
func Run(eng *engine.Engine, a *Approver, sessionID, modelRef string) (Exit, error) {
	eng.Models = provider.NewCatalog() // before New, which starts the lookup for the first model
	m := New(eng, sessionID, modelRef)
	p := tea.NewProgram(m)
	a.Bind(p.Send)
	m.send = p.Send
	eng.AgentDone = func() { p.Send(agentDoneMsg{}) }
	m.appr = a
	a.SetAlwaysAsk(func(server, tool string) bool { return mcp.AlwaysAsks(eng.Config.MCP, server, tool) })
	eng.Models.SetOnUpdate(func() { p.Send(infoMsg{}) }) // redraw, and resolve vision, when an answer arrives
	final, err := p.Run()
	exit := Exit{SessionID: sessionID, ModelRef: modelRef}
	if fm, ok := final.(*Model); ok {
		exit = fm.exit()
	}
	return exit, err
}

// exit is the session and model the UI ended on.
func (m *Model) exit() Exit { return Exit{SessionID: m.sessionID, ModelRef: m.modelRef} }

// New builds the model. Tests use it directly; Run wires it to a Program.
func New(eng *engine.Engine, sessionID, modelRef string) *Model {
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.Prompt = ""
	ta.SetHeight(inputRows)
	ta.SetStyles(promptStyles())
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"))
	ta.Focus()

	m := &Model{
		eng:       eng,
		send:      func(tea.Msg) {},
		sessionID: sessionID,
		modelRef:  modelRef,
		vp:        viewport.New(),
		input:     ta,
		history:   inputHistory{limit: historyLimit(eng.Config.HistorySize)},
	}
	if sessionID != "" {
		if msgs, err := eng.Store.Messages(sessionID); err == nil {
			m.blocks = fromMessages(msgs)
			m.history.seed(userPrompts(msgs))
		}
		m.ctxTokens = eng.EstimateSessionTokens(sessionID)
	}
	m.paneOn = !eng.Config.HidePane
	m.resolveVision()
	return m
}

// Init also sends one infoMsg: an answer that arrived before Run hooked up the
// catalog's callback would otherwise go unnoticed.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(textarea.Blink, func() tea.Msg { return infoMsg{} })
}

func (m *Model) busy() bool { return m.cancel != nil }

func (m *Model) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(msg.Width, msg.Height)
	case tea.KeyPressMsg:
		m.sel, m.flash = selection{}, ""
		return m.handleKey(msg)
	case tea.MouseClickMsg:
		m.flash = ""
		return m, m.mouseClick(msg)
	case tea.MouseMotionMsg:
		m.mouseMotion(msg)
		return m, nil
	case tea.MouseReleaseMsg:
		return m, m.mouseRelease(msg)
	case tea.MouseWheelMsg:
		switch msg.Button {
		case tea.MouseWheelUp:
			m.vp.ScrollUp(wheelLines)
		case tea.MouseWheelDown:
			m.vp.ScrollDown(wheelLines)
		}
		return m, nil
	case tea.PasteMsg:
		if !m.pasteTarget() {
			return m, nil
		}
		if m.question == nil {
			if paths := imagePaths(msg.Content); len(paths) > 0 {
				cmds := make([]tea.Cmd, len(paths))
				for i, path := range paths {
					cmds[i] = loadImageFile(path)
				}
				return m, tea.Batch(cmds...)
			}
		}
		m.handlePaste(msg.Content)
		return m, nil
	case imageReady:
		if m.question == nil {
			m.attach(msg)
		}
		return m, nil
	case tickMsg:
		if !m.busy() {
			break
		}
		m.frame++
		if m.dirty {
			m.refresh()
		}
		return m, tick()
	case textMsg:
		m.blocks = appendAssistant(m.blocks, string(msg))
		m.dirty = true
	case toolMsg:
		m.blocks = append(m.blocks, block{kind: blockTool, text: toolLine(msg.name, msg.input)})
		m.dirty = true
	case waitMsg:
		m.waitHint = ""
		if msg {
			m.waitingAt = m.clock()
		} else {
			m.waitingAt = time.Time{}
		}
	case steeredMsg:
		m.deliverQueued(int(msg))
	case waitHintMsg:
		if !m.waitingAt.IsZero() { // a hint for a wait that is still going
			m.waitHint = string(msg)
		}
	case noticeMsg:
		m.notice(string(msg))
	case switchMsg:
		m.notice(fmt.Sprintf("model %s -> %s", msg.from, msg.to))
	case infoMsg:
		if !m.vision.known { // a server's answer may have just arrived
			m.resolveVision()
		}
	case approvalMsg:
		if m.pending == nil {
			m.pending = &msg
		} else {
			m.queued = append(m.queued, msg)
		}
	case agentDoneMsg:
		return m, m.followUp()
	case askMsg:
		m.question = newQuestion(msg)
		m.input.Reset()
	case consultDone:
		m.cancel = nil
		switch {
		case msg.err == context.Canceled:
			m.notice("consultation cancelled")
		case msg.err != nil:
			m.blocks = append(m.blocks, block{kind: blockError, text: "consult: " + msg.err.Error()})
			m.refresh()
		default:
			m.sessionID = msg.res.SessionID
			m.ctxTokens = msg.res.ContextTokens
			m.blocks = append(m.blocks, block{kind: blockConsult, text: msg.res.Model + "\n" + msg.question + "\n" + msg.res.Answer})
			m.refresh()
		}
	case compactDone:
		m.cancel = nil
		switch {
		case msg.err == context.Canceled:
			m.notice("compaction cancelled")
		case msg.err != nil:
			m.blocks = append(m.blocks, block{kind: blockError, text: msg.err.Error()})
			m.refresh()
		default:
			m.ctxTokens = msg.res.ContextTokens
			m.notice(fmt.Sprintf("summarized %d earlier messages; the conversation is now about %s tokens", msg.res.Summarized, formatTokens(msg.res.ContextTokens)))
		}
	case mcpDone:
		if msg.err != nil {
			m.blocks = append(m.blocks, block{kind: blockError, text: msg.err.Error()})
			m.refresh()
		} else {
			m.notice(strings.Join(msg.lines, "\n"))
		}
	case modelsMsg:
		if m.picker != nil {
			m.picker.load(msg.models, msg.problems)
		}
	case doneMsg:
		m.cancel = nil
		m.running = false
		m.waitingAt, m.waitHint = time.Time{}, ""
		m.question = nil
		if msg.sessionID != "" {
			m.sessionID = msg.sessionID
		}
		if msg.contextTokens > 0 {
			m.ctxTokens = msg.contextTokens
		}
		if msg.err != nil && msg.err != context.Canceled {
			m.blocks = append(m.blocks, block{kind: blockError, text: msg.err.Error()})
		} else if msg.err != nil {
			m.notice("cancelled (nothing from this turn was saved)")
		}
		m.refresh()
		if cmd := m.leftoverQueue(msg.err); cmd != nil {
			return m, cmd
		}
		return m, m.followUp() // agents may have finished during the turn
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m *Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.picker != nil {
		m.handlePickerKey(msg)
		return m, nil
	}
	if m.question != nil {
		return m, m.handleQuestionKey(msg)
	}
	if m.pending != nil {
		return m, m.answerApproval(msg.String())
	}
	if cmd, used := m.slashKey(msg); used {
		return m, cmd
	}
	switch msg.String() {
	case "ctrl+c":
		if m.busy() {
			m.interrupt()
			return m, nil
		}
		return m, tea.Quit
	case "esc":
		m.interrupt()
		return m, nil
	case "pgup", "pgdown":
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		return m, cmd
	case "shift+up":
		m.vp.ScrollUp(scrollLines)
		return m, nil
	case "shift+down":
		m.vp.ScrollDown(scrollLines)
		return m, nil
	case "ctrl+home":
		m.vp.GotoTop()
		return m, nil
	case "ctrl+end":
		m.vp.GotoBottom()
		return m, nil
	case "backspace":
		if m.deletePlaceholderBeforeCursor() {
			return m, nil
		}
	case "ctrl+v":
		return m, pasteClipboardImage()
	case "ctrl+t":
		m.toggleTools()
		return m, nil
	case "ctrl+o":
		m.togglePane()
		return m, nil
	case "up":
		if m.recallBack() {
			return m, nil
		}
	case "down":
		if m.recallForward() {
			return m, nil
		}
	case "enter":
		return m, m.submit()
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

// onFirstRow and onLastRow say whether the cursor is on the top or bottom row
// of what is shown, so the arrow keys move through history only when they have
// nowhere left to go in the text.
func (m *Model) onFirstRow() bool {
	return m.input.Line() == 0 && m.input.LineInfo().RowOffset == 0
}

func (m *Model) onLastRow() bool {
	info := m.input.LineInfo()
	return m.input.Line() == m.input.LineCount()-1 && info.RowOffset >= info.Height-1
}

// recallBack shows the previous input when the cursor is at the top.
func (m *Model) recallBack() bool {
	if !m.onFirstRow() {
		return false
	}
	e, ok := m.history.back(m.pastes.entryFor(m.input.Value()))
	if !ok {
		return false
	}
	m.showEntry(e)
	m.input.MoveToBegin() // so another up keeps going back through a multi-line input
	return true
}

// recallForward shows the next input, ending with what was being typed.
func (m *Model) recallForward() bool {
	if !m.onLastRow() {
		return false
	}
	e, ok := m.history.forward()
	if !ok {
		return false
	}
	m.showEntry(e)
	m.input.MoveToEnd()
	return true
}

func (m *Model) showEntry(e histEntry) {
	m.input.SetValue(m.pastes.restore(e))
}

// consultCommand handles /consult [provider/model] QUESTION: it asks another
// model with the conversation so far as context, and keeps the answer in the
// session for the model in use to see.
func (m *Model) consultCommand(arg string) tea.Cmd {
	model, question := m.splitConsultArgs(arg)
	switch {
	case question == "":
		m.notice("usage: /consult [provider/model] QUESTION. Asks another model, sending the conversation so far, and gives your model the answer.")
		return nil
	case model == "":
		m.notice("no consultant configured. Add \"agents\": {\"consult\": {\"model\": \"claude/claude-opus-5-5\"}} to the config, or name one: /consult claude/claude-opus-5-5 your question")
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.notice("asking " + model + "… (esc to cancel)")
	id, current := m.sessionID, m.modelRef
	run := func() tea.Msg {
		res, err := m.eng.Consult(ctx, id, current, model, question)
		return consultDone{res: res, question: question, err: err}
	}
	return tea.Batch(run, tick())
}

// agentsCommand lists the configured consultant and sub-agents.
func (m *Model) agentsCommand() {
	agents := m.eng.Config.Agents
	if len(agents) == 0 {
		m.notice(`no agents configured. Add some to the config, for example "agents": {"consult": {"model": "claude/claude-opus-5-5"}, "explorer": {"model": "omlx/gemma-4-26B-A4B-it-MLX-5bit", "description": "finds code"}}`)
		return
	}
	names := make([]string, 0, len(agents))
	for name := range agents {
		names = append(names, name)
	}
	sort.Strings(names)
	lines := make([]string, len(names))
	for i, name := range names {
		a := agents[name]
		line := name + " → " + a.Model
		if name != config.ConsultAgent {
			if a.Tools == config.ToolsAll {
				line += " · read/write/shell"
			} else {
				line += " · read-only"
			}
		}
		switch {
		case a.Trust:
			line += " · trusted"
		case engine.NeedsApproval(a, m.modelRef):
			line += " · asks first"
		default:
			line += " · same provider, no prompt"
		}
		if a.Description != "" {
			line += " · " + a.Description
		}
		lines[i] = line
	}
	m.notice("Agents\n" + strings.Join(lines, "\n"))
}

// splitConsultArgs reads an optional leading provider/model from /consult
// arguments. Without one the configured consultant is used.
func (m *Model) splitConsultArgs(arg string) (model, question string) {
	first, rest, _ := strings.Cut(strings.TrimSpace(arg), " ")
	if providerID, _, err := config.ParseModelRef(first); err == nil {
		if _, known := m.eng.Config.Provider[providerID]; known {
			return first, strings.TrimSpace(rest)
		}
	}
	if agent, ok := m.eng.Config.Agents[config.ConsultAgent]; ok {
		model = agent.Model
	}
	return model, strings.TrimSpace(arg)
}

// compactCommand summarizes the conversation so far, keeping the newest turn.
func (m *Model) compactCommand() tea.Cmd {
	if m.sessionID == "" {
		m.notice("nothing to compact yet")
		return nil
	}
	if m.modelRef == "" {
		m.notice("no model selected: type /model first")
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.notice("summarizing earlier messages… (esc to cancel)")
	id, ref := m.sessionID, m.modelRef
	run := func() tea.Msg {
		res, err := m.eng.Compact(ctx, id, ref, engine.Events{})
		return compactDone{res: res, err: err}
	}
	return tea.Batch(run, tick())
}

// mcpDone carries the outcome of a reload or restart back to the UI.
type mcpDone struct {
	lines []string
	err   error
}

// mcpCommand handles /mcp, /mcp NAME, /mcp reload and /mcp restart NAME.
func (m *Model) mcpCommand(arg string) tea.Cmd {
	mgr := m.eng.MCP
	if mgr == nil {
		m.notice("MCP is not available")
		return nil
	}
	verb, rest, _ := strings.Cut(arg, " ")
	rest = strings.TrimSpace(rest)
	switch {
	case verb == "reload":
		m.notice("reloading MCP servers…")
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			changes, err := mgr.Reload(ctx)
			var lines []string
			for _, c := range changes {
				lines = append(lines, c.String())
			}
			if len(lines) == 0 && err == nil {
				lines = []string{"no MCP servers configured"}
			}
			return mcpDone{lines: lines, err: err}
		}
	case verb == "on" || verb == "off":
		if rest == "" {
			m.notice("usage: /mcp " + verb + " NAME")
			return nil
		}
		m.notice(map[bool]string{true: "turning on ", false: "turning off "}[verb == "on"] + rest + "…")
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			change, err := mgr.SetEnabled(ctx, rest, verb == "on")
			return mcpDone{lines: []string{change.String()}, err: err}
		}
	case verb == "restart":
		if rest == "" {
			m.notice("usage: /mcp restart NAME")
			return nil
		}
		m.notice("restarting " + rest + "…")
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			change, err := mgr.Restart(ctx, rest)
			return mcpDone{lines: []string{change.String()}, err: err}
		}
	}

	statuses := mgr.Status()
	if arg != "" {
		for _, st := range statuses {
			if st.Name == arg {
				m.notice(st.Detail())
				return nil
			}
		}
		m.notice(fmt.Sprintf("no MCP server named %q. Use /mcp to list them, /mcp reload to pick up new ones.", arg))
		return nil
	}
	if len(statuses) == 0 {
		m.notice("no MCP servers configured. Add one with: yolo mcp add NAME URL, then /mcp reload")
		return nil
	}
	lines := make([]string, len(statuses))
	for i, st := range statuses {
		lines[i] = st.Summary()
	}
	m.notice("MCP servers (/mcp NAME for details, /mcp reload to refresh)\n" + strings.Join(lines, "\n"))
	return nil
}

// pasteTarget reports whether a paste should reach the prompt box right now.
func (m *Model) pasteTarget() bool {
	switch {
	case m.picker != nil, m.pending != nil:
		return false
	case m.question != nil:
		return m.question.typing
	}
	return true
}

func (m *Model) toggleTools() {
	m.showTools = !m.showTools
	m.refresh()
}

func (m *Model) handlePickerKey(msg tea.KeyPressMsg) {
	switch k := msg.String(); k {
	case "esc", "ctrl+c":
		m.picker = nil
	case "enter":
		if ref, ok := m.picker.selected(); ok {
			m.selectModel(ref)
			m.notice("model set to " + ref)
			m.picker = nil
		}
	case "up", "ctrl+p", "shift+tab":
		m.picker.move(-1)
	case "down", "ctrl+n", "tab":
		m.picker.move(1)
	case "backspace":
		m.picker.backspace()
	default:
		if text := tea.Key(msg).Text; text != "" {
			m.picker.typeText(text)
		}
	}
}

func (m *Model) answerApproval(k string) tea.Cmd {
	var ans approvalAnswer
	switch k {
	case "y":
		ans = answerYes
	case "a":
		ans = answerAlways
	case "s":
		if mcp.ServerOfAction(m.pending.action) == "" {
			return nil // only MCP tools have a server to trust
		}
		ans = answerServer
	case "n", "esc":
		ans = answerNo
	case "ctrl+c":
		return m.cancelTurn()
	default:
		return nil
	}
	m.pending.reply <- ans
	m.pending = nil
	if len(m.queued) > 0 {
		next := m.queued[0]
		m.queued = m.queued[1:]
		m.pending = &next
	}
	return nil
}

// trustCommand handles /trust: list what is allowed this session, allow an MCP
// server for the rest of it, take back one grant ("off"), or take back all.
func (m *Model) trustCommand(arg string) {
	if m.appr == nil {
		m.notice("approvals cannot be changed here")
		return
	}
	verb, rest, _ := strings.Cut(arg, " ")
	rest = strings.TrimSpace(rest)
	switch {
	case arg == "":
		m.notice(m.trustListing())
	case arg == "clear":
		m.appr.ClearTrust()
		m.notice("everything asks again")
	case verb == "off":
		m.trustOff(rest)
	default:
		if m.eng.MCP == nil || !hasServer(m.eng.MCP, arg) {
			m.notice(fmt.Sprintf("no MCP server named %q (see /mcp)", arg))
			return
		}
		m.appr.TrustServer(arg)
		note := fmt.Sprintf("%s's tools will not ask for the rest of this session", arg)
		if skip := m.askExceptions(arg); len(skip) > 0 {
			note += " (except " + strings.Join(skip, ", ") + ", which still ask)"
		}
		m.notice(note + ". /trust off " + arg + " undoes it; yolo mcp trust " + arg + " makes it permanent.")
	}
}

// askExceptions lists the tools of a server that the config says always ask.
func (m *Model) askExceptions(server string) []string {
	for name, cfg := range m.eng.Config.MCP {
		if strings.ReplaceAll(name, ":", "_") == server {
			return cfg.Ask
		}
	}
	return nil
}

func (m *Model) trustListing() string {
	grants := m.appr.Grants()
	lines := []string{"Allowed without asking this session:"}
	for i, g := range grants {
		line := fmt.Sprintf("  %d. %s", i+1, g.Label())
		if g.server != "" {
			if skip := m.askExceptions(g.server); len(skip) > 0 {
				line += " (except " + strings.Join(skip, ", ") + ")"
			}
		}
		lines = append(lines, line)
	}
	if len(grants) == 0 {
		lines = append(lines, "  nothing yet. /trust SERVER allows an MCP server; a and s in a prompt allow a tool or a server.")
	} else {
		lines = append(lines, "/trust off N (or a name) takes one back; /trust clear takes all back.")
	}
	var configured []string
	for name, srv := range m.eng.Config.MCP {
		if srv.Trust {
			configured = append(configured, name)
		}
	}
	sort.Strings(configured)
	for _, name := range configured {
		lines = append(lines, "  "+name+" is trusted in the config (yolo mcp untrust "+name+" to change that)")
	}
	return strings.Join(lines, "\n")
}

// trustOff takes back grants by number or by name: a server, an action as
// listed, or the tool part of an MCP action.
func (m *Model) trustOff(target string) {
	if target == "" {
		m.notice("usage: /trust off N|NAME (see /trust)")
		return
	}
	grants := m.appr.Grants()
	var matched []grant
	if n, err := strconv.Atoi(target); err == nil {
		if n < 1 || n > len(grants) {
			m.notice(fmt.Sprintf("there is no grant number %d (see /trust)", n))
			return
		}
		matched = []grant{grants[n-1]}
	} else {
		for _, g := range grants {
			_, tool := mcp.ParseAction(g.action)
			if g.server == target || g.action == target || g.Label() == target || (tool != "" && tool == target) {
				matched = append(matched, g)
			}
		}
	}
	if len(matched) == 0 {
		m.notice(fmt.Sprintf("nothing allowed matches %q (see /trust)", target))
		return
	}
	var labels []string
	for _, g := range matched {
		if m.appr.Revoke(g) {
			labels = append(labels, g.Label())
		}
	}
	m.notice("asking again for: " + strings.Join(labels, ", "))
}

func hasServer(mgr *mcp.Manager, name string) bool {
	for _, st := range mgr.Status() {
		if st.Name == name {
			return true
		}
	}
	return false
}

func (m *Model) submit() tea.Cmd {
	text := strings.TrimSpace(m.input.Value())
	if text == "" {
		return nil
	}
	if m.busy() {
		return m.queueInput(text)
	}
	if strings.HasPrefix(text, "/") {
		m.history.add(histEntry{text: text})
		m.input.Reset()
		return m.command(text)
	}
	if m.modelRef == "" {
		m.notice("no model selected: type /model to list them, then /model provider/model (or set \"model\" in the config). Your message is still in the box.")
		return nil
	}
	images := m.images.referenced(text)
	if len(images) > 0 {
		if why := m.visionRefusal(); why != "" {
			m.notice(why + " Your message is still in the box.")
			return nil
		}
	}
	m.history.add(m.pastes.entryFor(text))
	m.input.Reset()
	m.blocks = append(m.blocks, block{kind: blockUser, text: text})
	m.refresh()
	full := m.pastes.expand(text)
	m.pastes.forget()
	m.images.clear()
	return m.startTurn(full, fileParts(images))
}

func (m *Model) startTurn(prompt string, images []fantasy.FilePart) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	turn := engine.Turn{SessionID: m.sessionID, ModelRef: m.modelRef, Prompt: m.withUndoNote(prompt), Images: images, Steer: &m.steer}
	m.running = true
	send := m.send
	run := func() tea.Msg {
		res, err := m.eng.Run(ctx, turn, engine.Events{
			Notice:      func(t string) { send(noticeMsg(t)) },
			Text:        func(d string) { send(textMsg(d)) },
			ToolCall:    func(n, in string) { send(toolMsg{n, in}) },
			ModelSwitch: func(f, t string) { send(switchMsg{f, t}) },
			Waiting:     func(on bool) { send(waitMsg(on)) },
			WaitHint:    func(h string) { send(waitHintMsg(h)) },
			Steered:     func(n int) { send(steeredMsg(n)) },
		})
		return doneMsg{sessionID: res.SessionID, contextTokens: res.ContextTokens, err: err}
	}
	return tea.Batch(run, tick())
}

func (m *Model) notice(text string) {
	m.blocks = append(m.blocks, block{kind: blockNotice, text: text})
	m.refresh()
}

func (m *Model) command(line string) tea.Cmd {
	name, arg, _ := strings.Cut(line, " ")
	arg = strings.TrimSpace(arg)
	switch name {
	case "/quit", "/exit":
		return tea.Quit
	case "/new":
		m.eng.CancelAgents()
		m.history.reset()
		m.undoNote = ""
		m.sessionID, m.blocks, m.ctxTokens = "", nil, 0
		m.notice("new session")
	case "/model":
		return m.modelCommand(arg)
	case "/tools":
		m.toggleTools()
	case "/pane":
		m.togglePane()
	case "/diff":
		m.diffCommand(arg)
	case "/mcp":
		return m.mcpCommand(arg)
	case "/compact":
		return m.compactCommand()
	case "/context":
		m.contextCommand()
	case "/consult":
		return m.consultCommand(arg)
	case "/agents":
		m.agentsCommand()
	case "/trust":
		m.trustCommand(arg)
	case "/image":
		return m.imageCommand(arg)
	case "/skills":
		m.skillsList()
	case "/help":
		m.notice(m.helpText())
	case "/undo":
		m.undoCommand(false, arg)
	case "/redo":
		m.undoCommand(true, arg)
	case "/sessions":
		m.listSessions()
	case "/resume":
		m.resume(arg)
	default:
		if cmd, ok := m.skillCommand(name, arg); ok {
			return cmd
		}
		m.notice("unknown command " + name + "\n" + m.helpText())
	}
	return nil
}

func (m *Model) modelCommand(arg string) tea.Cmd {
	if _, isProvider := m.eng.Config.Provider[arg]; arg == "" || isProvider {
		m.picker = newPicker(m.modelRef)
		return listModels(m.eng.Config, arg)
	}
	providerID, _, err := config.ParseModelRef(arg)
	if err == nil {
		_, known := m.eng.Config.Provider[providerID]
		if !known {
			err = fmt.Errorf("unknown provider %q", providerID)
		}
	}
	if err != nil {
		m.blocks = append(m.blocks, block{kind: blockError, text: err.Error()})
		m.refresh()
		return nil
	}
	m.selectModel(arg)
	m.notice("model set to " + arg)
	return nil
}

// listModels asks each provider what it offers (or just only, when set).
func listModels(cfg *config.Config, only string) tea.Cmd {
	return func() tea.Msg {
		models, problems := modelLines(context.Background(), cfg, only)
		return modelsMsg{models: models, problems: problems}
	}
}

// modelLines returns provider/model references in sorted order, plus one line
// per provider that could not be queried. Anthropic entries come from config.
func modelLines(ctx context.Context, cfg *config.Config, only string) (models, problems []string) {
	ids := make([]string, 0, len(cfg.Provider))
	for id := range cfg.Provider {
		if only == "" || id == only {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	for _, id := range ids {
		p := cfg.Provider[id]
		if p.Type != config.TypeOpenAICompat {
			names := make([]string, 0, len(p.Models))
			for name := range p.Models {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				models = append(models, id+"/"+name)
			}
			if len(names) == 0 {
				problems = append(problems, id+": no models listed in config; use /model "+id+"/<model id>")
			}
			continue
		}
		found, err := provider.DiscoverModels(ctx, p)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", id, err))
			continue
		}
		for _, name := range found {
			models = append(models, id+"/"+name)
		}
	}
	return models, problems
}

func (m *Model) listSessions() {
	infos, err := m.eng.Store.List(15)
	if err != nil {
		m.blocks = append(m.blocks, block{kind: blockError, text: err.Error()})
		m.refresh()
		return
	}
	lines := make([]string, 0, len(infos))
	for _, s := range infos {
		lines = append(lines, fmt.Sprintf("%s  %s  %s", s.ID, s.UpdatedAt.Format("01-02 15:04"), s.Title))
	}
	if len(lines) == 0 {
		lines = append(lines, "no sessions yet")
	}
	m.notice(strings.Join(lines, "\n"))
}

func (m *Model) resume(id string) {
	if id == "" {
		m.listSessions()
		return
	}
	info, err := m.eng.Store.Get(id)
	var history []fantasy.Message
	if err == nil {
		history, err = m.eng.Store.Messages(id)
	}
	if err != nil {
		m.blocks = append(m.blocks, block{kind: blockError, text: err.Error()})
		m.refresh()
		return
	}
	m.sessionID = info.ID
	m.selectModel(info.Model)
	m.blocks = fromMessages(history)
	m.history.seed(userPrompts(history))
	m.ctxTokens = m.eng.EstimateSessionTokens(info.ID)
	m.notice(fmt.Sprintf("resumed %s on %s", info.ID, info.Model))
}
