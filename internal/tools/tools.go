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

// Formatter formats a file that was just written and says what it did ("" if
// it changed nothing). It is best-effort: it must never fail a write.
type Formatter interface {
	FormatFile(ctx context.Context, path string) string
}

// Diagnoser reports problems in a file just written, such as compiler errors
// from a language server. It returns "" when there is nothing to say, and is
// best-effort: it must never fail a write.
type Diagnoser interface {
	Diagnose(ctx context.Context, path string) string
}

// ChangeRecorder is told about each file change and shell command so a turn can
// be undone later. It is best-effort and must never fail a tool.
type ChangeRecorder interface {
	Before(path string)
	After(path string)
	Shell()
}

// Workspace confines file tools to Root plus any ExtraRoots. Relative paths
// resolve against Root, and bash starts there.
type Workspace struct {
	Root       string
	ExtraRoots []string
	Approver   Approver
	// Asker lets the model question the user. Leave it nil when nobody is
	// there to answer (piped input), and the ask_user tool is not offered.
	Asker     Asker
	MaxOutput int // bytes per tool result; 0 means DefaultMaxOutput
	// Seen records files the model has read or written, so write_file can
	// refuse to overwrite one it has never looked at. Share one value across
	// turns; nil means nothing counts as seen.
	Seen *SeenFiles
	// Formatter, when set, runs on every file write_file and edit_file produce, so
	// edits land already formatted. nil means no formatting.
	Formatter Formatter
	// Changes, when set, records what write_file and edit_file change (and that
	// bash ran) for undo. nil means nothing is recorded.
	Changes ChangeRecorder
	// Diagnostics, when set, runs after each write_file and edit_file (after
	// formatting) and appends what it reports to the tool result.
	Diagnostics Diagnoser
	// ReadRoots are extra folders read_file and list_dir may look in, such as
	// the folders of loaded skills. They never allow writing.
	ReadRoots []string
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

// ReadOnly returns the tools that only look: reading files, listing
// directories, and searching. Sub-agents start with these.
func (w *Workspace) ReadOnly() []fantasy.AgentTool {
	return []fantasy.AgentTool{
		fantasy.NewParallelAgentTool("read_file", "Read a text file. Optional offset/limit select lines (1-based).", w.readFile),
		fantasy.NewParallelAgentTool("list_dir", "List the entries of one directory; subdirectories end with /. Use this to see a project's layout.", w.listDir),
		fantasy.NewParallelAgentTool("glob", "List files matching a glob such as *.go or internal/**/*.go.", w.glob),
		fantasy.NewParallelAgentTool("grep", "Search file contents with a regular expression.", w.grep),
	}
}

// Mutating returns the tools that change things: writing, editing, and shell
// commands. Each asks the Approver first.
func (w *Workspace) Mutating() []fantasy.AgentTool {
	return []fantasy.AgentTool{
		fantasy.NewAgentTool("write_file", "Create or overwrite a file with the given content.", w.writeFile),
		fantasy.NewAgentTool("edit_file", "Replace one exact occurrence of old_string with new_string in a file.", w.editFile),
		fantasy.NewAgentTool("bash", "Run a shell command in the workspace root.", w.bash),
	}
}

// All returns every tool bound to the workspace.
func (w *Workspace) All() []fantasy.AgentTool {
	all := append(w.ReadOnly(), w.Mutating()...)
	if w.Asker != nil {
		all = append(all, fantasy.NewAgentTool("ask_user",
			"Ask the user a question and wait for the answer. Use this instead of writing a question in your reply: you get the answer back and continue. Ask when you need a decision, a missing detail or a confirmation that your other tools cannot find; one question per call, with short options when you can.",
			w.askUser))
	}
	return all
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

// formatted runs the formatter on a file just written and returns a note for the
// tool result: the model should know its bytes were changed after the write.
func (w *Workspace) formatted(ctx context.Context, path string) string {
	if w.Formatter == nil {
		return ""
	}
	if note := w.Formatter.FormatFile(ctx, path); note != "" {
		return " (" + note + "; read the file again before editing it further)"
	}
	return ""
}

func (w *Workspace) recordBefore(path string) {
	if w.Changes != nil {
		w.Changes.Before(path)
	}
}

func (w *Workspace) recordAfter(path string) {
	if w.Changes != nil {
		w.Changes.After(path)
	}
}

// diagnosed returns a note of errors in a file just written, or "".
func (w *Workspace) diagnosed(ctx context.Context, path string) string {
	if w.Diagnostics == nil {
		return ""
	}
	return w.Diagnostics.Diagnose(ctx, path)
}

// resolveRead is resolve for tools that only look: it also accepts absolute
// paths inside ReadRoots.
func (w *Workspace) resolveRead(p string) (string, error) {
	abs, err := w.resolve(p)
	if err == nil || !filepath.IsAbs(p) {
		return abs, err
	}
	clean := filepath.Clean(p)
	for _, root := range w.ReadRoots {
		if within(root, clean) {
			return clean, nil
		}
	}
	return "", err
}
