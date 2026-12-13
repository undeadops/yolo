package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/snapshot"
)

// seedTurn pretends a turn changed file from before to after.
func seedTurn(t *testing.T, m *Model, session, file, before, after string) {
	t.Helper()
	path := filepath.Join(m.eng.Workspace.Root, file)
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	var r snapshot.Recorder
	r.Before(path)
	if err := os.WriteFile(path, []byte(after), 0o644); err != nil {
		t.Fatal(err)
	}
	r.After(path)
	store := snapshot.Store{Dir: filepath.Join(m.eng.Store.DataDir(), "undo")}
	if err := store.Push(session, r.Drain()); err != nil {
		t.Fatal(err)
	}
}

func TestUndoRevertsFilesAndTellsTheModelOnce(t *testing.T) {
	m, _ := newModel(t)
	m.sessionID = "s1"
	seedTurn(t, m, "s1", "a.txt", "old", "new")

	m.command("/undo")
	if b, _ := os.ReadFile(filepath.Join(m.eng.Workspace.Root, "a.txt")); string(b) != "old" {
		t.Fatalf("file = %q", b)
	}
	if !strings.Contains(lastNotice(t, m), "reverted 1 file(s): a.txt") {
		t.Fatalf("notice: %s", lastNotice(t, m))
	}

	first := m.withUndoNote("carry on")
	if !strings.HasPrefix(first, undoNotePrefix) || !strings.Contains(first, "a.txt") || !strings.HasSuffix(first, "carry on") {
		t.Fatalf("the model is told what changed: %q", first)
	}
	if again := m.withUndoNote("next"); again != "next" {
		t.Fatalf("the note goes out once: %q", again)
	}
	if got := stripUndoNote(first); got != "carry on" {
		t.Fatalf("history shows what the user typed: %q", got)
	}

	m.command("/redo")
	if b, _ := os.ReadFile(filepath.Join(m.eng.Workspace.Root, "a.txt")); string(b) != "new" {
		t.Fatalf("redo: %q", b)
	}
}

func TestUndoConflictSaysWhatToDo(t *testing.T) {
	m, _ := newModel(t)
	m.sessionID = "s1"
	seedTurn(t, m, "s1", "a.txt", "old", "new")
	path := filepath.Join(m.eng.Workspace.Root, "a.txt")
	os.WriteFile(path, []byte("mine"), 0o644)

	m.command("/undo")
	if b, _ := os.ReadFile(path); string(b) != "mine" {
		t.Fatalf("a conflict leaves the file alone: %q", b)
	}
	if got := lastNotice(t, m); !strings.Contains(got, "a.txt") || !strings.Contains(got, "/undo force") {
		t.Fatalf("notice: %s", got)
	}
	if m.undoNote != "" {
		t.Fatal("nothing changed, so the model is told nothing")
	}
	m.command("/undo force")
	if b, _ := os.ReadFile(path); string(b) != "old" {
		t.Fatalf("force: %q", b)
	}
}

func TestUndoWithNothingToUndo(t *testing.T) {
	m, _ := newModel(t)
	m.command("/undo")
	if !strings.Contains(lastNotice(t, m), "nothing to undo") {
		t.Fatalf("notice: %s", lastNotice(t, m))
	}
}

func TestInputHistoryIgnoresTheUndoNote(t *testing.T) {
	msgs := []fantasy.Message{fantasy.NewUserMessage(undoNotePrefix + "the user reverted x]\n\nfix it")}
	if got := userPrompts(msgs); len(got) != 1 || got[0] != "fix it" {
		t.Fatalf("%v", got)
	}
}
