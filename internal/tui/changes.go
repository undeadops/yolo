package tui

import (
	"fmt"
	"image/color"
	"path/filepath"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/aymanbagabas/go-udiff"

	"github.com/undeadops/yolo/internal/snapshot"
)

// maxDiffLines caps how much of a diff goes into the transcript at once. The
// files themselves are untouched; this only keeps one /diff from burying the
// conversation.
const maxDiffLines = 400

type fileDiff struct {
	path    string // as shown: relative to the workspace when inside it
	added   bool   // the file did not exist before
	unified string
	plus    int
	minus   int
}

type changesKey struct {
	session string
	blocks  int
}

// changedFiles lists the files the tools changed this session with their
// diffs. It reads files and diffs them, so the result is kept until the
// session or the transcript changes.
func (m *Model) changedFiles() []fileDiff {
	key := changesKey{m.sessionID, len(m.blocks)}
	if m.changesCached == key && m.changesKnown {
		return m.changes
	}
	var out []fileDiff
	for _, c := range m.eng.SessionChanges(m.sessionID) {
		out = append(out, m.newFileDiff(c))
	}
	m.changes, m.changesCached, m.changesKnown = out, key, true
	return out
}

func (m *Model) newFileDiff(c snapshot.Change) fileDiff {
	name := c.Path
	if m.eng.Workspace != nil {
		if rel, err := filepath.Rel(m.eng.Workspace.Root, c.Path); err == nil && !strings.HasPrefix(rel, "..") {
			name = filepath.ToSlash(rel)
		}
	}
	d := fileDiff{path: name, added: !c.Existed}
	d.unified = udiff.Unified("a/"+name, "b/"+name, string(c.Before), string(c.After))
	for _, line := range strings.Split(d.unified, "\n") {
		switch {
		case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
		case strings.HasPrefix(line, "+"):
			d.plus++
		case strings.HasPrefix(line, "-"):
			d.minus++
		}
	}
	return d
}

// diffCommand puts diffs into the transcript: all changed files, or the one
// named by its number in the pane or by a part of its path.
func (m *Model) diffCommand(arg string) {
	files := m.changedFiles()
	if len(files) == 0 {
		m.notice("no files changed yet this session")
		return
	}
	pick := files
	if arg = strings.TrimSpace(arg); arg != "" {
		pick = pick[:0:0]
		if n, err := strconv.Atoi(arg); err == nil && n >= 1 && n <= len(files) {
			pick = files[n-1 : n]
		} else {
			for _, f := range files {
				if strings.Contains(f.path, arg) {
					pick = append(pick, f)
				}
			}
		}
		if len(pick) == 0 {
			m.notice(fmt.Sprintf("no changed file matches %q (use a number from the pane, or part of a path)", arg))
			return
		}
	}
	m.showDiffs(pick)
}

func (m *Model) showDiffs(files []fileDiff) {
	var lines []string
	for _, f := range files {
		lines = append(lines, strings.Split(strings.TrimRight(f.unified, "\n"), "\n")...)
	}
	if extra := len(lines) - maxDiffLines; extra > 0 {
		lines = append(lines[:maxDiffLines], fmt.Sprintf("… %d more lines", extra))
	}
	m.blocks = append(m.blocks, block{kind: blockDiff, text: strings.Join(lines, "\n")})
	m.refresh()
}

// diffView colours a unified diff.
func diffView(text string, width int) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
			lines[i] = boldStyle.Render(line)
		case strings.HasPrefix(line, "+"):
			lines[i] = fg(colGood).Render(line)
		case strings.HasPrefix(line, "-"):
			lines[i] = fg(colError).Render(line)
		case strings.HasPrefix(line, "@@"):
			lines[i] = fg(colAccent).Render(line)
		default:
			lines[i] = dimStyle.Render(line)
		}
	}
	return strings.Join(lines, "\n")
}

func fg(c color.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }
