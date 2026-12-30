package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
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
