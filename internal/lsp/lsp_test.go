package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/undeadops/yolo/internal/config"
)

// TestMain lets the test binary double as a fake language server: with
// FAKE_LSP set it speaks LSP on stdio instead of running tests.
func TestMain(m *testing.M) {
	if mode := os.Getenv("FAKE_LSP"); mode != "" {
		runFake(mode)
		return
	}
	os.Exit(m.Run())
}

func send(v any) {
	body, _ := json.Marshal(v)
	fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(body), body)
}

func publish(uri string, diags []map[string]any) {
	send(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics",
		"params": map[string]any{"uri": uri, "diagnostics": diags}})
}

func problem(sev, line int, msg string) map[string]any {
	return map[string]any{"severity": sev, "message": msg,
		"range": map[string]any{"start": map[string]int{"line": line, "character": 4}, "end": map[string]int{"line": line, "character": 8}}}
}

func runFake(mode string) {
	r := bufio.NewReader(os.Stdin)
	for {
		msg, err := readMessage(r)
		if err != nil {
			return
		}
		switch msg.Method {
		case "initialize":
			// Ask for configuration first: a real server does, and it must be answered.
			send(map[string]any{"jsonrpc": "2.0", "id": 99, "method": "workspace/configuration",
				"params": map[string]any{"items": []any{map[string]string{"section": "x"}}}})
			send(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(msg.ID), "result": map[string]any{"capabilities": map[string]any{}}})
		case "shutdown":
			send(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(msg.ID), "result": nil})
		case "exit":
			return
		case "textDocument/didOpen", "textDocument/didChange":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
				ContentChanges []struct {
					Text string `json:"text"`
				} `json:"contentChanges"`
			}
			json.Unmarshal(msg.Params, &p)
			var open struct {
				TextDocument struct{ Text string } `json:"textDocument"`
			}
			json.Unmarshal(msg.Params, &open)
			text := open.TextDocument.Text
			if len(p.ContentChanges) > 0 {
				text = p.ContentChanges[0].Text
			}
			uri := p.TextDocument.URI
			bad := strings.Contains(text, "BAD")
			switch mode {
			case "silent":
			case "crash":
				os.Exit(3)
			case "twopass": // a quick empty pass, then the real report
				publish(uri, nil)
				time.Sleep(60 * time.Millisecond)
				if bad {
					publish(uri, []map[string]any{problem(1, 2, "undefined: foo")})
				} else {
					publish(uri, nil)
				}
			case "many":
				var all []map[string]any
				for i := 0; i < 15; i++ {
					all = append(all, problem(1, i, fmt.Sprintf("error %d", i)))
				}
				publish(uri, append(all, problem(2, 0, "just a warning")))
			default:
				if bad {
					publish(uri, []map[string]any{problem(1, 2, "undefined: foo\nsecond line"), problem(2, 0, "unused import")})
				} else {
					publish(uri, nil)
				}
			}
		}
	}
}

// project makes a Go-looking folder and a manager whose "gopls" is the fake.
func project(t *testing.T, mode string) (*Manager, string) {
	t.Helper()
	t.Setenv("FAKE_LSP", mode)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(config.LSPConfig{Servers: map[string]config.LSPServer{
		"gopls": {Command: []string{os.Args[0]}},
	}}, dir)
	m.lookup = exec.LookPath
	t.Cleanup(m.Close)
	return m, dir
}

func writeGo(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReportsErrorsButNotWarnings(t *testing.T) {
	m, dir := project(t, "errors")
	p := writeGo(t, dir, "a.go", "package a\nBAD\n")
	got := m.Diagnose(context.Background(), p)
	if !strings.Contains(got, "(gopls) reports errors in a.go") || !strings.Contains(got, "line 3:5 undefined: foo second line") {
		t.Fatalf("got %q", got)
	}
	if strings.Contains(got, "unused import") {
		t.Fatalf("warnings are left out: %q", got)
	}
}

func TestCleanFileAndFixedFileReportNothing(t *testing.T) {
	m, dir := project(t, "errors")
	p := writeGo(t, dir, "a.go", "package a\nBAD\n")
	if m.Diagnose(context.Background(), p) == "" {
		t.Fatal("the broken file should report")
	}
	writeGo(t, dir, "a.go", "package a\n")
	if got := m.Diagnose(context.Background(), p); got != "" {
		t.Fatalf("a fixed file reports nothing (this is a second didChange): %q", got)
	}
}

func TestWaitsForTheFullReportAfterAQuickFirstPass(t *testing.T) {
	m, dir := project(t, "twopass")
	p := writeGo(t, dir, "a.go", "package a\nBAD\n")
	if got := m.Diagnose(context.Background(), p); !strings.Contains(got, "undefined: foo") {
		t.Fatalf("the settle wait should catch the second publish: %q", got)
	}
}

func TestSilentServerGivesNoReportAfterTheTimeout(t *testing.T) {
	old := checkTimeout
	checkTimeout = 300 * time.Millisecond
	defer func() { checkTimeout = old }()
	m, dir := project(t, "silent")
	p := writeGo(t, dir, "a.go", "package a\nBAD\n")
	start := time.Now()
	if got := m.Diagnose(context.Background(), p); got != "" {
		t.Fatalf("got %q", got)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("it must not hang on a silent server")
	}
}

func TestACrashingServerNeverBreaksTheEdit(t *testing.T) {
	m, dir := project(t, "crash")
	p := writeGo(t, dir, "a.go", "package a\nBAD\n")
	if got := m.Diagnose(context.Background(), p); got != "" {
		t.Fatalf("got %q", got)
	}
	// and a later edit does not hang or panic either
	if got := m.Diagnose(context.Background(), p); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestCapsTheNumberOfErrors(t *testing.T) {
	m, dir := project(t, "many")
	p := writeGo(t, dir, "a.go", "package a\n")
	got := m.Diagnose(context.Background(), p)
	if !strings.Contains(got, "line 10:5 error 9") || strings.Contains(got, "error 10") || !strings.Contains(got, "... and 5 more") {
		t.Fatalf("got %q", got)
	}
}

func TestNoServerForUnknownFilesMissingProgramsOrNoProject(t *testing.T) {
	m, dir := project(t, "errors")
	if got := m.Diagnose(context.Background(), writeGo(t, dir, "notes.txt", "BAD")); got != "" {
		t.Fatalf("a .txt file has no server: %q", got)
	}
	m.lookup = func(string) (string, error) { return "", fmt.Errorf("not installed") }
	if got := m.Diagnose(context.Background(), writeGo(t, dir, "a.go", "BAD")); got != "" {
		t.Fatalf("a missing program is skipped: %q", got)
	}
	m.lookup = exec.LookPath
	bare := t.TempDir() // no go.mod above it
	m2 := New(config.LSPConfig{Servers: map[string]config.LSPServer{"gopls": {Command: []string{os.Args[0]}}}}, bare)
	defer m2.Close()
	if got := m2.Diagnose(context.Background(), writeGo(t, bare, "a.go", "BAD")); got != "" {
		t.Fatalf("no project marker, no server: %q", got)
	}
}

func TestNearestProjectRootWins(t *testing.T) {
	m, dir := project(t, "errors")
	sub := filepath.Join(dir, "svc")
	os.MkdirAll(sub, 0o755)
	os.WriteFile(filepath.Join(sub, "go.mod"), []byte("module y\n"), 0o644)
	_, root, ok := m.pick(filepath.Join(sub, "a.go"))
	if !ok || root != sub {
		t.Fatalf("root = %q ok=%v", root, ok)
	}
}

func TestConfigOffAndDisabled(t *testing.T) {
	if New(config.LSPConfig{Off: true}, t.TempDir()) != nil {
		t.Fatal("off means no manager")
	}
	var nilM *Manager
	if nilM.Diagnose(context.Background(), "x.go") != "" {
		t.Fatal("a nil manager does nothing")
	}
	m := New(config.LSPConfig{Servers: map[string]config.LSPServer{"gopls": {Disabled: true}}}, t.TempDir())
	for _, s := range m.servers {
		if s.name == "gopls" {
			t.Fatal("a disabled server is not offered")
		}
	}
}

func TestParallelEditsToSeveralFilesAreSafe(t *testing.T) {
	m, dir := project(t, "errors")
	done := make(chan string, 4)
	for i := 0; i < 4; i++ {
		p := writeGo(t, dir, fmt.Sprintf("f%d.go", i), "package a\nBAD\n")
		go func() { done <- m.Diagnose(context.Background(), p) }()
	}
	for i := 0; i < 4; i++ {
		if got := <-done; !strings.Contains(got, "undefined: foo") {
			t.Fatalf("got %q", got)
		}
	}
}
