package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadops/yolo/internal/config"
)

type wireRequest struct {
	Model    string            `json:"model"`
	Messages []json.RawMessage `json:"messages"`
	Tools    json.RawMessage   `json:"tools"`
}

func parseWire(t *testing.T, body string) wireRequest {
	t.Helper()
	var r wireRequest
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("bad request: %v\n%s", err, body)
	}
	return r
}

// A server that caches prefixes (llama.cpp, oMLX) only gets a hit when each
// request starts with the previous one's exact bytes. This sends a tool step,
// a second turn, and a third turn from a fresh engine on the same store (as
// after a restart), and checks every request begins with the one before it.
func TestEachRequestStartsWithTheBytesOfThePreviousOne(t *testing.T) {
	srv := newScripted(t,
		toolCall("readFile", `{"file_path":"f.txt"}`), // sloppy spelling: repaired before it runs
		say("it says 42"),
		say("second answer"),
		say("third answer"),
	)
	eng := newEngine(t, srv.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	if err := os.WriteFile(filepath.Join(eng.Workspace.Root, "f.txt"), []byte("file-contents-42\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "read f.txt"}, Events{})
	if err != nil {
		t.Fatal(err)
	}
	res, err = eng.Run(context.Background(), Turn{SessionID: res.SessionID, ModelRef: "fake/m", Prompt: "and what else?"}, Events{})
	if err != nil {
		t.Fatal(err)
	}
	restarted := &Engine{Config: eng.Config, Workspace: eng.Workspace, Store: eng.Store, Models: eng.Models}
	if _, err := restarted.Run(context.Background(), Turn{SessionID: res.SessionID, ModelRef: "fake/m", Prompt: "one more"}, Events{}); err != nil {
		t.Fatal(err)
	}

	bodies := srv.requests()
	if len(bodies) != 4 {
		t.Fatalf("expected 4 requests, got %d", len(bodies))
	}
	reqs := make([]wireRequest, len(bodies))
	for i, b := range bodies {
		reqs[i] = parseWire(t, b)
	}
	for i := 1; i < len(reqs); i++ {
		prev, next := reqs[i-1], reqs[i]
		if len(next.Messages) <= len(prev.Messages) {
			t.Fatalf("request %d should add messages: %d then %d", i, len(prev.Messages), len(next.Messages))
		}
		for j, m := range prev.Messages {
			if !bytes.Equal(m, next.Messages[j]) {
				t.Fatalf("request %d changed message %d of the previous one:\n was: %s\n now: %s", i, j, m, next.Messages[j])
			}
		}
		if !bytes.Equal(prev.Tools, next.Tools) {
			t.Fatalf("request %d: the tool list changed:\n was: %.300s\n now: %.300s", i, prev.Tools, next.Tools)
		}
		if prev.Model != next.Model {
			t.Fatalf("request %d: model %q then %q", i, prev.Model, next.Model)
		}
	}
	if len(reqs[0].Tools) < 10 {
		t.Fatal("the test should be looking at real tool definitions")
	}
}
