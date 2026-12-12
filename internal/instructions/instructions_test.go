package instructions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func contents(files []File) string {
	var parts []string
	for _, f := range files {
		parts = append(parts, f.Content)
	}
	return strings.Join(parts, "|")
}

func TestLoadOrderGlobalThenOuterToInner(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".claude/CLAUDE.md"), "claude-global")
	write(t, filepath.Join(home, ".config/opencode/AGENTS.md"), "opencode-global")
	write(t, filepath.Join(home, ".config/yolo/AGENTS.md"), "yolo-global")
	write(t, filepath.Join(home, "code/CLAUDE.md"), "parent")
	write(t, filepath.Join(home, "code/proj/AGENTS.md"), "project")
	write(t, filepath.Join(home, "AGENTS.md"), "home-itself-is-not-searched")

	got := contents(Load(filepath.Join(home, "code/proj"), home))
	want := "yolo-global|claude-global|opencode-global|parent|project"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestAgentsPreferredOverClaudeInSameDir(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "p")
	write(t, filepath.Join(dir, "AGENTS.md"), "agents")
	write(t, filepath.Join(dir, "CLAUDE.md"), "claude")
	if got := contents(Load(dir, home)); got != "agents" {
		t.Fatalf("got %q", got)
	}
	os.Remove(filepath.Join(dir, "AGENTS.md"))
	if got := contents(Load(dir, home)); got != "claude" {
		t.Fatalf("fallback: got %q", got)
	}
}

func TestSymlinkAndDuplicateContentLoadedOnce(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".config/opencode/AGENTS.md"), "same rules")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".config/opencode/AGENTS.md"), filepath.Join(home, ".claude/CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(home, "p/CLAUDE.md"), "same rules")
	if files := Load(filepath.Join(home, "p"), home); len(files) != 1 {
		t.Fatalf("want one copy, got %d: %v", len(files), Paths(files))
	}
}

func TestOutsideHomeOnlySearchesCwd(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	write(t, filepath.Join(outside, "AGENTS.md"), "here")
	write(t, filepath.Join(filepath.Dir(outside), "AGENTS.md"), "never-read-parent")
	if got := contents(Load(outside, home)); got != "here" {
		t.Fatalf("got %q", got)
	}
	os.Remove(filepath.Join(filepath.Dir(outside), "AGENTS.md"))
}

func TestCwdIsHomeSearchesOnlyHome(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, "AGENTS.md"), "home")
	if got := contents(Load(home, home)); got != "home" {
		t.Fatalf("got %q", got)
	}
}

func TestEmptyMissingAndTruncated(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "p")
	write(t, filepath.Join(dir, "AGENTS.md"), "   \n")
	if files := Load(dir, home); len(files) != 0 {
		t.Fatalf("blank file should be skipped: %v", files)
	}
	write(t, filepath.Join(dir, "AGENTS.md"), strings.Repeat("x", maxFileBytes+500))
	files := Load(dir, home)
	if len(files) != 1 || !files[0].Truncated || len(files[0].Content) != maxFileBytes {
		t.Fatalf("truncation: %+v", files)
	}
	if !strings.Contains(Format(files), "[file truncated]") {
		t.Fatal("format should flag truncation")
	}
}

func TestFormat(t *testing.T) {
	if Format(nil) != "" {
		t.Fatal("no files, no section")
	}
	out := Format([]File{{Path: "/a/AGENTS.md", Content: "be nice"}})
	if !strings.Contains(out, "## /a/AGENTS.md") || !strings.Contains(out, "be nice") {
		t.Fatalf("out = %q", out)
	}
}
