package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/provider"
)

type readFileInput struct {
	Path string `json:"path" description:"Path of the file to read."`
}

func readFile(_ context.Context, in readFileInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	data, err := os.ReadFile(in.Path)
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	return fantasy.NewTextResponse(string(data)), nil
}

func main() {
	configPath := flag.String("config", "", "config file (default ~/.config/yolo/yolo.json)")
	modelRef := flag.String("model", "", "provider/model (default: config's model)")
	listModels := flag.Bool("models", false, "list models for the chosen provider and exit")
	flag.Parse()

	if err := execute(*configPath, *modelRef, *listModels, flag.Arg(0)); err != nil {
		fmt.Fprintln(os.Stderr, "yolo:", err)
		os.Exit(1)
	}
}

func execute(configPath, modelRef string, listModels bool, prompt string) error {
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
	return run(os.Stdout, os.Stderr, cfg, modelRef, prompt)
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
func run(out, status io.Writer, cfg *config.Config, modelRef, prompt string) error {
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
		fantasy.WithSystemPrompt("You are a terse coding assistant."),
		fantasy.WithTools(fantasy.NewAgentTool("read_file", "Read a file from disk.", readFile)),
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
