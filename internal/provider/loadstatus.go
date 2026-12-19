package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/undeadops/yolo/internal/config"
)

// LoadInfo is what an oMLX server says about one model's loading: whether it
// is in memory, how big it is, and how long a load usually takes. Other servers
// do not have the endpoint, and then there is no LoadInfo.
type LoadInfo struct {
	Loaded   bool
	Loading  bool
	SizeGB   float64
	Estimate time.Duration // 0 when the server has not measured loads yet
}

// statusModel is one entry of a server's GET {baseURL}/models/status.
type statusModel struct {
	ID            string  `json:"id"`
	Loaded        bool    `json:"loaded"`
	IsLoading     bool    `json:"is_loading"`
	EstimatedSize int64   `json:"estimated_size"`
	LastAccess    float64 `json:"last_access"` // unix seconds; 0 when never used
}

// statusBody is the decoded GET {baseURL}/models/status. oMLX answers it with
// a sub key; servers without the endpoint answer 404 and callers treat that as
// "no hint".
type statusBody struct {
	SecondsPerGB float64       `json:"load_seconds_per_gb_estimate"`
	Models       []statusModel `json:"models"`
}

func fetchStatus(ctx context.Context, p config.Provider) (statusBody, error) {
	var body statusBody
	url := strings.TrimRight(p.Options.BaseURL, "/") + "/models/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return body, err
	}
	if key := config.ResolveSecret(p.Options.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return body, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return body, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return body, fmt.Errorf("decode model status: %w", err)
	}
	return body, nil
}

// LoadStatus asks the server about a model. It fails quietly for servers that
// do not offer /models/status; callers treat an error as "no hint".
func LoadStatus(ctx context.Context, p config.Provider, modelID string) (LoadInfo, error) {
	body, err := fetchStatus(ctx, p)
	if err != nil {
		return LoadInfo{}, err
	}
	for _, m := range body.Models {
		if m.ID != modelID {
			continue
		}
		gb := float64(m.EstimatedSize) / 1e9
		return LoadInfo{
			Loaded:   m.Loaded,
			Loading:  m.IsLoading,
			SizeGB:   gb,
			Estimate: time.Duration(gb * body.SecondsPerGB * float64(time.Second)),
		}, nil
	}
	return LoadInfo{}, fmt.Errorf("the server does not list %q", modelID)
}

// LoadedModels lists the models a server has in memory, most recently used
// first. Servers without /models/status answer with an error; callers treat
// that as "nothing loaded".
func LoadedModels(ctx context.Context, p config.Provider) ([]string, error) {
	body, err := fetchStatus(ctx, p)
	if err != nil {
		return nil, err
	}
	var loaded []statusModel
	for _, m := range body.Models {
		if m.Loaded {
			loaded = append(loaded, m)
		}
	}
	for i := 1; i < len(loaded); i++ { // insertion sort: the list is tiny
		for j := i; j > 0 && loaded[j].LastAccess > loaded[j-1].LastAccess; j-- {
			loaded[j], loaded[j-1] = loaded[j-1], loaded[j]
		}
	}
	ids := make([]string, len(loaded))
	for i, m := range loaded {
		ids[i] = m.ID
	}
	return ids, nil
}

// LoadedModel returns the loaded model used most recently, so a client can ask
// what a server already has hot instead of forcing another load. ok is false
// when nothing is loaded or the server does not answer.
func LoadedModel(ctx context.Context, p config.Provider) (modelID string, ok bool) {
	ids, err := LoadedModels(ctx, p)
	if err != nil || len(ids) == 0 {
		return "", false
	}
	return ids[0], true
}

// Hint explains a slow first answer in a few words.
func (l LoadInfo) Hint(modelID string) string {
	if l.Loaded && !l.Loading {
		return "the model is loaded, so this is the server reading the prompt"
	}
	text := fmt.Sprintf("the server is loading %s", modelID)
	switch {
	case l.SizeGB > 0 && l.Estimate > 0:
		text += fmt.Sprintf(" (%.1f GB, load takes about %s, then it reads the prompt)", l.SizeGB, l.Estimate.Round(time.Second))
	case l.SizeGB > 0:
		text += fmt.Sprintf(" (%.1f GB)", l.SizeGB)
	}
	return text
}
