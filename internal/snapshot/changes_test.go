package snapshot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNetKeepsFirstBeforeAndLastAfter(t *testing.T) {
	got := Net(
		[]Change{{Path: "a", Existed: true, Before: []byte("1"), After: []byte("2")}, {Path: "b", Existed: true, Before: []byte("x"), After: []byte("y")}},
		[]Change{{Path: "a", Existed: true, Before: []byte("2"), After: []byte("3")}, {Path: "b", Existed: true, Before: []byte("y"), After: []byte("x")}},
	)
	if len(got) != 1 || got[0].Path != "a" || string(got[0].Before) != "1" || string(got[0].After) != "3" {
		t.Fatalf("got %+v; want only a, 1 -> 3 (b ended as it began)", got)
	}
}

func TestStoreChangesSkipsUndoneTurns(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	file := filepath.Join(t.TempDir(), "f.txt")
	push := func(before, after string) {
		t.Helper()
		turn := Turn{Changes: []Change{{Path: file, Existed: true, Before: []byte(before), After: []byte(after)}}}
		if err := s.Push("s", turn); err != nil {
			t.Fatal(err)
		}
	}
	push("one", "two")
	push("two", "three")
	if err := os.WriteFile(file, []byte("three"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := s.Changes("s")
	if err != nil || len(got) != 1 || string(got[0].Before) != "one" || string(got[0].After) != "three" {
		t.Fatalf("got %+v, err %v", got, err)
	}
	if _, err := s.Undo("s", false); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Changes("s")
	if len(got) != 1 || string(got[0].After) != "two" {
		t.Fatalf("after undo got %+v, want one -> two", got)
	}
}

func TestPeekReadsCurrentContentsWithoutDraining(t *testing.T) {
	var r Recorder
	file := filepath.Join(t.TempDir(), "f.txt")
	_ = os.WriteFile(file, []byte("old"), 0o644)
	r.Before(file)
	_ = os.WriteFile(file, []byte("new"), 0o644)
	got := r.Peek()
	if len(got) != 1 || string(got[0].After) != "new" {
		t.Fatalf("peek = %+v", got)
	}
	if again := r.Drain(); len(again.Changes) != 1 {
		t.Fatal("Peek must not clear the recorder")
	}
}
