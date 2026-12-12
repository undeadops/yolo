package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/permission"
	"github.com/undeadops/yolo/internal/provider"
	"github.com/undeadops/yolo/internal/session"
	"github.com/undeadops/yolo/internal/tools"
)

type options struct {
	configPath string
	modelRef   string
	listModels bool
	listSess   bool
	resume     bool
	sessionID  string
	yes        bool
	prompt     string
}

func main() {
	var o options
	flag.StringVar(&o.configPath, "config", "", "config file (default ~/.config/yolo/yolo.json)")
	flag.StringVar(&o.modelRef, "model", "", "provider/model (default: session's last model, then config's model)")
	flag.BoolVar(&o.listModels, "models", false, "list models for the chosen provider and exit")
	flag.BoolVar(&o.listSess, "sessions", false, "list recent sessions and exit")
	flag.BoolVar(&o.resume, "continue", false, "continue the latest session started in this directory")
	flag.BoolVar(&o.resume, "c", false, "shorthand for --continue")
	flag.StringVar(&o.sessionID, "resume", "", "resume the session with this id")
	flag.BoolVar(&o.yes, "yes", false, "approve every write and shell command without asking")
	flag.Parse()
	o.prompt = flag.Arg(0)

	if err := execute(o); err != nil {
		fmt.Fprintln(os.Stderr, "yolo:", err)
		os.Exit(1)
	}
}

func execute(o options) error {
	if o.configPath == "" {
		var err error
		if o.configPath, err = config.DefaultPath(); err != nil {
			return err
		}
	}
	cfg, err := config.Load(o.configPath)
	if err != nil {
		return err
	}
	if o.listModels {
		return printModels(os.Stdout, cfg, firstNonEmpty(o.modelRef, cfg.Model))
	}

	dbPath, err := session.DefaultPath()
	if err != nil {
		return err
	}
	store, err := session.Open(dbPath)
	if err != nil {
		return err
	}
	defer store.Close()

	if o.listSess {
		return printSessions(os.Stdout, store)
	}
	if o.prompt == "" {
		return fmt.Errorf(`usage: yolo [--continue | --resume ID] [-model provider/model] "prompt"`)
	}

	root, err := os.Getwd()
	if err != nil {
		return err
	}
	extra, err := cfg.ExpandRoots()
	if err != nil {
		return err
	}
	var approver tools.Approver = permission.NewPrompter(os.Stdin, os.Stderr)
	if o.yes {
		approver = permission.AllowAll{}
	}
	ws := &tools.Workspace{Root: root, ExtraRoots: extra, Approver: approver}
	return run(os.Stdout, os.Stderr, cfg, ws, store, o)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func printModels(w io.Writer, cfg *config.Config, modelRef string) error {
	providerID, _, _ := config.ParseModelRef(modelRef + "/x")
	p, ok := cfg.Provider[providerID]
	if !ok {
		return fmt.Errorf("unknown provider %q", providerID)
	}
	if p.Type != config.TypeOpenAICompat {
		return fmt.Errorf("provider %q does not support model discovery", providerID)
	}
	ids, err := provider.DiscoverModels(context.Background(), p)
	if err != nil {
		return err
	}
	for _, id := range ids {
		fmt.Fprintf(w, "%s/%s\n", providerID, id)
	}
	return nil
}

func printSessions(w io.Writer, store *session.Store) error {
	infos, err := store.List(20)
	if err != nil {
		return err
	}
	for _, s := range infos {
		fmt.Fprintf(w, "%s  %s  %-28s  %s\n", s.ID, s.UpdatedAt.Format("2006-01-02 15:04"), s.Model, s.Title)
	}
	return nil
}

// findSession returns the session to continue, or a zero Info to start fresh.
func findSession(store *session.Store, o options, cwd string) (session.Info, error) {
	switch {
	case o.sessionID != "":
		return store.Get(o.sessionID)
	case o.resume:
		info, err := store.Latest(cwd)
		if errors.Is(err, session.ErrNotFound) {
			return session.Info{}, nil
		}
		return info, err
	}
	return session.Info{}, nil
}

// run streams the model's answer to out and reports tool calls on status.
// History comes from the session; new messages are saved only on success.
func run(out, status io.Writer, cfg *config.Config, ws *tools.Workspace, store *session.Store, o options) error {
	prev, err := findSession(store, o, ws.Root)
	if err != nil {
		return err
	}
	modelRef := firstNonEmpty(o.modelRef, prev.Model, cfg.Model)
	providerID, modelID, err := config.ParseModelRef(modelRef)
	if err != nil {
		return err
	}
	pcfg, ok := cfg.Provider[providerID]
	if !ok {
		return fmt.Errorf("unknown provider %q", providerID)
	}
	p, err := provider.New(pcfg)
	if err != nil {
		return err
	}
	ctx := context.Background()
	model, err := p.LanguageModel(ctx, modelID)
	if err != nil {
		return err
	}

	var history []fantasy.Message
	if prev.ID != "" {
		if history, err = store.Messages(prev.ID); err != nil {
			return err
		}
		if prev.Model != modelRef {
			fmt.Fprintf(status, "[model] %s -> %s\n", prev.Model, modelRef)
		}
	}

	agent := fantasy.NewAgent(model,
		fantasy.WithSystemPrompt("You are a terse coding assistant. Work inside the current directory using your tools."),
		fantasy.WithTools(ws.All()...),
	)
	result, err := agent.Stream(ctx, fantasy.AgentStreamCall{
		Prompt:   o.prompt,
		Messages: history,
		OnTextDelta: func(_, text string) error {
			_, err := io.WriteString(out, text)
			return err
		},
		OnToolCall: func(tc fantasy.ToolCallContent) error {
			_, err := fmt.Fprintf(status, "\n[tool] %s %s\n", tc.ToolName, tc.Input)
			return err
		},
	})
	fmt.Fprintln(out)
	if err != nil {
		return err
	}
	return save(store, prev.ID, modelRef, ws.Root, o.prompt, result)
}

func save(store *session.Store, id, modelRef, cwd, prompt string, result *fantasy.AgentResult) error {
	if id == "" {
		var err error
		if id, err = store.Create(modelRef, cwd, prompt); err != nil {
			return err
		}
	}
	msgs := []fantasy.Message{fantasy.NewUserMessage(prompt)}
	for _, step := range result.Steps {
		msgs = append(msgs, step.Messages...)
	}
	return store.Append(id, modelRef, msgs)
}
