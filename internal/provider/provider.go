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

// New builds the fantasy provider described by p.
func New(p config.Provider) (fantasy.Provider, error) {
	apiKey := config.ResolveSecret(p.Options.APIKey)
	switch p.Type {
	case config.TypeAnthropic:
		opts := []anthropic.Option{anthropic.WithAPIKey(apiKey)}
		if p.Options.BaseURL != "" {
			opts = append(opts, anthropic.WithBaseURL(p.Options.BaseURL))
		}
		return anthropic.New(opts...)
	case config.TypeOpenAICompat:
		return openaicompat.New(
			openaicompat.WithBaseURL(p.Options.BaseURL),
			openaicompat.WithAPIKey(apiKey),
		)
	}
	return nil, fmt.Errorf("unknown provider type %q", p.Type)
}

// DiscoverModels lists model ids from an OpenAI-compatible GET {baseURL}/models.
func DiscoverModels(ctx context.Context, p config.Provider) ([]string, error) {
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
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode models: %w", err)
	}
	ids := make([]string, 0, len(body.Data))
	for _, m := range body.Data {
		ids = append(ids, m.ID)
	}
	return ids, nil
}
