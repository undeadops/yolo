package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/formatter"
)

// recordingFormatter rewrites a file to upper case, as a stand-in formatter.
type recordingFormatter struct{ files []string }

func (r *recordingFormatter) FormatFile(_ context.Context, path string) string {
	r.files = append(r.files, path)
	data, _ := os.ReadFile(path)
	upper := strings.ToUpper(string(data))
	if upper == string(data) {
		return ""
	}
	os.WriteFile(path, []byte(upper), 0o644)
	return "formatted with shout"
}

func TestWriteAndEditPassThroughTheFormatter(t *testing.T) {
	w := newWS(t, true)
	rec := &recordingFormatter{}
	w.Formatter = rec
	ctx := context.Background()

	resp, err := w.writeFile(ctx, writeInput{Path: "a.txt", Content: "hello\n"}, fantasy.ToolCall{})
	got := text(t, resp, err)
	if resp.IsError || !strings.HasPrefix(got, "wrote a.txt") || !strings.Contains(got, "formatted with shout") || !strings.Contains(got, "read the file again") {
		t.Fatalf("the model must be told its bytes changed: %q", got)
	}
	if data, _ := os.ReadFile(filepath.Join(w.Root, "a.txt")); string(data) != "HELLO\n" {
		t.Fatalf("file = %q", data)
	}

	resp, err = w.editFile(ctx, editInput{Path: "a.txt", OldString: "HELLO", NewString: "bye"}, fantasy.ToolCall{})
	if got := text(t, resp, err); resp.IsError || !strings.Contains(got, "formatted with shout") {
		t.Fatalf("edit result = %q", got)
	}
	if data, _ := os.ReadFile(filepath.Join(w.Root, "a.txt")); string(data) != "BYE\n" {
		t.Fatalf("edit not formatted: %q", data)
	}
	if len(rec.files) != 2 {
		t.Fatalf("both tools should format, got %v", rec.files)
	}

	// Already formatted: nothing to report.
	resp, err = w.writeFile(ctx, writeInput{Path: "b.txt", Content: "ALREADY\n"}, fantasy.ToolCall{})
	if got := text(t, resp, err); got != "wrote b.txt" {
		t.Fatalf("no change, no note: %q", got)
	}
}

func TestNoFormatterMeansNoChange(t *testing.T) {
	w := newWS(t, true)
	resp, err := w.writeFile(context.Background(), writeInput{Path: "a.txt", Content: "hello"}, fantasy.ToolCall{})
	if got := text(t, resp, err); got != "wrote a.txt" {
		t.Fatalf("got %q", got)
	}
	if data, _ := os.ReadFile(filepath.Join(w.Root, "a.txt")); string(data) != "hello" {
		t.Fatalf("file = %q", data)
	}
}

func TestDeniedWriteIsNotFormattedAndFailedWriteStillWorks(t *testing.T) {
	w := newWS(t, false)
	rec := &recordingFormatter{}
	w.Formatter = rec
	resp, _ := w.writeFile(context.Background(), writeInput{Path: "x.txt", Content: "hi"}, fantasy.ToolCall{})
	if !resp.IsError || len(rec.files) != 0 {
		t.Fatalf("a denied write formats nothing: %+v %v", resp, rec.files)
	}
}

func TestRealFormatterOnAGoFile(t *testing.T) {
	if _, err := exec.LookPath("gofmt"); err != nil {
		t.Skip("gofmt is not installed")
	}
	w := newWS(t, true)
	w.Formatter = formatter.New(config.FormatterConfig{}, w.Root)
	resp, err := w.writeFile(context.Background(), writeInput{Path: "a.go", Content: "package main\nfunc foo( ){ }\n"}, fantasy.ToolCall{})
	if got := text(t, resp, err); resp.IsError || !strings.Contains(got, "formatted with gofmt") {
		t.Fatalf("got %q", got)
	}
	if data, _ := os.ReadFile(filepath.Join(w.Root, "a.go")); string(data) != "package main\n\nfunc foo() {}\n" {
		t.Fatalf("file = %q", data)
	}
	// An edit that breaks the syntax: gofmt fails, the edit still lands untouched.
	resp, err = w.editFile(context.Background(), editInput{Path: "a.go", OldString: "foo() {}", NewString: "foo( {"}, fantasy.ToolCall{})
	if got := text(t, resp, err); resp.IsError || strings.Contains(got, "formatted") {
		t.Fatalf("a failing formatter must not fail or decorate the edit: %q", got)
	}
	if data, _ := os.ReadFile(filepath.Join(w.Root, "a.go")); !strings.Contains(string(data), "foo( {") {
		t.Fatalf("the edit must stay as written: %q", data)
	}
}
