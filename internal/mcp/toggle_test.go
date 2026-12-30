package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/tools"
)

func offered(m *Manager) map[string]bool {
	got := map[string]bool{}
	for name := range byName(m.Tools(nil, &tools.Workspace{Root: "."})) {
		got[name] = true
	}
	return got
}

func TestSetEnabledTurnsAServerOffAndOnForTheSession(t *testing.T) {
	f := newFleet()
	m := start(t, servers("a", "b"), Options{Transport: f.transport})

	c, err := m.SetEnabled(context.Background(), "a", false)
	if err != nil || c.State != StateDisabled || c.Before != 3 {
		t.Fatalf("off: %+v, %v", c, err)
	}
	if !strings.Contains(c.String(), "3 tools no longer sent") {
		t.Errorf("message = %q", c.String())
	}
	if got := offered(m); got["a_echo"] || !got["b_echo"] {
		t.Fatalf("after off only b's tools should be offered: %v", got)
	}

	c, err = m.SetEnabled(context.Background(), "a", true)
	if err != nil || c.State != StateConnected || c.After != 3 {
		t.Fatalf("on: %+v, %v", c, err)
	}
	if got := offered(m); !got["a_echo"] {
		t.Fatalf("after on a's tools should be back: %v", got)
	}
	if f.count("a") != 2 {
		t.Errorf("a should have connected twice, got %d", f.count("a"))
	}
}

func TestSetEnabledIsANoOpWhenAlreadyInThatState(t *testing.T) {
	f := newFleet()
	m := start(t, servers("a"), Options{Transport: f.transport})
	c, err := m.SetEnabled(context.Background(), "a", true)
	if err != nil || c.Action != "unchanged" || f.count("a") != 1 {
		t.Fatalf("%+v, %v, connects %d", c, err, f.count("a"))
	}
	if !strings.Contains(c.String(), "already on") {
		t.Errorf("message = %q", c.String())
	}
}

func TestSetEnabledUnknownServer(t *testing.T) {
	m := start(t, servers("a"), Options{Transport: newFleet().transport})
	if _, err := m.SetEnabled(context.Background(), "nope", false); err == nil {
		t.Fatal("expected an error for an unknown server")
	}
}

func TestReloadRestoresWhatTheConfigSaysAfterASessionToggle(t *testing.T) {
	f := newFleet()
	cfg := servers("a")
	m := start(t, cfg, Options{Transport: f.transport, Source: func() (map[string]config.MCPServer, error) { return cfg, nil }})
	if _, err := m.SetEnabled(context.Background(), "a", false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := offered(m); !got["a_echo"] {
		t.Fatalf("reload should bring a back, as the config enables it: %v", got)
	}
}

func TestStatusSizesToolDefinitions(t *testing.T) {
	m := start(t, servers("a"), Options{Transport: newFleet().transport})
	st := m.Status()
	if len(st) != 1 || st[0].ToolTokens <= 0 {
		t.Fatalf("status = %+v", st)
	}
}
