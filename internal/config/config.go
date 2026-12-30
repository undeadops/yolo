// Package config loads yolo.json: provider profiles and the default model.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	TypeOpenAICompat = "openai-compat"
	TypeAnthropic    = "anthropic"
)

type Config struct {
	Provider  map[string]Provider  `json:"provider"`
	Model     string               `json:"model"`
	Workspace Workspace            `json:"workspace"`
	MCP       map[string]MCPServer `json:"mcp"`
	Compact   Compaction           `json:"compaction"`
	Agents    map[string]Agent     `json:"agents"`
	// Formatter controls the formatters run on files after they are written.
	Formatter FormatterConfig `json:"formatter"`
	// LSP controls the language servers that report errors after each edit.
	LSP LSPConfig `json:"lsp"`
	// Skills controls the saved instructions the model can load on demand.
	Skills SkillsConfig `json:"skills"`
	// QuietExit turns off the banner shown when the UI closes.
	QuietExit bool `json:"quietExit"`
	// HidePane starts the UI with the side pane off; ctrl+o toggles it.
	HidePane bool `json:"hidePane"`
	// HistorySize is how many past inputs the up arrow recalls. Zero means 25,
	// a negative number turns it off.
	HistorySize int `json:"historySize"`
}

// ConsultAgent is the name under agents that the consult tool and /consult use.
const ConsultAgent = "consult"

// Agent is another model the assistant can bring in. The one named "consult"
// answers questions; any other is a sub-agent that can be given tasks.
type Agent struct {
	Model       string `json:"model"` // provider/model
	Description string `json:"description,omitempty"`
	// Tools is what a sub-agent may use: "readonly" (the default) or "all",
	// which adds writing, editing and shell commands (each still asks first).
	Tools    string `json:"tools,omitempty"`
	MaxSteps int    `json:"maxSteps,omitempty"`
	Prompt   string `json:"prompt,omitempty"` // extra instructions for a sub-agent
	// Trust skips the approval prompt. Without it, work sent to a different
	// provider than the one in use asks first.
	Trust bool `json:"trust,omitempty"`
}

const (
	ToolsReadOnly = "readonly"
	ToolsAll      = "all"
)

// Compaction controls summarizing old turns when the context fills up. The
// zero value means "on, at 90% full, keeping the newest 25% verbatim".
type Compaction struct {
	Disabled    bool `json:"disabled"`
	AtPercent   int  `json:"atPercent"`   // summarize when the context passes this share of the window
	KeepPercent int  `json:"keepPercent"` // share of the window of newest turns kept as they are

	// PruneAtPercent is when old tool results are replaced by short stubs, so
	// summarizing is needed less often. KeepToolResults is how many of the
	// newest results stay whole. NoPrune turns pruning off.
	NoPrune         bool `json:"noPrune"`
	PruneAtPercent  int  `json:"pruneAtPercent"`
	KeepToolResults int  `json:"keepToolResults"`
}

const (
	DefaultCompactAt   = 90
	DefaultCompactKeep = 25
	DefaultPruneAt     = 75
	DefaultKeepResults = 5
)

// PruneSettings returns the effective prune threshold and how many of the
// newest tool results stay whole.
func (c Compaction) PruneSettings() (atPercent, keepResults int) {
	atPercent, keepResults = c.PruneAtPercent, c.KeepToolResults
	at, _ := c.Thresholds()
	if atPercent < 5 || atPercent >= at {
		atPercent = min(DefaultPruneAt, at-10)
	}
	if keepResults < 1 {
		keepResults = DefaultKeepResults
	}
	return atPercent, keepResults
}

// Thresholds returns the effective percentages, applying defaults and
// ignoring values that make no sense.
func (c Compaction) Thresholds() (at, keep int) {
	at, keep = c.AtPercent, c.KeepPercent
	if at < 10 || at > 95 {
		at = DefaultCompactAt
	}
	if keep < 5 || keep >= at {
		keep = min(DefaultCompactKeep, at-5)
	}
	return at, keep
}

// Workspace lists extra directories the file tools may touch besides the
// directory yolo starts in. Entries may begin with ~/.
type Workspace struct {
	Roots []string `json:"roots"`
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
	// MaxConcurrent is how many requests to send this provider at once; the
	// rest wait. Zero means the default: 2 for OpenAI-compatible (local)
	// servers, unlimited for the rest. A negative number means unlimited.
	MaxConcurrent int `json:"maxConcurrent"`
	// PreferLoaded makes yolo pick the model a server already has in memory
	// (oMLX reports this) over the session's or config's default, when no
	// model was given with -model. It avoids forcing a slow unload/reload
	// when several apps share one server. The default is false.
	PreferLoaded bool `json:"preferLoaded"`
}

// Model holds optional per-model hints. Zero values mean "use the default".
type Model struct {
	// ContextTokens is the model's context window. When set, old turns are
	// dropped from what is sent so the request fits.
	ContextTokens int `json:"contextTokens"`
	// ToolOutputBytes caps each tool result sent to the model.
	ToolOutputBytes int `json:"toolOutputBytes"`
	// MaxSteps caps tool-call rounds in one turn (default 50).
	MaxSteps int `json:"maxSteps"`
	// Vision says whether the model accepts images, for servers that do not
	// report it. Left out, yolo asks the server.
	Vision *bool `json:"vision,omitempty"`
}

// ModelHints returns the hints for provider/model, or zero hints.
func (c *Config) ModelHints(providerID, modelID string) Model {
	return c.Provider[providerID].Models[modelID]
}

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
	cfg := &Config{Provider: map[string]Provider{}, MCP: map[string]MCPServer{}, Agents: map[string]Agent{}}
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
	cfg.Formatter.merge(next.Formatter)
	cfg.LSP.merge(next.LSP)
	cfg.Skills.merge(next.Skills)
	if next.QuietExit {
		cfg.QuietExit = true
	}
	if next.HistorySize != 0 {
		cfg.HistorySize = next.HistorySize
	}
	if next.Compact != (Compaction{}) {
		cfg.Compact = next.Compact
	}
	cfg.Workspace.Roots = append(cfg.Workspace.Roots, next.Workspace.Roots...)
	for name, srv := range next.MCP {
		cfg.MCP[name] = srv
	}
	for name, a := range next.Agents {
		cfg.Agents[name] = a
	}
	return nil
}

var agentName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func (c *Config) validateAgents() error {
	for name, a := range c.Agents {
		if !agentName.MatchString(name) {
			return fmt.Errorf("agent %q: names are lower case letters, digits, - and _", name)
		}
		providerID, _, err := ParseModelRef(a.Model)
		if err != nil {
			return fmt.Errorf("agent %q: model: %w", name, err)
		}
		if _, ok := c.Provider[providerID]; !ok {
			return fmt.Errorf("agent %q: unknown provider %q", name, providerID)
		}
		switch a.Tools {
		case "", ToolsReadOnly, ToolsAll:
		default:
			return fmt.Errorf("agent %q: tools must be %q or %q", name, ToolsReadOnly, ToolsAll)
		}
		if a.MaxSteps < 0 {
			return fmt.Errorf("agent %q: maxSteps must not be negative", name)
		}
	}
	return nil
}

func (c *Config) validate() error {
	if err := c.validateAgents(); err != nil {
		return err
	}
	for name, srv := range c.MCP {
		normalized, err := srv.normalize(name)
		if err != nil {
			return err
		}
		c.MCP[name] = normalized
	}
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

// ExpandRoots returns Workspace.Roots as clean absolute paths.
func (c *Config) ExpandRoots() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var roots []string
	for _, r := range c.Workspace.Roots {
		if r == "~" {
			r = home
		} else if rest, ok := strings.CutPrefix(r, "~/"); ok {
			r = filepath.Join(home, rest)
		}
		if !filepath.IsAbs(r) {
			return nil, fmt.Errorf("workspace root %q must be absolute or start with ~/", r)
		}
		roots = append(roots, filepath.Clean(r))
	}
	return roots, nil
}
