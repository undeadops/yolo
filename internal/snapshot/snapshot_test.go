package snapshot

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

// edit imitates a tool: Before, change the file, After.
func edit(r *Recorder, p, body string, t *testing.T) {
	r.Before(p)
	write(t, p, body)
	r.After(p)
}

func TestUndoRedoOverwriteAndCreate(t *testing.T) {
	dir := t.TempDir()
	old, fresh := filepath.Join(dir, "old.txt"), filepath.Join(dir, "new.txt")
	write(t, old, "v0")
	s := &Store{Dir: filepath.Join(dir, "snaps")}

	var r Recorder
	edit(&r, old, "v1", t)
	edit(&r, old, "v2", t) // twice in one turn: one undo step
	edit(&r, fresh, "hello", t)
	if err := s.Push("sess", r.Drain()); err != nil {
		t.Fatal(err)
	}

	rep, err := s.Undo("sess", false)
	if err != nil || len(rep.Files) != 2 {
		t.Fatalf("undo: %+v %v", rep, err)
	}
	if read(t, old) != "v0" || read(t, fresh) != "<missing>" {
		t.Fatalf("after undo: old=%q new=%q", read(t, old), read(t, fresh))
	}
	if rep, _ := s.Undo("sess", false); !rep.Nothing {
		t.Fatalf("second undo should have nothing: %+v", rep)
	}

	if rep, err = s.Redo("sess", false); err != nil || len(rep.Files) != 2 {
		t.Fatalf("redo: %+v %v", rep, err)
	}
	if read(t, old) != "v2" || read(t, fresh) != "hello" {
		t.Fatalf("after redo: old=%q new=%q", read(t, old), read(t, fresh))
	}
}

func TestUndoStepsBackOneTurnAtATime(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f.txt")
	write(t, f, "a")
	s := &Store{Dir: filepath.Join(dir, "snaps")}
	for _, body := range []string{"b", "c"} {
		var r Recorder
		edit(&r, f, body, t)
		if err := s.Push("s", r.Drain()); err != nil {
			t.Fatal(err)
		}
	}
	s.Undo("s", false)
	if read(t, f) != "b" {
		t.Fatalf("one undo: %q", read(t, f))
	}
	s.Undo("s", false)
	if read(t, f) != "a" {
		t.Fatalf("two undos: %q", read(t, f))
	}
}

func TestConflictTouchesNothingUnlessForced(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt")
	write(t, a, "a0")
	write(t, b, "b0")
	s := &Store{Dir: filepath.Join(dir, "snaps")}
	var r Recorder
	edit(&r, a, "a1", t)
	edit(&r, b, "b1", t)
	s.Push("s", r.Drain())

	write(t, b, "edited by hand") // the user changed b afterwards

	rep, err := s.Undo("s", false)
	if err != nil || len(rep.Conflicts) != 1 || rep.Conflicts[0] != b {
		t.Fatalf("want one conflict on b: %+v %v", rep, err)
	}
	if read(t, a) != "a1" || read(t, b) != "edited by hand" {
		t.Fatalf("a conflict must change nothing: a=%q b=%q", read(t, a), read(t, b))
	}
	if rep, err = s.Undo("s", true); err != nil || len(rep.Files) != 2 {
		t.Fatalf("forced undo: %+v %v", rep, err)
	}
	if read(t, a) != "a0" || read(t, b) != "b0" {
		t.Fatalf("forced: a=%q b=%q", read(t, a), read(t, b))
	}
}

func TestNewTurnDiscardsRedo(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f.txt")
	write(t, f, "a")
	s := &Store{Dir: filepath.Join(dir, "snaps")}
	var r Recorder
	edit(&r, f, "b", t)
	s.Push("s", r.Drain())
	s.Undo("s", false)
	edit(&r, f, "c", t)
	s.Push("s", r.Drain())
	if rep, _ := s.Redo("s", false); !rep.Nothing {
		t.Fatalf("redo after new work should be empty: %+v", rep)
	}
	s.Undo("s", false)
	if read(t, f) != "a" {
		t.Fatalf("got %q", read(t, f))
	}
}

func TestUnchangedFilesAndShellFlag(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f.txt")
	write(t, f, "same")
	var r Recorder
	edit(&r, f, "same", t)
	if turn := r.Drain(); !turn.Empty() {
		t.Fatalf("no-op edit should not be a change: %+v", turn)
	}
	r.Shell()
	turn := r.Drain()
	if !turn.Shell || len(turn.Changes) != 0 {
		t.Fatalf("%+v", turn)
	}
	s := &Store{Dir: filepath.Join(dir, "snaps")}
	edit(&r, f, "x", t)
	r.Shell()
	s.Push("s", r.Drain())
	if rep, _ := s.Undo("s", false); !rep.Shell {
		t.Fatalf("report should mention shell: %+v", rep)
	}
}

func TestPersistsAcrossStores(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f.txt")
	write(t, f, "a")
	snaps := filepath.Join(dir, "snaps")
	var r Recorder
	edit(&r, f, "b", t)
	(&Store{Dir: snaps}).Push("s", r.Drain())
	if rep, err := (&Store{Dir: snaps}).Undo("s", false); err != nil || len(rep.Files) != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
}
