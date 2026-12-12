// Package tools implements the file and shell tools the agent can call.
package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"charm.land/fantasy"
)

// DefaultMaxOutput caps each tool result unless Workspace.MaxOutput is set.
const DefaultMaxOutput = 30 * 1024

// Approver decides whether a mutating action may run.
type Approver interface {
	Approve(ctx context.Context, action, detail string) (bool, error)
}

// Workspace confines file tools to Root plus any ExtraRoots. Relative paths
// resolve against Root, and bash starts there.
type Workspace struct {
	Root       string
	ExtraRoots []string
	Approver   Approver
	MaxOutput  int // bytes per tool result; 0 means DefaultMaxOutput
	// Seen records files the model has read or written, so write_file can
	// refuse to overwrite one it has never looked at. Share one value across
	// turns; nil means nothing counts as seen.
	Seen *SeenFiles
}

// SeenFiles is a concurrency-safe set of absolute paths.
type SeenFiles struct {
	mu    sync.Mutex
	paths map[string]bool
}

func NewSeenFiles() *SeenFiles { return &SeenFiles{paths: map[string]bool{}} }

func (s *SeenFiles) add(path string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths[path] = true
}

func (s *SeenFiles) has(path string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paths[path]
}

// All returns every tool bound to the workspace.
func (w *Workspace) All() []fantasy.AgentTool {
	return []fantasy.AgentTool{
		fantasy.NewParallelAgentTool("read_file", "Read a text file. Optional offset/limit select lines (1-based).", w.readFile),
		fantasy.NewAgentTool("write_file", "Create or overwrite a file with the given content.", w.writeFile),
		fantasy.NewAgentTool("edit_file", "Replace one exact occurrence of old_string with new_string in a file.", w.editFile),
		fantasy.NewParallelAgentTool("list_dir", "List the entries of one directory; subdirectories end with /. Use this to see a project's layout.", w.listDir),
		fantasy.NewParallelAgentTool("glob", "List files matching a glob such as *.go or internal/**/*.go.", w.glob),
		fantasy.NewParallelAgentTool("grep", "Search file contents with a regular expression.", w.grep),
		fantasy.NewAgentTool("bash", "Run a shell command in the workspace root.", w.bash),
	}
}

// resolve returns an absolute path for p, rejecting anything outside every root.
func (w *Workspace) resolve(p string) (string, error) {
	abs := p
	if !filepath.IsAbs(p) {
		abs = filepath.Join(w.Root, p)
	}
	abs = filepath.Clean(abs)
	for _, root := range append([]string{w.Root}, w.ExtraRoots...) {
		if within(root, abs) {
			return abs, nil
		}
	}
	return "", fmt.Errorf("path %q is outside the allowed roots", p)
}

func within(root, abs string) bool {
	rel, err := filepath.Rel(root, abs)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// display shows abs relative to Root when inside it, otherwise as-is.
func (w *Workspace) display(abs string) string {
	if within(w.Root, abs) {
		if rel, err := filepath.Rel(w.Root, abs); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return abs
}

// approve asks the Approver; a nil Approver denies everything.
func (w *Workspace) approve(ctx context.Context, action, detail string) (bool, error) {
	if w.Approver == nil {
		return false, nil
	}
	return w.Approver.Approve(ctx, action, detail)
}

// Truncate caps s at the per-result limit.
func (w *Workspace) Truncate(s string) string {
	limit := w.MaxOutput
	if limit <= 0 {
		limit = DefaultMaxOutput
	}
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "\n[output truncated]"
}

func denied() fantasy.ToolResponse {
	return fantasy.NewTextErrorResponse("permission denied by user")
}
