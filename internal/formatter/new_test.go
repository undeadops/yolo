package formatter

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// runOnce returns the on-disk content after RunOnce writes to path.
func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RunOnce(context.Background(), path, content); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	data, _ := os.ReadFile(path)
	return string(data)
}

func TestGoFmtFormats(t *testing.T) {
	dir := t.TempDir()
	in := "package main\nfunc foo( ){ }\n"
	if got := write(t, dir, "a.go", in); got != "package main\n\nfunc foo() {}\n" {
		t.Fatalf("gofmt got %q", got)
	}
}

func TestNoMatchOnUnknownLang(t *testing.T) {
	dir := t.TempDir()
	if got := write(t, dir, "script.xyz", "x"); got != "x" {
		t.Fatalf("unknown extension changed: %q", got)
	}
}

func TestEditorConfigFinalNewline(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".editorconfig"), []byte("[*.log]\nfinal_newline = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := write(t, dir, "notes.log", "hello\n")
	if got != "hello" {
		t.Fatalf("final_newline=false got %q", got)
	}
}

func TestEditorConfigTrailingWhitespace(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".editorconfig"), []byte("[*.txt]\ntrim_trailing_whitespace = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := write(t, dir, "notes.txt", "keep this   \n")
	if got != "keep this\n" {
		t.Fatalf("trim_trailing_whitespace got %q", got)
	}
}
