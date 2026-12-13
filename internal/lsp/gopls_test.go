package lsp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadops/yolo/internal/config"
)

// TestRealGopls runs the real server when it is installed.
func TestRealGopls(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls is not installed")
	}
	t.Setenv("FAKE_LSP", "")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module demo\n\ngo 1.21\n"), 0o644)
	p := filepath.Join(dir, "main.go")
	os.WriteFile(p, []byte("package main\n\nfunc main() {\n\tvar n int = \"text\"\n\tundefinedCall()\n}\n"), 0o644)

	m := New(config.LSPConfig{}, dir)
	defer m.Close()
	got := m.Diagnose(context.Background(), p)
	if !strings.Contains(got, "(gopls) reports errors in main.go") || !strings.Contains(got, "undefined: undefinedCall") {
		t.Fatalf("got %q", got)
	}

	os.WriteFile(p, []byte("package main\n\nfunc main() {}\n"), 0o644)
	if got := m.Diagnose(context.Background(), p); got != "" {
		t.Fatalf("a fixed file should report nothing: %q", got)
	}
}
