package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/fantasy"
)

type readInput struct {
	Path   string `json:"path" description:"File path, relative to the workspace root."`
	Offset int    `json:"offset,omitempty" description:"First line to return (1-based)."`
	Limit  int    `json:"limit,omitempty" description:"Maximum number of lines to return."`
}

func (w *Workspace) readFile(_ context.Context, in readInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	path, err := w.resolveRead(in.Path)
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	w.Seen.add(path)
	text := string(data)
	if in.Offset > 0 || in.Limit > 0 {
		text = sliceLines(text, in.Offset, in.Limit)
	}
	return fantasy.NewTextResponse(w.Truncate(text)), nil
}

func sliceLines(text string, offset, limit int) string {
	lines := strings.Split(text, "\n")
	start := max(offset-1, 0)
	if start > len(lines) {
		start = len(lines)
	}
	end := len(lines)
	if limit > 0 {
		end = min(start+limit, len(lines))
	}
	return strings.Join(lines[start:end], "\n")
}

type writeInput struct {
	Path    string `json:"path" description:"File path, relative to the workspace root."`
	Content string `json:"content" description:"Full file content."`
}

func (w *Workspace) writeFile(ctx context.Context, in writeInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	path, err := w.resolve(in.Path)
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	detail := fmt.Sprintf("%s (%d bytes)", in.Path, len(in.Content))
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		if !w.Seen.has(path) {
			return fantasy.NewTextErrorResponse(in.Path + " already exists and you have not read it. Read it with read_file first, then decide whether to overwrite it, edit it, or ask the user."), nil
		}
		detail += " - overwrites existing file"
	}
	ok, err := w.approve(ctx, "write_file", detail)
	if err != nil {
		return fantasy.ToolResponse{}, err
	}
	if !ok {
		return denied(), nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	w.recordBefore(path)
	if err := os.WriteFile(path, []byte(in.Content), 0o644); err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	w.Seen.add(path)
	note := w.formatted(ctx, path)
	w.recordAfter(path)
	return fantasy.NewTextResponse("wrote " + in.Path + note + w.diagnosed(ctx, path)), nil
}

type editInput struct {
	Path      string `json:"path" description:"File path, relative to the workspace root."`
	OldString string `json:"old_string" description:"Exact text to replace. Must occur exactly once."`
	NewString string `json:"new_string" description:"Replacement text."`
}

func (w *Workspace) editFile(ctx context.Context, in editInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	path, err := w.resolve(in.Path)
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	if in.OldString == "" {
		return fantasy.NewTextErrorResponse("old_string must not be empty"), nil
	}
	switch n := strings.Count(string(data), in.OldString); n {
	case 1:
	case 0:
		return fantasy.NewTextErrorResponse("old_string not found"), nil
	default:
		return fantasy.NewTextErrorResponse(fmt.Sprintf("old_string occurs %d times; add context to make it unique", n)), nil
	}
	ok, err := w.approve(ctx, "edit_file", in.Path+"\n-"+in.OldString+"\n+"+in.NewString)
	if err != nil {
		return fantasy.ToolResponse{}, err
	}
	if !ok {
		return denied(), nil
	}
	updated := strings.Replace(string(data), in.OldString, in.NewString, 1)
	w.recordBefore(path)
	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	w.Seen.add(path)
	note := w.formatted(ctx, path)
	w.recordAfter(path)
	return fantasy.NewTextResponse("edited " + in.Path + note + w.diagnosed(ctx, path)), nil
}

type listInput struct {
	Path string `json:"path,omitempty" description:"Directory to list. Defaults to the workspace root."`
}

func (w *Workspace) listDir(_ context.Context, in listInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	path := w.Root
	if in.Path != "" {
		var err error
		if path, err = w.resolveRead(in.Path); err != nil {
			return fantasy.NewTextErrorResponse(err.Error()), nil
		}
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	var names []string
	for _, e := range entries {
		if alwaysSkip[e.Name()] {
			continue
		}
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return fantasy.NewTextResponse("empty directory"), nil
	}
	return fantasy.NewTextResponse(w.Truncate(strings.Join(names, "\n"))), nil
}
