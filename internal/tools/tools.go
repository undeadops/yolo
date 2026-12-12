// Package tools implements the file and shell tools the agent can call.
package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/fantasy"
)

const maxOutputBytes = 30 * 1024

// Approver decides whether a mutating action may run.
type Approver interface {
	Approve(ctx context.Context, action, detail string) (bool, error)
}

// Workspace confines file tools to a root directory.
type Workspace struct {
	Root     string
	Approver Approver
}

// All returns every tool bound to the workspace.
func (w *Workspace) All() []fantasy.AgentTool {
	return []fantasy.AgentTool{
		fantasy.NewParallelAgentTool("read_file", "Read a text file. Optional offset/limit select lines (1-based).", w.readFile),
		fantasy.NewAgentTool("write_file", "Create or overwrite a file with the given content.", w.writeFile),
		fantasy.NewAgentTool("edit_file", "Replace one exact occurrence of old_string with new_string in a file.", w.editFile),
		fantasy.NewParallelAgentTool("glob", "List files matching a glob such as *.go or internal/**/*.go.", w.glob),
		fantasy.NewParallelAgentTool("grep", "Search file contents with a regular expression.", w.grep),
		fantasy.NewAgentTool("bash", "Run a shell command in the workspace root.", w.bash),
	}
}

// resolve returns an absolute path for p, rejecting anything outside Root.
func (w *Workspace) resolve(p string) (string, error) {
	abs := p
	if !filepath.IsAbs(p) {
		abs = filepath.Join(w.Root, p)
	}
	abs = filepath.Clean(abs)
	rel, err := filepath.Rel(w.Root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q is outside the workspace", p)
	}
	return abs, nil
}

// approve asks the Approver; a nil Approver denies everything.
func (w *Workspace) approve(ctx context.Context, action, detail string) (bool, error) {
	if w.Approver == nil {
		return false, nil
	}
	return w.Approver.Approve(ctx, action, detail)
}

func truncate(s string) string {
	if len(s) <= maxOutputBytes {
		return s
	}
	return s[:maxOutputBytes] + "\n[output truncated]"
}

func denied() fantasy.ToolResponse {
	return fantasy.NewTextErrorResponse("permission denied by user")
}
