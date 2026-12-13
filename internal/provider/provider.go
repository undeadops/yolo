// Package provider turns config entries into fantasy providers.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/openaicompat"

	"github.com/undeadops/yolo/internal/config"
)

// New builds the fantasy provider described by p. Its requests go through
// lim when it is not nil.
func New(p config.Provider, lim *Limiter) (fantasy.Provider, error) {
	apiKey := config.ResolveSecret(p.Options.APIKey)
	switch p.Type {
	case config.TypeAnthropic:
		opts := []anthropic.Option{anthropic.WithAPIKey(apiKey)}
		if p.Options.BaseURL != "" {
			opts = append(opts, anthropic.WithBaseURL(p.Options.BaseURL))
		}
		if lim != nil {
			opts = append(opts, anthropic.WithHTTPClient(limitedClient{lim, http.DefaultClient}))
		}
		return anthropic.New(opts...)
	case config.TypeOpenAICompat:
		opts := []openaicompat.Option{
			openaicompat.WithBaseURL(p.Options.BaseURL),
			openaicompat.WithAPIKey(apiKey),
		}
		if lim != nil {
			opts = append(opts, openaicompat.WithHTTPClient(limitedClient{lim, http.DefaultClient}))
		}
		return openaicompat.New(opts...)
	}
	return nil, fmt.Errorf("unknown provider type %q", p.Type)
}

// ModelInfo is what a server says about one of its models. Zero values mean
// the server did not say.
type ModelInfo struct {
	ID            string
	ContextTokens int  // the context window
	Vision        bool // accepts images
	VisionKnown   bool // the server said either way; false means it did not say
}

// DiscoverModels lists model ids from an OpenAI-compatible GET {baseURL}/models.
func DiscoverModels(ctx context.Context, p config.Provider) ([]string, error) {
	infos, err := DiscoverModelInfo(ctx, p)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(infos))
	for _, m := range infos {
		ids = append(ids, m.ID)
	}
	return ids, nil
}

// DiscoverModelInfo lists models with whatever the server reports about them.
// Servers differ: oMLX and vLLM give max_model_len and model_type, LM Studio
// max_context_length and type, OpenRouter context_length and architecture.
func DiscoverModelInfo(ctx context.Context, p config.Provider) ([]ModelInfo, error) {
	url := strings.TrimRight(p.Options.BaseURL, "/") + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if key := config.ResolveSecret(p.Options.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	var body struct {
		Data []rawModel `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode models: %w", err)
	}
	infos := make([]ModelInfo, 0, len(body.Data))
	for _, m := range body.Data {
		infos = append(infos, m.info())
	}
	return infos, nil
}

type rawModel struct {
	ID               string   `json:"id"`
	MaxModelLen      int      `json:"max_model_len"`
	ContextLength    int      `json:"context_length"`
	MaxContextLength int      `json:"max_context_length"`
	ContextWindow    int      `json:"context_window"`
	ModelType        string   `json:"model_type"`
	Type             string   `json:"type"`
	Capabilities     []string `json:"capabilities"`
	Architecture     struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
}

func (m rawModel) info() ModelInfo {
	info := ModelInfo{ID: m.ID}
	info.VisionKnown = m.ModelType != "" || m.Type != "" || len(m.Capabilities) > 0 || len(m.Architecture.InputModalities) > 0
	for _, n := range []int{m.MaxModelLen, m.ContextLength, m.MaxContextLength, m.ContextWindow} {
		if n > 0 {
			info.ContextTokens = n
			break
		}
	}
	for _, t := range []string{m.ModelType, m.Type} {
		switch strings.ToLower(t) {
		case "vlm", "vision", "multimodal":
			info.Vision = true
		}
	}
	for _, c := range append(m.Capabilities, m.Architecture.InputModalities...) {
		if c = strings.ToLower(c); c == "vision" || c == "image" {
			info.Vision = true
		}
	}
	return info
}
