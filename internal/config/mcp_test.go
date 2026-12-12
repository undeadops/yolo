package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPConfigParsesAndInfersType(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{"mcp": {
		"files": {"command": ["npx", "-y", "server-files"], "environment": {"A": "1"}},
		"api":   {"url": "https://x.example/mcp", "headers": {"Authorization": "Bearer ${T}"}, "trust": true, "timeout": 5000},
		"off":   {"type": "remote", "url": "http://localhost:1/mcp", "enabled": false}
	}}`)
	t.Chdir(dir)
	cfg, err := Load(user)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MCP["files"].Type != MCPLocal || cfg.MCP["api"].Type != MCPRemote {
		t.Fatalf("types not inferred: %+v", cfg.MCP)
	}
	if !cfg.MCP["api"].Trust || cfg.MCP["api"].Timeout != 5000 {
		t.Fatalf("api = %+v", cfg.MCP["api"])
	}
	if cfg.MCP["off"].IsEnabled() || !cfg.MCP["files"].IsEnabled() {
		t.Fatal("enabled flag not honored")
	}
}

func TestMCPConfigRejectsBadEntries(t *testing.T) {
	for name, body := range map[string]string{
		"no command":    `{"mcp":{"x":{"type":"local"}}}`,
		"bad url":       `{"mcp":{"x":{"url":"ftp://nope"}}}`,
		"bad type":      `{"mcp":{"x":{"type":"carrier-pigeon"}}}`,
		"bad transport": `{"mcp":{"x":{"url":"http://a/mcp","transport":"smoke"}}}`,
		"empty":         `{"mcp":{"x":{}}}`,
	} {
		dir := t.TempDir()
		user := writeFile(t, dir, "user.json", body)
		t.Chdir(dir)
		if _, err := Load(user); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestMCPOAuthSettingForms(t *testing.T) {
	cases := map[string]MCPOAuth{
		`{"url":"http://a/mcp","oauth":false}`:                                             {Disabled: true},
		`{"url":"http://a/mcp","oauth":true}`:                                              {},
		`{"url":"http://a/mcp","oauth":{"clientId":"c","clientSecret":"s","scope":"a b"}}`: {ClientID: "c", ClientSecret: "s", Scope: "a b"},
	}
	for body, want := range cases {
		var s MCPServer
		if err := json.Unmarshal([]byte(body), &s); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if s.OAuth == nil || *s.OAuth != want {
			t.Errorf("%s -> %+v, want %+v", body, s.OAuth, want)
		}
	}
	var s MCPServer
	if err := json.Unmarshal([]byte(`{"oauth":"yes"}`), &s); err == nil {
		t.Fatal("a string is not a valid oauth setting")
	}
	out, _ := json.Marshal(MCPServer{URL: "http://a/mcp", OAuth: &MCPOAuth{Disabled: true}})
	if !strings.Contains(string(out), `"oauth":false`) {
		t.Fatalf("disabled should marshal as false: %s", out)
	}
}

func TestExpandEnv(t *testing.T) {
	t.Setenv("MCP_T", "tok")
	for in, want := range map[string]string{
		"env:MCP_T":          "tok",
		"Bearer ${MCP_T}":    "Bearer tok",
		"plain":              "plain",
		"${MCP_MISSING_VAR}": "",
		"$notbraced":         "$notbraced",
	} {
		if got := ExpandEnv(in); got != want {
			t.Errorf("ExpandEnv(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSetAndRemoveMCPServerKeepsOtherSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "yolo.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	original := `{
  "model": "omlx/x",
  "provider": {"omlx": {"type": "openai-compat", "options": {"baseURL": "http://h/v1"}}},
  "mcp": {"keep": {"url": "https://k.example/mcp"}}
}`
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := MCPServer{URL: "https://new.example/mcp", Headers: map[string]string{"X": "${V}"}}
	if err := SetMCPServer(path, "new", srv, false); err != nil {
		t.Fatal(err)
	}
	if err := SetMCPServer(path, "new", srv, false); err == nil {
		t.Fatal("adding a duplicate must fail without replace")
	}
	if err := SetMCPServer(path, "new", MCPServer{Command: []string{"cmd", "arg"}}, true); err != nil {
		t.Fatalf("replace failed: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("file must stay loadable: %v", err)
	}
	if cfg.Model != "omlx/x" || cfg.Provider["omlx"].Options.BaseURL != "http://h/v1" {
		t.Fatalf("other settings lost: %+v", cfg)
	}
	if cfg.MCP["keep"].URL != "https://k.example/mcp" || cfg.MCP["new"].Type != MCPLocal {
		t.Fatalf("mcp = %+v", cfg.MCP)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}

	removed, err := RemoveMCPServer(path, "new")
	if err != nil || !removed {
		t.Fatalf("remove: %v %v", removed, err)
	}
	if removed, _ := RemoveMCPServer(path, "new"); removed {
		t.Fatal("second remove should report nothing removed")
	}
	if cfg, _ := Load(path); len(cfg.MCP) != 1 {
		t.Fatalf("keep should remain: %+v", cfg.MCP)
	}
}

func TestSetMCPServerCreatesFileAndValidates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "yolo.json")
	if err := SetMCPServer(path, "bad", MCPServer{URL: "nope"}, false); err == nil {
		t.Fatal("invalid server must be rejected before writing")
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("nothing should be written for an invalid server")
	}
	if err := SetMCPServer(path, "ok", MCPServer{URL: "https://a.example/mcp"}, false); err != nil {
		t.Fatal(err)
	}
	if cfg, err := Load(path); err != nil || cfg.MCP["ok"].URL == "" {
		t.Fatalf("created file should load: %+v %v", cfg, err)
	}
}

func TestMCPOverlayMergesByName(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{"mcp":{"a":{"url":"https://u.example/mcp"},"b":{"url":"https://b.example/mcp"}}}`)
	writeFile(t, dir, "yolo.json", `{"mcp":{"a":{"url":"https://p.example/mcp"}}}`)
	t.Chdir(dir)
	cfg, err := Load(user)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MCP["a"].URL != "https://p.example/mcp" || cfg.MCP["b"].URL == "" {
		t.Fatalf("overlay wrong: %+v", cfg.MCP)
	}
}
