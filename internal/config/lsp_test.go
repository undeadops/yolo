package config

import (
	"encoding/json"
	"testing"
)

func parseLSP(t *testing.T, body string) LSPConfig {
	t.Helper()
	var w struct {
		LSP LSPConfig `json:"lsp"`
	}
	if err := json.Unmarshal([]byte(`{"lsp":`+body+`}`), &w); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return w.LSP
}

func TestLSPConfigForms(t *testing.T) {
	if !parseLSP(t, `false`).Off {
		t.Fatal("false turns language servers off")
	}
	var none LSPConfig
	if none.Off {
		t.Fatal("on by default")
	}
	l := parseLSP(t, `{"gopls":{"disabled":true},"zls":{"command":["zls"],"extensions":[".zig"],"rootMarkers":["build.zig"]}}`)
	if !l.Servers["gopls"].Disabled || l.Servers["zls"].Command[0] != "zls" || l.Servers["zls"].RootMarkers[0] != "build.zig" {
		t.Fatalf("%+v", l)
	}
	var bad struct {
		LSP LSPConfig `json:"lsp"`
	}
	if err := json.Unmarshal([]byte(`{"lsp":"yes"}`), &bad); err == nil {
		t.Fatal("a string is not a valid lsp setting")
	}
}

func TestLSPConfigMerge(t *testing.T) {
	var cfg LSPConfig
	cfg.merge(parseLSP(t, `{"gopls":{"command":["gopls","-v"]}}`))
	cfg.merge(parseLSP(t, `{"gopls":{"extensions":[".go"]}}`))
	g := cfg.Servers["gopls"]
	if len(g.Command) != 2 || g.Extensions[0] != ".go" {
		t.Fatalf("later files override only the fields they set: %+v", g)
	}
	cfg.merge(parseLSP(t, `true`))
	if len(cfg.Servers) != 0 || cfg.Off {
		t.Fatalf("true resets: %+v", cfg)
	}
	cfg.merge(parseLSP(t, `false`))
	if !cfg.Off {
		t.Fatal("false turns it off")
	}
}
