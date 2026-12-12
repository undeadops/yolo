// Spike: one agent, one tool, two interchangeable providers.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/openaicompat"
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

func newProvider(name, baseURL string) (fantasy.Provider, error) {
	switch name {
	case "anthropic":
		return anthropic.New(anthropic.WithAPIKey(os.Getenv("ANTHROPIC_API_KEY")))
	case "local":
		return openaicompat.New(
			openaicompat.WithBaseURL(baseURL),
			openaicompat.WithAPIKey(os.Getenv("YOLO_LOCAL_API_KEY")),
		)
	}
	return nil, fmt.Errorf("unknown provider %q (want anthropic or local)", name)
}

func main() {
	providerName := flag.String("provider", "local", "anthropic | local")
	baseURL := flag.String("base-url", "http://localhost:8000/v1", "OpenAI-compatible endpoint for local")
	modelID := flag.String("model", "", "model id")
	flag.Parse()

	if err := run(*providerName, *baseURL, *modelID, flag.Arg(0)); err != nil {
		fmt.Fprintln(os.Stderr, "yolo:", err)
		os.Exit(1)
	}
}

func run(providerName, baseURL, modelID, prompt string) error {
	if prompt == "" || modelID == "" {
		return fmt.Errorf("usage: yolo -provider X -model M \"prompt\"")
	}
	provider, err := newProvider(providerName, baseURL)
	if err != nil {
		return err
	}
	ctx := context.Background()
	model, err := provider.LanguageModel(ctx, modelID)
	if err != nil {
		return err
	}
	agent := fantasy.NewAgent(model,
		fantasy.WithSystemPrompt("You are a terse coding assistant."),
		fantasy.WithTools(fantasy.NewAgentTool("read_file", "Read a file from disk.", readFile)),
	)
	result, err := agent.Generate(ctx, fantasy.AgentCall{Prompt: prompt})
	if err != nil {
		return err
	}
	fmt.Println(result.Response.Content.Text())
	return nil
}
