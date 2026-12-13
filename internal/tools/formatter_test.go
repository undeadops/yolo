package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/formatter"
)

// newFormattedWS returns a workspace with the real formatter wired in, writing diagnostics
// to /dev/null. The file it formats (w.Root/a.go) writes gofmt output back into w.Root.
func newFormattedWS(t *testing.T) *Workspace {
	t.Helper()
	w := newWS(t, true)
	nul, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nul.Close() })
	w.Formatter = formatter.New(nul, nul)
	return w
}

func TestWriteFileTriggersFormatter(t *testing.T) {
	w := newFormattedWS(t)
	resp, err := w.writeFile(context.Background(), writeInput{Path: "a.go", Content: "package main\nfunc foo( ){ }\n"}, fantasy.ToolCall{})
	if text(t, resp, err); resp.IsError {
		t.Fatalf("write failed: %s", resp.Content)
	}
	data, _ := os.ReadFile(filepath.Join(w.Root, "a.go"))
	if string(data) != "package main\n\nfunc foo() {}\n" {
		t.Fatalf("file not formatted to:\n%q", data)
	}
}

func TestEditFileTriggersFormatter(t *testing.T) {
	w := newFormattedWS(t)
	put(t, w, "notes.txt", "keep this   \n")
	resp, err := w.editFile(context.Background(), editInput{Path: "notes.txt", OldString: "keep this   ", NewString: "keep that"}, fantasy.ToolCall{})
	if text(t, resp, err); resp.IsError {
		t.Fatalf("edit failed: %s", resp.Content)
	}
	data, _ := os.ReadFile(filepath.Join(w.Root, "notes.txt"))
	if string(data) != "keep that\n" { // gofmt trimmed trailing spaces and added a final newline.
		t.Fatalf("edit not formatted to:\n%q", data)
	}
}
