package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadops/yolo/internal/config"
)

func TestATurnsEditsCanBeUndoneAndRedone(t *testing.T) {
	srv := newScripted(t,
		toolCall("write_file", `{"path":"made.txt","content":"hello"}`),
		toolCall("bash", `{"command":"true"}`),
		say("done"))
	eng := newEngine(t, srv.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	path := filepath.Join(eng.Workspace.Root, "made.txt")

	res, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "make it"}, Events{})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "hello" {
		t.Fatalf("file not written: %q", b)
	}

	rep, err := eng.Undo(res.SessionID, false)
	if err != nil || len(rep.Files) != 1 || !rep.Shell {
		t.Fatalf("undo: %+v %v", rep, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("undo should remove the file the turn created")
	}
	if rep, err = eng.Redo(res.SessionID, false); err != nil || len(rep.Files) != 1 {
		t.Fatalf("redo: %+v %v", rep, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "hello" {
		t.Fatalf("redo: %q", b)
	}
}

func TestAFailedTurnsEditsAreStillUndoable(t *testing.T) {
	good := newScripted(t, say("hi"))
	eng := newEngine(t, good.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	res, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "hello"}, Events{})
	if err != nil {
		t.Fatal(err)
	}
	// The next turn writes a file, then the model server fails.
	bad := newScripted(t, toolCall("write_file", `{"path":"x.txt","content":"1"}`), fail)
	p := eng.Config.Provider["fake"]
	p.Options.BaseURL = bad.URL
	eng.Config.Provider["fake"] = p
	if _, err = eng.Run(context.Background(), Turn{SessionID: res.SessionID, ModelRef: "fake/m", Prompt: "write"}, Events{}); err == nil {
		t.Fatal("the second request should fail the turn")
	}
	rep, uerr := eng.Undo(res.SessionID, false)
	if uerr != nil || len(rep.Files) != 1 {
		t.Fatalf("undo after a failed turn: %+v %v", rep, uerr)
	}
}

func TestUndoWithoutASessionDoesNothing(t *testing.T) {
	eng := newEngine(t, "http://unused", config.Model{})
	if rep, err := eng.Undo("", false); err != nil || !rep.Nothing {
		t.Fatalf("%+v %v", rep, err)
	}
}
