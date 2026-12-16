package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// withLines gives the model a transcript of known plain lines.
func withLines(t *testing.T, lines ...string) *Model {
	t.Helper()
	m, _ := newModel(t)
	m.vp.SetContent(strings.Join(lines, "\n"))
	m.plain = lines
	m.vp.GotoTop()
	return m
}

func click(m *Model, x, y int) {
	m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
}
func release(m *Model, x, y int) tea.Cmd {
	_, cmd := m.Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
	return cmd
}
func drag(m *Model, x, y int) {
	m.Update(tea.MouseMotionMsg{X: x, Y: y, Button: tea.MouseLeft})
}

func TestDragSelectsAndCopies(t *testing.T) {
	m := withLines(t, "hello world", "second line here")
	click(m, 6, 0)
	drag(m, 5, 1)
	cmd := release(m, 5, 1)
	if got := m.selectedText(); got != "world\nsecond" {
		t.Fatalf("selected %q", got)
	}
	if cmd == nil || m.flash == "" {
		t.Fatal("letting go should copy and say so")
	}
	if !strings.Contains(m.View().Content, "\x1b[7m") {
		t.Fatal("the selection is not drawn")
	}
	m.Update(press("a"))
	if m.sel.active || m.flash != "" {
		t.Fatal("a key press should clear the selection")
	}
}

func TestDoubleClickSelectsWordTripleLine(t *testing.T) {
	m := withLines(t, "see https://example.com/a?b=1 now")
	click(m, 10, 0)
	release(m, 10, 0)
	click(m, 10, 0)
	release(m, 10, 0)
	if got := m.selectedText(); got != "https://example.com/a?b=1" {
		t.Fatalf("word %q", got)
	}
	click(m, 10, 0)
	release(m, 10, 0)
	if got := m.selectedText(); got != "see https://example.com/a?b=1 now" {
		t.Fatalf("line %q", got)
	}
}

func TestUrlAt(t *testing.T) {
	line := "docs at https://example.com/x, and (https://b.dev/y)."
	if got := urlAt(line, 12); got != "https://example.com/x" {
		t.Fatalf("got %q", got)
	}
	if got := urlAt(line, 40); got != "https://b.dev/y" {
		t.Fatalf("got %q", got)
	}
	if got := urlAt(line, 2); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestClickOnLinkOpensIt(t *testing.T) {
	m := withLines(t, "see https://example.com now")
	click(m, 10, 0)
	if cmd := release(m, 10, 0); cmd == nil {
		t.Fatal("a plain click on a link should open it")
	}
	click(m, 1, 0)
	if cmd := release(m, 1, 0); cmd != nil {
		t.Fatal("a click off a link should do nothing")
	}
}

func TestClickBelowTranscriptIgnored(t *testing.T) {
	m := withLines(t, "hello")
	click(m, 1, m.vp.Height()+1)
	if m.sel.dragging {
		t.Fatal("the prompt is not selectable transcript")
	}
}
