package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/lsp"
	"github.com/undeadops/yolo/internal/mcp"
)

func sized(t *testing.T, w, h int) *Model {
	t.Helper()
	m, _ := newModel(t)
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m
}

func TestPaneShowsOnWideTerminalAndTogglesWithCtrlO(t *testing.T) {
	m := sized(t, 140, 30)
	if !m.paneVisible() || m.mainWidth() != 140-paneWidth {
		t.Fatalf("pane should be on by default: visible %v, main width %d", m.paneVisible(), m.mainWidth())
	}
	if !strings.Contains(plain(m.View().Content), "Context") {
		t.Error("the pane should show a Context section")
	}
	m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if m.paneVisible() || m.mainWidth() != 140 || m.vp.Width() != 140 {
		t.Errorf("ctrl+o should hide the pane: visible %v, main %d, viewport %d", m.paneVisible(), m.mainWidth(), m.vp.Width())
	}
	if strings.Contains(plain(m.View().Content), "Context") {
		t.Error("the pane is still drawn after toggling it off")
	}
}

func TestPaneNeverShowsOnNarrowTerminal(t *testing.T) {
	m := sized(t, 80, 24)
	if m.paneVisible() || m.mainWidth() != 80 {
		t.Errorf("narrow terminal: visible %v, main width %d", m.paneVisible(), m.mainWidth())
	}
}

func TestPaneStartsOffWhenConfigured(t *testing.T) {
	m, _ := newModel(t)
	m.eng.Config.HidePane = true
	m2 := New(m.eng, "", m.modelRef)
	m2.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	if m2.paneVisible() {
		t.Error("hidePane should start with the pane off")
	}
}

func TestClickInPaneDoesNotSelect(t *testing.T) {
	m := sized(t, 140, 30)
	m.vp.SetContent(strings.Repeat("some words here\n", 5))
	m.plain = strings.Split(strings.Repeat("some words here\n", 5), "\n")
	click(m, m.mainWidth()+3, 1)
	if m.sel.dragging || m.sel.active {
		t.Error("a click in the pane started a selection")
	}
}

type fakeLSP struct{ servers []lsp.Status }

func (fakeLSP) Diagnose(context.Context, string) string { return "" }
func (f fakeLSP) Status() []lsp.Status                  { return f.servers }

func TestPaneListsLanguageServersAndTheirErrors(t *testing.T) {
	m := sized(t, 140, 30)
	m.eng.Workspace.Diagnostics = fakeLSP{[]lsp.Status{
		{Name: "gopls", State: "ready", Errors: 2, Files: []lsp.FileProblems{{Path: "internal/tui/pane.go", Errors: 2}}},
		{Name: "pyright", State: "idle"},
	}}
	view := plain(m.View().Content)
	for _, want := range []string{"LSP", "gopls", "2 errors", "pane.go 2", "pyright", "idle"} {
		if !strings.Contains(view, want) {
			t.Errorf("pane is missing %q:\n%s", want, view)
		}
	}
}

func TestPaneOmitsLSPWhenThereIsNone(t *testing.T) {
	m := sized(t, 140, 30)
	m.eng.Workspace.Diagnostics = nil
	if strings.Contains(plain(m.View().Content), "LSP") {
		t.Error("no language server support should leave the section out")
	}
}

func TestPaneWindowFollowsWhatTheServerLaterReports(t *testing.T) {
	m := sized(t, 140, 30)
	m.ctxTokens = 50000
	if view := plain(m.View().Content); !strings.Contains(view, "window unknown") {
		t.Fatalf("test setup: the window should start unknown:\n%s", view)
	}
	providerID, modelID, err := config.ParseModelRef(m.modelRef)
	if err != nil {
		t.Fatal(err)
	}
	p := m.eng.Config.Provider[providerID]
	p.Models = map[string]config.Model{modelID: {ContextTokens: 64000}}
	m.eng.Config.Provider[providerID] = p
	view := plain(m.View().Content)
	if strings.Contains(view, "of 0") || !strings.Contains(view, "of 64") || !strings.Contains(view, "prune ") {
		t.Errorf("the pane kept the stale window:\n%s", view)
	}
}

func TestPaneShowsAServerThatIsSwitchedOff(t *testing.T) {
	m := sized(t, 140, 30)
	off := false
	m.eng.MCP = mcp.NewManager(map[string]config.MCPServer{
		"honeycomb": {Type: config.MCPRemote, URL: "https://example.invalid/mcp", Enabled: &off},
	}, nil, mcp.Options{})
	view := plain(m.View().Content)
	for _, want := range []string{"MCP", "/mcp on|off", "honeycomb", "off"} {
		if !strings.Contains(view, want) {
			t.Errorf("pane is missing %q:\n%s", want, view)
		}
	}
}

func TestMCPOnAndOffNeedAServerName(t *testing.T) {
	m := sized(t, 140, 30)
	m.eng.MCP = mcp.NewManager(nil, nil, mcp.Options{})
	m.command("/mcp off")
	if got := lastNotice(t, m); !strings.Contains(got, "usage: /mcp off NAME") {
		t.Errorf("notice = %q", got)
	}
}
