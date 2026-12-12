// Package config loads yolo.json: provider profiles and the default model.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	TypeOpenAICompat = "openai-compat"
	TypeAnthropic    = "anthropic"
)

type Config struct {
	Provider map[string]Provider `json:"provider"`
	Model    string              `json:"model"`
}

type Provider struct {
	Type    string           `json:"type"`
	Name    string           `json:"name"`
	Options Options          `json:"options"`
	Models  map[string]Model `json:"models"`
}

type Options struct {
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
}

// Model is a placeholder for per-model hints (context size, tool-call quirks).
type Model struct{}

// DefaultPath returns ~/.config/yolo/yolo.json.
func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "yolo", "yolo.json"), nil
}

// Load reads the user config, then overlays ./yolo.json if present.
// Providers in the project file replace same-named user providers.
func Load(userPath string) (*Config, error) {
	cfg := &Config{Provider: map[string]Provider{}}
	if err := mergeFile(cfg, userPath, true); err != nil {
		return nil, err
	}
	if err := mergeFile(cfg, "yolo.json", false); err != nil {
		return nil, err
	}
	return cfg, cfg.validate()
}

func mergeFile(cfg *Config, path string, required bool) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && !required {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var next Config
	if err := json.Unmarshal(data, &next); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	for id, p := range next.Provider {
		cfg.Provider[id] = p
	}
	if next.Model != "" {
		cfg.Model = next.Model
	}
	return nil
}

func (c *Config) validate() error {
	for id, p := range c.Provider {
		switch p.Type {
		case TypeAnthropic:
		case TypeOpenAICompat:
			if p.Options.BaseURL == "" {
				return fmt.Errorf("provider %q: options.baseURL is required", id)
			}
		default:
			return fmt.Errorf("provider %q: unknown type %q (want %s or %s)",
				id, p.Type, TypeAnthropic, TypeOpenAICompat)
		}
	}
	return nil
}

// ParseModelRef splits "provider/model". The model id may itself contain slashes.
func ParseModelRef(ref string) (providerID, modelID string, err error) {
	providerID, modelID, ok := strings.Cut(ref, "/")
	if !ok || providerID == "" || modelID == "" {
		return "", "", fmt.Errorf("model %q must look like provider/model", ref)
	}
	return providerID, modelID, nil
}

// ResolveSecret expands "env:NAME" to the value of $NAME. Other values pass through.
func ResolveSecret(value string) string {
	if name, ok := strings.CutPrefix(value, "env:"); ok {
		return os.Getenv(name)
	}
	return value
}
