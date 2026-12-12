// Package instructions finds the AGENTS.md and CLAUDE.md files that give the
// model standing instructions, the way Claude Code and opencode do.
package instructions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxFileBytes  = 32 * 1024
	maxTotalBytes = 96 * 1024
)

// File is one instruction file that was found.
type File struct {
	Path      string
	Content   string
	Truncated bool
}

// globalFiles are the per-user defaults, relative to the home directory, in
// the order they are shown to the model.
var globalFiles = []string{
	".config/yolo/AGENTS.md",
	".claude/CLAUDE.md",
	".config/opencode/AGENTS.md",
}

// projectNames are checked in each directory; the first one found wins, so a
// repo that symlinks one to the other is not loaded twice.
var projectNames = []string{"AGENTS.md", "CLAUDE.md"}

// Load returns the user's global files, then each directory from the outermost
// parent below home down to cwd, so more specific instructions come last. When
// cwd is not under home, only cwd is searched.
func Load(cwd, home string) []File {
	var paths []string
	if home != "" {
		for _, rel := range globalFiles {
			paths = append(paths, filepath.Join(home, rel))
		}
	}
	for _, dir := range searchDirs(cwd, home) {
		for _, name := range projectNames {
			path := filepath.Join(dir, name)
			if isFile(path) {
				paths = append(paths, path)
				break
			}
		}
	}
	return read(paths)
}

// searchDirs lists cwd and its parents up to, not including, home, outermost first.
func searchDirs(cwd, home string) []string {
	cwd = filepath.Clean(cwd)
	dirs := []string{cwd}
	if home == "" || !within(home, cwd) || cwd == filepath.Clean(home) {
		return dirs
	}
	for dir := filepath.Dir(cwd); dir != filepath.Clean(home) && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		dirs = append([]string{dir}, dirs...)
	}
	return dirs
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func read(paths []string) []File {
	var files []File
	seenPath := map[string]bool{}
	seenContent := map[string]bool{}
	total := 0
	for _, path := range paths {
		if !isFile(path) {
			continue
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil || seenPath[real] {
			continue
		}
		seenPath[real] = true
		data, err := os.ReadFile(path)
		if err != nil || strings.TrimSpace(string(data)) == "" || seenContent[string(data)] {
			continue
		}
		seenContent[string(data)] = true

		f := File{Path: path, Content: strings.TrimSpace(string(data))}
		if len(f.Content) > maxFileBytes {
			f.Content, f.Truncated = f.Content[:maxFileBytes], true
		}
		if total+len(f.Content) > maxTotalBytes {
			break
		}
		total += len(f.Content)
		files = append(files, f)
	}
	return files
}

// Format renders the files as a system prompt section, or "" when there are none.
func Format(files []File) string {
	if len(files) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Standing instructions\n")
	b.WriteString("These come from the user's AGENTS.md and CLAUDE.md files. Follow them. Later files are more specific and win when they conflict.\n")
	for _, f := range files {
		fmt.Fprintf(&b, "\n## %s\n%s\n", f.Path, f.Content)
		if f.Truncated {
			b.WriteString("[file truncated]\n")
		}
	}
	return b.String()
}

// Paths lists the files for display.
func Paths(files []File) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}
