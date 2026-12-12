package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy"
)

type fixedApprover bool

func (a fixedApprover) Approve(context.Context, string, string) (bool, error) { return bool(a), nil }

func newWS(t *testing.T, approve bool) *Workspace {
	t.Helper()
	return &Workspace{Root: t.TempDir(), Approver: fixedApprover(approve), Seen: NewSeenFiles()}
}

func put(t *testing.T, w *Workspace, rel, body string) {
	t.Helper()
	path := filepath.Join(w.Root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func text(t *testing.T, resp fantasy.ToolResponse, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return resp.Content
}

func TestResolveRejectsEscape(t *testing.T) {
	w := newWS(t, true)
	for _, p := range []string{"../x", "/etc/passwd", "a/../../x"} {
		if _, err := w.resolve(p); err == nil {
			t.Errorf("resolve(%q) should fail", p)
		}
	}
	if _, err := w.resolve("a/b.txt"); err != nil {
		t.Fatal(err)
	}
}

func TestReadFileLines(t *testing.T) {
	w := newWS(t, true)
	put(t, w, "f.txt", "a\nb\nc\nd")
	resp, err := w.readFile(context.Background(), readInput{Path: "f.txt", Offset: 2, Limit: 2}, fantasy.ToolCall{})
	if got := text(t, resp, err); got != "b\nc" {
		t.Fatalf("got %q", got)
	}
}

func TestWriteRequiresApproval(t *testing.T) {
	w := newWS(t, false)
	resp, err := w.writeFile(context.Background(), writeInput{Path: "x.txt", Content: "hi"}, fantasy.ToolCall{})
	text(t, resp, err)
	if !resp.IsError {
		t.Fatal("expected denial")
	}
	if _, err := os.Stat(filepath.Join(w.Root, "x.txt")); err == nil {
		t.Fatal("file must not be written when denied")
	}
}

func TestWriteCreatesDirs(t *testing.T) {
	w := newWS(t, true)
	resp, err := w.writeFile(context.Background(), writeInput{Path: "a/b/x.txt", Content: "hi"}, fantasy.ToolCall{})
	text(t, resp, err)
	if data, _ := os.ReadFile(filepath.Join(w.Root, "a/b/x.txt")); string(data) != "hi" {
		t.Fatalf("got %q", data)
	}
}

func TestEditFile(t *testing.T) {
	w := newWS(t, true)
	put(t, w, "f.txt", "one two two")
	ctx := context.Background()

	resp, err := w.editFile(ctx, editInput{Path: "f.txt", OldString: "two", NewString: "2"}, fantasy.ToolCall{})
	if text(t, resp, err); !resp.IsError {
		t.Fatal("ambiguous edit must fail")
	}
	resp, err = w.editFile(ctx, editInput{Path: "f.txt", OldString: "missing", NewString: "x"}, fantasy.ToolCall{})
	if text(t, resp, err); !resp.IsError {
		t.Fatal("missing string must fail")
	}
	resp, err = w.editFile(ctx, editInput{Path: "f.txt", OldString: "one", NewString: "1"}, fantasy.ToolCall{})
	if text(t, resp, err); resp.IsError {
		t.Fatalf("edit failed: %s", resp.Content)
	}
	if data, _ := os.ReadFile(filepath.Join(w.Root, "f.txt")); string(data) != "1 two two" {
		t.Fatalf("got %q", data)
	}
}

func TestGlob(t *testing.T) {
	w := newWS(t, true)
	put(t, w, "main.go", "")
	put(t, w, "internal/a/b.go", "")
	put(t, w, "internal/a/b.txt", "")
	put(t, w, ".git/x.go", "")
	ctx := context.Background()

	resp, err := w.glob(ctx, globInput{Pattern: "*.go"}, fantasy.ToolCall{})
	got := text(t, resp, err)
	if !strings.Contains(got, "main.go") || !strings.Contains(got, "internal/a/b.go") || strings.Contains(got, ".git") {
		t.Fatalf("*.go got %q", got)
	}
	resp, err = w.glob(ctx, globInput{Pattern: "internal/**/*.go"}, fantasy.ToolCall{})
	if got := text(t, resp, err); got != "internal/a/b.go" {
		t.Fatalf("internal/**/*.go got %q", got)
	}
}

func TestGrep(t *testing.T) {
	w := newWS(t, true)
	put(t, w, "a.go", "foo\nbar needle\n")
	put(t, w, "b.txt", "needle\n")
	resp, err := w.grep(context.Background(), grepInput{Pattern: "needle", Glob: "*.go"}, fantasy.ToolCall{})
	if got := text(t, resp, err); got != "a.go:2:bar needle" {
		t.Fatalf("got %q", got)
	}
}

func TestBash(t *testing.T) {
	w := newWS(t, true)
	ctx := context.Background()
	resp, err := w.bash(ctx, bashInput{Command: "echo hi && pwd"}, fantasy.ToolCall{})
	got := text(t, resp, err)
	if !strings.HasPrefix(got, "hi\n") {
		t.Fatalf("got %q", got)
	}
	resp, err = w.bash(ctx, bashInput{Command: "exit 3"}, fantasy.ToolCall{})
	if got := text(t, resp, err); !resp.IsError || !strings.Contains(got, "exit status 3") {
		t.Fatalf("got %q", got)
	}
	denied := newWS(t, false)
	resp, err = denied.bash(ctx, bashInput{Command: "echo hi"}, fantasy.ToolCall{})
	if text(t, resp, err); !resp.IsError {
		t.Fatal("expected denial")
	}
}

func TestExtraRoots(t *testing.T) {
	w := newWS(t, true)
	other := t.TempDir()
	w.ExtraRoots = []string{other}
	if _, err := w.resolve(filepath.Join(other, "x.go")); err != nil {
		t.Fatalf("extra root should be allowed: %v", err)
	}
	if _, err := w.resolve(filepath.Join(filepath.Dir(other), "elsewhere")); err == nil {
		t.Fatal("sibling of extra root must be rejected")
	}
}

func TestGlobInExtraRootShowsAbsolutePath(t *testing.T) {
	w := newWS(t, true)
	other := t.TempDir()
	w.ExtraRoots = []string{other}
	if err := os.WriteFile(filepath.Join(other, "o.go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	resp, err := w.glob(context.Background(), globInput{Pattern: "*.go", Path: other}, fantasy.ToolCall{})
	if got := text(t, resp, err); got != filepath.Join(other, "o.go") {
		t.Fatalf("got %q", got)
	}
}

func TestSearchHonorsGitignore(t *testing.T) {
	w := newWS(t, true)
	put(t, w, ".gitignore", "build/\n*.log\n")
	put(t, w, "keep.go", "needle")
	put(t, w, "build/gen.go", "needle")
	put(t, w, "debug.log", "needle")
	put(t, w, "node_modules/dep/index.js", "needle")
	put(t, w, "sub/.gitignore", "local.txt\n")
	put(t, w, "sub/local.txt", "needle")
	put(t, w, "sub/ok.txt", "needle")

	resp, err := w.grep(context.Background(), grepInput{Pattern: "needle"}, fantasy.ToolCall{})
	got := text(t, resp, err)
	for _, want := range []string{"keep.go:1:needle", "sub/ok.txt:1:needle"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	for _, bad := range []string{"build/", "debug.log", "node_modules", "local.txt"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q should be ignored, got %q", bad, got)
		}
	}
}

func TestSearchPathOutsideRootsRejected(t *testing.T) {
	w := newWS(t, true)
	resp, err := w.glob(context.Background(), globInput{Pattern: "*", Path: "/etc"}, fantasy.ToolCall{})
	if text(t, resp, err); !resp.IsError {
		t.Fatal("expected error for path outside roots")
	}
}

func TestMaxOutputOverride(t *testing.T) {
	w := newWS(t, true)
	w.MaxOutput = 10
	put(t, w, "big.txt", strings.Repeat("z", 100))
	resp, err := w.readFile(context.Background(), readInput{Path: "big.txt"}, fantasy.ToolCall{})
	got := text(t, resp, err)
	if !strings.HasPrefix(got, strings.Repeat("z", 10)) || !strings.Contains(got, "[output truncated]") || len(got) > 40 {
		t.Fatalf("got %q", got)
	}
}

func TestListDir(t *testing.T) {
	w := newWS(t, true)
	put(t, w, "main.go", "")
	put(t, w, "internal/a/b.go", "")
	put(t, w, ".git/config", "")
	ctx := context.Background()

	resp, err := w.listDir(ctx, listInput{}, fantasy.ToolCall{})
	if got := text(t, resp, err); got != "internal/\nmain.go" {
		t.Fatalf("root = %q", got)
	}
	resp, err = w.listDir(ctx, listInput{Path: "internal"}, fantasy.ToolCall{})
	if got := text(t, resp, err); got != "a/" {
		t.Fatalf("internal = %q", got)
	}
	resp, err = w.listDir(ctx, listInput{Path: "/etc"}, fantasy.ToolCall{})
	if text(t, resp, err); !resp.IsError {
		t.Fatal("outside the roots must fail")
	}
	resp, err = w.listDir(ctx, listInput{Path: "missing"}, fantasy.ToolCall{})
	if text(t, resp, err); !resp.IsError {
		t.Fatal("missing directory must fail")
	}
}

func TestWriteRefusesToOverwriteUnreadFile(t *testing.T) {
	w := newWS(t, true)
	put(t, w, "notes.txt", "precious")
	ctx := context.Background()

	resp, err := w.writeFile(ctx, writeInput{Path: "notes.txt", Content: "hello"}, fantasy.ToolCall{})
	if got := text(t, resp, err); !resp.IsError || !strings.Contains(got, "read_file first") {
		t.Fatalf("expected a read-first error, got %q", got)
	}
	if data, _ := os.ReadFile(filepath.Join(w.Root, "notes.txt")); string(data) != "precious" {
		t.Fatalf("file was overwritten: %q", data)
	}

	if resp, err := w.readFile(ctx, readInput{Path: "notes.txt"}, fantasy.ToolCall{}); text(t, resp, err) != "precious" {
		t.Fatal("read failed")
	}
	resp, err = w.writeFile(ctx, writeInput{Path: "notes.txt", Content: "hello"}, fantasy.ToolCall{})
	if text(t, resp, err); resp.IsError {
		t.Fatalf("overwrite after reading should work: %s", resp.Content)
	}
}

func TestWriteNewAndEmptyAndOwnFilesAreFree(t *testing.T) {
	w := newWS(t, true)
	put(t, w, "empty.txt", "")
	ctx := context.Background()
	for _, p := range []string{"new.txt", "empty.txt"} {
		resp, err := w.writeFile(ctx, writeInput{Path: p, Content: "v1"}, fantasy.ToolCall{})
		if text(t, resp, err); resp.IsError {
			t.Fatalf("%s: %s", p, resp.Content)
		}
	}
	resp, err := w.writeFile(ctx, writeInput{Path: "new.txt", Content: "v2"}, fantasy.ToolCall{})
	if text(t, resp, err); resp.IsError {
		t.Fatalf("rewriting a file the tool just wrote should work: %s", resp.Content)
	}
}

func TestEditCountsAsSeen(t *testing.T) {
	w := newWS(t, true)
	put(t, w, "f.txt", "one")
	ctx := context.Background()
	w.editFile(ctx, editInput{Path: "f.txt", OldString: "one", NewString: "two"}, fantasy.ToolCall{})
	resp, err := w.writeFile(ctx, writeInput{Path: "f.txt", Content: "three"}, fantasy.ToolCall{})
	if text(t, resp, err); resp.IsError {
		t.Fatalf("got %s", resp.Content)
	}
}

func TestSeenSharedAcrossWorkspaceCopies(t *testing.T) {
	w := newWS(t, true)
	put(t, w, "a.txt", "x")
	copied := *w // the engine copies the workspace each turn
	copied.readFile(context.Background(), readInput{Path: "a.txt"}, fantasy.ToolCall{})
	resp, err := w.writeFile(context.Background(), writeInput{Path: "a.txt", Content: "y"}, fantasy.ToolCall{})
	if text(t, resp, err); resp.IsError {
		t.Fatalf("a read through a copy must count: %s", resp.Content)
	}
}
