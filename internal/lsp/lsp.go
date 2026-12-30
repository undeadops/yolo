// Package lsp reports compiler and type errors to the model right after it
// edits a file. It runs the project's language server (gopls, typescript,
// pyright, rust-analyzer when installed), sends it the new text and returns
// the errors it publishes. It is best-effort: it never fails an edit, and a
// server that is missing, slow or broken just means no report.
package lsp

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/undeadops/yolo/internal/config"
)

// Timeouts, variables so tests can shorten them.
var (
	startTimeout = 15 * time.Second // a server's first start (loading the project)
	checkTimeout = 6 * time.Second  // waiting for diagnostics after an edit
)

// maxReported caps how many problems one edit reports, so a broken file does
// not flood a small model's context.
const maxReported = 10

type server struct {
	name       string
	command    []string
	extensions []string
	markers    []string // files that mark a project root, nearest wins
}

var builtins = []server{
	{"gopls", []string{"gopls"}, []string{".go"}, []string{"go.work", "go.mod"}},
	{"typescript", []string{"typescript-language-server", "--stdio"},
		[]string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts"},
		[]string{"tsconfig.json", "jsconfig.json", "package.json"}},
	{"pyright", []string{"pyright-langserver", "--stdio"}, []string{".py", ".pyi"},
		[]string{"pyrightconfig.json", "pyproject.toml", "setup.py", "setup.cfg", "requirements.txt"}},
	{"rust-analyzer", []string{"rust-analyzer"}, []string{".rs"}, []string{"Cargo.toml"}},
}

var languageIDs = map[string]string{
	".go": "go", ".ts": "typescript", ".tsx": "typescriptreact", ".mts": "typescript", ".cts": "typescript",
	".js": "javascript", ".jsx": "javascriptreact", ".mjs": "javascript", ".cjs": "javascript",
	".py": "python", ".pyi": "python", ".rs": "rust",
}

// Manager starts language servers on demand and asks them about edited files.
// A nil *Manager does nothing.
type Manager struct {
	root    string
	servers []server
	lookup  func(string) (string, error)

	mu      sync.Mutex
	running map[string]*instance
	closed  bool
}

// instance is one server for one project root. ready closes when it has
// started, successfully or not.
type instance struct {
	name, root string
	c          *client
	err        error
	ready      chan struct{}
	files      map[string]counts // latest problems per file; guarded by Manager.mu
}

// New builds a Manager from the config, for files under root. It returns nil
// when language servers are turned off.
func New(cfg config.LSPConfig, root string) *Manager {
	if cfg.Off {
		return nil
	}
	m := &Manager{root: root, lookup: exec.LookPath, running: map[string]*instance{}}
	names := map[string]bool{}
	for _, b := range builtins {
		if o, ok := cfg.Servers[b.name]; ok {
			if o.Disabled {
				continue
			}
			if o.Command != nil {
				b.command = o.Command
			}
			if o.Extensions != nil {
				b.extensions = o.Extensions
			}
			if o.RootMarkers != nil {
				b.markers = o.RootMarkers
			}
		}
		names[b.name] = true
		m.servers = append(m.servers, b)
	}
	var custom []string
	for name := range cfg.Servers {
		if !names[name] {
			custom = append(custom, name)
		}
	}
	sort.Strings(custom)
	for _, name := range custom {
		o := cfg.Servers[name]
		if o.Disabled || len(o.Command) == 0 || len(o.Extensions) == 0 {
			continue
		}
		m.servers = append(m.servers, server{name, o.Command, o.Extensions, o.RootMarkers})
	}
	return m
}

// Diagnose returns a note listing the errors the language server finds in a
// file that was just written, or "" when there are none or no server applies.
func (m *Manager) Diagnose(ctx context.Context, path string) string {
	if m == nil {
		return ""
	}
	srv, root, ok := m.pick(path)
	if !ok {
		return ""
	}
	inst := m.instanceFor(srv, root)
	select {
	case <-inst.ready:
	case <-time.After(startTimeout):
		return ""
	case <-ctx.Done():
		return ""
	}
	if inst.err != nil {
		return ""
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	ext := filepath.Ext(path)
	diags := inst.c.check(ctx, fileURI(path), languageIDs[ext], string(text), checkTimeout)
	m.record(inst, path, diags)
	return m.format(srv.name, path, diags)
}

// pick chooses the server for a file and the project root it should run in:
// the nearest folder, from the file up to the workspace root, holding one of
// the server's marker files. A server whose program is not installed, or a
// file with no marker above it, gets no server.
func (m *Manager) pick(path string) (server, string, bool) {
	ext := filepath.Ext(path)
	for _, s := range m.servers {
		if !contains(s.extensions, ext) {
			continue
		}
		if _, err := m.lookup(s.command[0]); err != nil {
			continue
		}
		if root, ok := m.findRoot(filepath.Dir(path), s.markers); ok {
			return s, root, true
		}
	}
	return server{}, "", false
}

func (m *Manager) findRoot(dir string, markers []string) (string, bool) {
	for {
		for _, mk := range markers {
			if _, err := os.Stat(filepath.Join(dir, mk)); err == nil {
				return dir, true
			}
		}
		if dir == m.root || dir == filepath.Dir(dir) {
			return "", false
		}
		dir = filepath.Dir(dir)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (m *Manager) instanceFor(s server, root string) *instance {
	key := s.name + "\x00" + root
	m.mu.Lock()
	defer m.mu.Unlock()
	if inst, ok := m.running[key]; ok {
		return inst
	}
	inst := &instance{name: s.name, root: root, ready: make(chan struct{})}
	m.running[key] = inst
	if m.closed {
		inst.err = fmt.Errorf("closed")
		close(inst.ready)
		return inst
	}
	go func() {
		defer close(inst.ready)
		c, err := startClient(s.command, root)
		if err != nil {
			inst.err = err
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*startTimeout)
		defer cancel()
		if err := c.initialize(ctx, fileURI(root)); err != nil {
			c.close()
			inst.err = err
			return
		}
		inst.c = c
	}()
	return inst
}

// Close shuts every server down.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	all := make([]*instance, 0, len(m.running))
	for _, inst := range m.running {
		all = append(all, inst)
	}
	m.mu.Unlock()
	for _, inst := range all {
		<-inst.ready
		if inst.c != nil {
			inst.c.close()
		}
	}
}

func fileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

// format lists the errors, worst first by position, as a note for the tool
// result. Warnings and hints are left out: they cost context and rarely block.
func (m *Manager) format(server, path string, diags []diagnostic) string {
	var errs []diagnostic
	for _, d := range diags {
		if d.Severity == 1 {
			errs = append(errs, d)
		}
	}
	if len(errs) == 0 {
		return ""
	}
	sort.SliceStable(errs, func(i, j int) bool {
		a, b := errs[i].Range.Start, errs[j].Range.Start
		return a.Line < b.Line || (a.Line == b.Line && a.Character < b.Character)
	})
	var sb strings.Builder
	fmt.Fprintf(&sb, "\n\nThe language server (%s) reports errors in %s:", server, m.display(path))
	for i, d := range errs {
		if i == maxReported {
			fmt.Fprintf(&sb, "\n  ... and %d more", len(errs)-maxReported)
			break
		}
		msg := strings.Join(strings.Fields(d.Message), " ")
		if len(msg) > 240 {
			msg = msg[:240] + "…"
		}
		fmt.Fprintf(&sb, "\n  line %d:%d %s", d.Range.Start.Line+1, d.Range.Start.Character+1, msg)
	}
	return sb.String()
}

func (m *Manager) display(path string) string {
	if rel, err := filepath.Rel(m.root, path); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return path
}
