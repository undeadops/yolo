// Package engine runs one conversation turn: load history, stream the model's
// answer (running tools along the way), and save the new messages.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/provider"
	"github.com/undeadops/yolo/internal/session"
	"github.com/undeadops/yolo/internal/tools"
)

const systemPrompt = "You are a terse coding assistant. Work inside the current directory using your tools."

type Engine struct {
	Config    *config.Config
	Workspace *tools.Workspace
	Store     *session.Store
}

// Events are optional callbacks fired while a turn runs.
type Events struct {
	Text        func(delta string)
	ToolCall    func(name, input string)
	ModelSwitch func(from, to string)
}

type Turn struct {
	SessionID string // empty starts a new session
	ModelRef  string // provider/model
	Prompt    string
}

type Result struct {
	SessionID string
}

// Run executes the turn. New messages are saved only if the turn succeeds.
func (e *Engine) Run(ctx context.Context, t Turn, ev Events) (Result, error) {
	providerID, modelID, err := config.ParseModelRef(t.ModelRef)
	if err != nil {
		return Result{}, err
	}
	pcfg, ok := e.Config.Provider[providerID]
	if !ok {
		return Result{}, fmt.Errorf("unknown provider %q", providerID)
	}
	p, err := provider.New(pcfg)
	if err != nil {
		return Result{}, err
	}
	model, err := p.LanguageModel(ctx, modelID)
	if err != nil {
		return Result{}, err
	}

	history, err := e.loadHistory(t, ev)
	if err != nil {
		return Result{}, err
	}
	agent := fantasy.NewAgent(model,
		fantasy.WithSystemPrompt(systemPrompt),
		fantasy.WithTools(e.Workspace.All()...),
	)
	result, err := agent.Stream(ctx, fantasy.AgentStreamCall{
		Prompt:   t.Prompt,
		Messages: history,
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
	if err != nil {
		return Result{SessionID: t.SessionID}, err
	}
	return e.save(t, result)
}

func (e *Engine) loadHistory(t Turn, ev Events) ([]fantasy.Message, error) {
	if t.SessionID == "" {
		return nil, nil
	}
	info, err := e.Store.Get(t.SessionID)
	if err != nil {
		return nil, err
	}
	if info.Model != t.ModelRef && ev.ModelSwitch != nil {
		ev.ModelSwitch(info.Model, t.ModelRef)
	}
	return e.Store.Messages(t.SessionID)
}

func (e *Engine) save(t Turn, result *fantasy.AgentResult) (Result, error) {
	id := t.SessionID
	if id == "" {
		var err error
		if id, err = e.Store.Create(t.ModelRef, e.Workspace.Root, t.Prompt); err != nil {
			return Result{}, err
		}
	}
	msgs := []fantasy.Message{fantasy.NewUserMessage(t.Prompt)}
	for _, step := range result.Steps {
		msgs = append(msgs, step.Messages...)
	}
	return Result{SessionID: id}, e.Store.Append(id, t.ModelRef, msgs)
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
	return Events{
		Text:     func(d string) { io.WriteString(out, d) },
		ToolCall: func(name, input string) { fmt.Fprintf(status, "\n[tool] %s %s\n", name, input) },
		ModelSwitch: func(from, to string) {
			fmt.Fprintf(status, "[model] %s -> %s\n", from, to)
		},
	}
}
