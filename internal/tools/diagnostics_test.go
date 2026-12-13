package tools

import (
	"context"
	"os"
	"strings"
	"testing"

	"charm.land/fantasy"
)

// order records the sequence formatter, then diagnoser, and what the diagnoser saw.
type diagnoser struct {
	seen string
	note string
}

func (d *diagnoser) Diagnose(_ context.Context, path string) string {
	data, _ := os.ReadFile(path)
	d.seen = string(data)
	return d.note
}

func TestEditsReportLanguageServerErrorsAfterFormatting(t *testing.T) {
	w := newWS(t, true)
	w.Formatter = &recordingFormatter{} // upper-cases the file
	d := &diagnoser{note: "\n\nThe language server (x) reports errors in a.txt:\n  line 1:1 boom"}
	w.Diagnostics = d
	ctx := context.Background()

	resp, err := w.writeFile(ctx, writeInput{Path: "a.txt", Content: "hello\n"}, fantasy.ToolCall{})
	got := text(t, resp, err)
	if !strings.Contains(got, "formatted with shout") || !strings.HasSuffix(got, "line 1:1 boom") {
		t.Fatalf("write result: %q", got)
	}
	if d.seen != "HELLO\n" {
		t.Fatalf("diagnostics run on the formatted bytes, saw %q", d.seen)
	}

	resp, err = w.editFile(ctx, editInput{Path: "a.txt", OldString: "HELLO", NewString: "bye"}, fantasy.ToolCall{})
	if got := text(t, resp, err); !strings.HasSuffix(got, "line 1:1 boom") {
		t.Fatalf("edit result: %q", got)
	}
}

func TestNoDiagnosticsLeavesResultsAlone(t *testing.T) {
	w := newWS(t, true)
	w.Diagnostics = &diagnoser{}
	resp, err := w.writeFile(context.Background(), writeInput{Path: "a.txt", Content: "x"}, fantasy.ToolCall{})
	if got := text(t, resp, err); got != "wrote a.txt" {
		t.Fatalf("got %q", got)
	}
}
