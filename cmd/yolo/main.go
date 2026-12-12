package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/permission"
	"github.com/undeadops/yolo/internal/provider"
	"github.com/undeadops/yolo/internal/tools"
)

func main() {
	configPath := flag.String("config", "", "config file (default ~/.config/yolo/yolo.json)")
	modelRef := flag.String("model", "", "provider/model (default: config's model)")
	listModels := flag.Bool("models", false, "list models for the chosen provider and exit")
	yes := flag.Bool("yes", false, "approve every write and shell command without asking")
	flag.Parse()

	if err := execute(*configPath, *modelRef, *listModels, *yes, flag.Arg(0)); err != nil {
		fmt.Fprintln(os.Stderr, "yolo:", err)
		os.Exit(1)
	}
}

func execute(configPath, modelRef string, listModels, yes bool, prompt string) error {
	if configPath == "" {
		var err error
		if configPath, err = config.DefaultPath(); err != nil {
			return err
		}
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	if modelRef == "" {
		modelRef = cfg.Model
	}
	if listModels {
		return printModels(os.Stdout, cfg, modelRef)
	}
	if prompt == "" {
		return fmt.Errorf(`usage: yolo [-model provider/model] "prompt"`)
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	var approver tools.Approver = permission.NewPrompter(os.Stdin, os.Stderr)
	if yes {
		approver = permission.AllowAll{}
	}
	extra, err := cfg.ExpandRoots()
	if err != nil {
		return err
	}
	ws := &tools.Workspace{Root: root, ExtraRoots: extra, Approver: approver}
	return run(os.Stdout, os.Stderr, cfg, ws, modelRef, prompt)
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

// run streams the model's answer to out and reports tool calls on status.
func run(out, status io.Writer, cfg *config.Config, ws *tools.Workspace, modelRef, prompt string) error {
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
	agent := fantasy.NewAgent(model,
		fantasy.WithSystemPrompt("You are a terse coding assistant. Work inside the current directory using your tools."),
		fantasy.WithTools(ws.All()...),
	)
	_, err = agent.Stream(ctx, fantasy.AgentStreamCall{
		Prompt: prompt,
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
	return err
}
