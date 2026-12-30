package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func withChange(t *testing.T) *Model {
	t.Helper()
	m := sized(t, 140, 30)
	m.sessionID = "s1"
	seedTurn(t, m, "s1", "main.go", "package main\n\nfunc a() {}\n", "package main\n\nfunc a() {}\n\nfunc b() {}\n")
	return m
}

func TestPaneListsChangedFilesWithCounts(t *testing.T) {
	m := withChange(t)
	view := plain(m.View().Content)
	for _, want := range []string{"Changes", "main.go", "+2", "-0"} {
		if !strings.Contains(view, want) {
			t.Errorf("pane is missing %q:\n%s", want, view)
		}
	}
}

func TestDiffCommandShowsUnifiedDiffInTranscript(t *testing.T) {
	m := withChange(t)
	m.command("/diff 1")
	last := m.blocks[len(m.blocks)-1]
	if last.kind != blockDiff || !strings.Contains(last.text, "+func b() {}") || !strings.Contains(last.text, "--- a/main.go") {
		t.Fatalf("last block = %+v", last)
	}
}

func TestDiffCommandMatchesByPathAndReportsMisses(t *testing.T) {
	m := withChange(t)
	m.command("/diff main")
	if m.blocks[len(m.blocks)-1].kind != blockDiff {
		t.Fatal("a path fragment should select the file")
	}
	m.command("/diff nothere")
	if got := lastNotice(t, m); !strings.Contains(got, "no changed file matches") {
		t.Errorf("notice = %q", got)
	}
}

func TestDiffCommandWithNoChanges(t *testing.T) {
	m := sized(t, 140, 30)
	m.command("/diff")
	if got := lastNotice(t, m); !strings.Contains(got, "no files changed") {
		t.Errorf("notice = %q", got)
	}
}

func TestClickingAChangedFileInThePaneOpensItsDiff(t *testing.T) {
	m := withChange(t)
	_, start, shown := m.paneContent(paneWidth - 2)
	if shown != 1 {
		t.Fatalf("shown = %d", shown)
	}
	m.Update(tea.MouseClickMsg{X: m.mainWidth() + 4, Y: start, Button: tea.MouseLeft})
	if last := m.blocks[len(m.blocks)-1]; last.kind != blockDiff {
		t.Fatalf("a click on the file row should add its diff, got %+v", last)
	}
}
