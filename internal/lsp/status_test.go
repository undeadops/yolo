package lsp

import (
	"context"
	"os"
	"os/exec"
	"testing"
)

func TestStatusTracksStartedServersAndProblems(t *testing.T) {
	m, dir := project(t, "errors")
	m.lookup = func(name string) (string, error) { // only the fake gopls is installed
		if name == os.Args[0] {
			return name, nil
		}
		return "", exec.ErrNotFound
	}
	if st := m.Status(); len(st) != 1 || st[0].Name != "gopls" || st[0].State != "idle" {
		t.Fatalf("before any edit the installed server is idle: %+v", st)
	}

	p := writeGo(t, dir, "a.go", "package a\nBAD\n")
	m.Diagnose(context.Background(), p)
	st := m.Status()
	if len(st) != 1 || st[0].State != "ready" || st[0].Errors != 1 || st[0].Warnings != 1 {
		t.Fatalf("after a broken edit: %+v", st)
	}
	if len(st[0].Files) != 1 || st[0].Files[0].Path != "a.go" || st[0].Files[0].Errors != 1 {
		t.Fatalf("files = %+v", st[0].Files)
	}

	writeGo(t, dir, "a.go", "package a\n")
	m.Diagnose(context.Background(), p)
	if st := m.Status(); st[0].Errors != 0 || len(st[0].Files) != 0 {
		t.Fatalf("a fixed file leaves no problems: %+v", st)
	}
}

func TestNilManagerHasNoStatus(t *testing.T) {
	var m *Manager
	if m.Status() != nil {
		t.Error("nil manager should have no status")
	}
}
