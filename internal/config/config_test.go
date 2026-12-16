package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadOverlaysProjectFile(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{
		"model": "omlx/a",
		"provider": {"omlx": {"type": "openai-compat", "options": {"baseURL": "http://u/v1"}}}
	}`)
	writeFile(t, dir, "yolo.json", `{
		"model": "omlx/b",
		"provider": {"omlx": {"type": "openai-compat", "options": {"baseURL": "http://p/v1"}}}
	}`)
	t.Chdir(dir)

	cfg, err := Load(user)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "omlx/b" || cfg.Provider["omlx"].Options.BaseURL != "http://p/v1" {
		t.Fatalf("project file did not win: %+v", cfg)
	}
}

func TestLoadRejectsBadProvider(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{"provider": {"x": {"type": "openai-compat"}}}`)
	t.Chdir(dir)
	if _, err := Load(user); err == nil {
		t.Fatal("expected error for missing baseURL")
	}
}

func TestParseModelRef(t *testing.T) {
	p, m, err := ParseModelRef("omlx/org/model-7b")
	if err != nil || p != "omlx" || m != "org/model-7b" {
		t.Fatalf("got %q %q %v", p, m, err)
	}
	if _, _, err := ParseModelRef("nomodel"); err == nil {
		t.Fatal("expected error")
	}
}

func TestResolveSecret(t *testing.T) {
	t.Setenv("YOLO_TEST_KEY", "s3cret")
	if got := ResolveSecret("env:YOLO_TEST_KEY"); got != "s3cret" {
		t.Fatalf("got %q", got)
	}
	if got := ResolveSecret("literal"); got != "literal" {
		t.Fatalf("got %q", got)
	}
}

func TestExpandRoots(t *testing.T) {
	home, _ := os.UserHomeDir()
	cfg := &Config{Workspace: Workspace{Roots: []string{"~/code", "/opt/x/"}}}
	got, err := cfg.ExpandRoots()
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != filepath.Join(home, "code") || got[1] != "/opt/x" {
		t.Fatalf("got %v", got)
	}
	bad := &Config{Workspace: Workspace{Roots: []string{"relative/dir"}}}
	if _, err := bad.ExpandRoots(); err == nil {
		t.Fatal("relative root must be rejected")
	}
}

func TestModelHints(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{"provider":{"omlx":{"type":"openai-compat","options":{"baseURL":"http://x/v1"},
		"models":{"org/qwen":{"contextTokens":32768,"toolOutputBytes":8000,"maxSteps":20}}}}}`)
	t.Chdir(dir)
	cfg, err := Load(user)
	if err != nil {
		t.Fatal(err)
	}
	h := cfg.ModelHints("omlx", "org/qwen")
	if h.ContextTokens != 32768 || h.ToolOutputBytes != 8000 || h.MaxSteps != 20 {
		t.Fatalf("hints = %+v", h)
	}
	if z := cfg.ModelHints("omlx", "other"); z != (Model{}) {
		t.Fatalf("unknown model should have zero hints, got %+v", z)
	}
}

func TestCompactionThresholds(t *testing.T) {
	for _, c := range []struct {
		in       Compaction
		at, keep int
	}{
		{Compaction{}, 90, 25},
		{Compaction{AtPercent: 70, KeepPercent: 20}, 70, 20},
		{Compaction{AtPercent: 5}, 90, 25},    // nonsense: use defaults
		{Compaction{AtPercent: 99}, 90, 25},   // nonsense
		{Compaction{KeepPercent: 90}, 90, 25}, // keeping more than the threshold makes no sense
		{Compaction{AtPercent: 20}, 20, 15},   // low threshold: keep stays below it
	} {
		if at, keep := c.in.Thresholds(); at != c.at || keep != c.keep {
			t.Errorf("%+v -> %d/%d, want %d/%d", c.in, at, keep, c.at, c.keep)
		}
	}
}

func TestCompactionConfigOverlay(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{"compaction":{"atPercent":70}}`)
	writeFile(t, dir, "yolo.json", `{"compaction":{"disabled":true}}`)
	t.Chdir(dir)
	cfg, err := Load(user)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Compact.Disabled {
		t.Fatalf("project file should win: %+v", cfg.Compact)
	}
}

func TestAgentsConfig(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{
		"provider": {
			"omlx": {"type": "openai-compat", "options": {"baseURL": "http://h/v1"}},
			"claude": {"type": "anthropic"}
		},
		"agents": {
			"consult":  {"model": "claude/claude-opus-5-5", "trust": true},
			"explorer": {"model": "omlx/gemma", "tools": "readonly", "maxSteps": 12, "description": "finds code"}
		}
	}`)
	t.Chdir(dir)
	cfg, err := Load(user)
	if err != nil {
		t.Fatal(err)
	}
	if a := cfg.Agents["consult"]; a.Model != "claude/claude-opus-5-5" || !a.Trust {
		t.Fatalf("consult = %+v", a)
	}
	if a := cfg.Agents["explorer"]; a.MaxSteps != 12 || a.Tools != "readonly" || a.Description != "finds code" {
		t.Fatalf("explorer = %+v", a)
	}
}

func TestAgentsConfigRejectsBadEntries(t *testing.T) {
	providers := `"provider": {"omlx": {"type": "openai-compat", "options": {"baseURL": "http://h/v1"}}},`
	for name, agents := range map[string]string{
		"no model":         `{"x": {}}`,
		"bad model ref":    `{"x": {"model": "nomodel"}}`,
		"unknown provider": `{"x": {"model": "ghost/m"}}`,
		"bad tools":        `{"x": {"model": "omlx/m", "tools": "everything"}}`,
		"bad name":         `{"Has Space": {"model": "omlx/m"}}`,
		"negative steps":   `{"x": {"model": "omlx/m", "maxSteps": -1}}`,
	} {
		dir := t.TempDir()
		user := writeFile(t, dir, "user.json", `{`+providers+`"agents": `+agents+`}`)
		t.Chdir(dir)
		if _, err := Load(user); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestAgentsOverlayMergesByName(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{
		"provider": {"omlx": {"type": "openai-compat", "options": {"baseURL": "http://h/v1"}}},
		"agents": {"a": {"model": "omlx/one"}, "b": {"model": "omlx/two"}}}`)
	writeFile(t, dir, "yolo.json", `{"agents": {"a": {"model": "omlx/override"}}}`)
	t.Chdir(dir)
	cfg, err := Load(user)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agents["a"].Model != "omlx/override" || cfg.Agents["b"].Model != "omlx/two" {
		t.Fatalf("agents = %+v", cfg.Agents)
	}
}

func TestQuietExitSetting(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{"quietExit": true}`)
	t.Chdir(dir)
	cfg, err := Load(user)
	if err != nil || !cfg.QuietExit {
		t.Fatalf("%+v %v", cfg, err)
	}
	if cfg2, _ := Load(writeFile(t, dir, "other.json", `{}`)); cfg2.QuietExit {
		t.Fatal("off by default")
	}
}

func TestMaxConcurrentIsReadFromTheProviderOptions(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"provider":{"omlx":{"type":"openai-compat","options":{"baseURL":"http://x/v1","maxConcurrent":1}}}}`), &c); err != nil {
		t.Fatal(err)
	}
	if got := c.Provider["omlx"].Options.MaxConcurrent; got != 1 {
		t.Fatalf("maxConcurrent = %d", got)
	}
}
