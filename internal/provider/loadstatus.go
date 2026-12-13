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

// LoadStatus asks the server about a model. It fails quietly for servers that
// do not offer /models/status; callers treat an error as "no hint".
func LoadStatus(ctx context.Context, p config.Provider, modelID string) (LoadInfo, error) {
	url := strings.TrimRight(p.Options.BaseURL, "/") + "/models/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return LoadInfo{}, err
	}
	if key := config.ResolveSecret(p.Options.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return LoadInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return LoadInfo{}, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	var body struct {
		SecondsPerGB float64 `json:"load_seconds_per_gb_estimate"`
		Models       []struct {
			ID            string `json:"id"`
			Loaded        bool   `json:"loaded"`
			IsLoading     bool   `json:"is_loading"`
			EstimatedSize int64  `json:"estimated_size"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return LoadInfo{}, fmt.Errorf("decode model status: %w", err)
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
