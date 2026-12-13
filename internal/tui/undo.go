package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/undeadops/yolo/internal/snapshot"
)

// undoNotePrefix starts the line that tells the model the user changed its files.
const undoNotePrefix = "[yolo: "

// undoCommand reverts (or re-applies) the file changes of the latest turn.
// "force" goes ahead even where a file changed since.
func (m *Model) undoCommand(redo bool, arg string) {
	verb := "undo"
	if redo {
		verb = "redo"
	}
	if arg != "" && arg != "force" {
		m.notice("usage: /" + verb + " [force]. force goes ahead even for files changed since.")
		return
	}
	force := arg == "force"
	var (
		rep snapshot.Report
		err error
	)
	if redo {
		rep, err = m.eng.Redo(m.sessionID, force)
	} else {
		rep, err = m.eng.Undo(m.sessionID, force)
	}
	switch {
	case err != nil:
		m.notice(verb + " failed: " + err.Error())
	case rep.Nothing:
		m.notice("nothing to " + verb)
	case len(rep.Conflicts) > 0:
		m.notice(fmt.Sprintf("these files changed since the turn wrote them, so nothing was touched: %s\n/%s force goes ahead anyway.",
			m.names(rep.Conflicts), verb))
	default:
		past := "reverted"
		if redo {
			past = "re-applied"
		}
		text := fmt.Sprintf("%s %d file(s): %s", past, len(rep.Files), m.names(rep.Files))
		if rep.Shell {
			text += "\nthat turn also ran shell commands, and their effects are not undone"
		}
		m.notice(text)
		m.undoNote = fmt.Sprintf("%sthe user %s your file changes from an earlier turn (%s). Read those files again before editing them.]",
			undoNotePrefix, past, m.names(rep.Files))
	}
}

// names lists paths relative to the workspace where they sit inside it.
func (m *Model) names(paths []string) string {
	out := make([]string, len(paths))
	for i, p := range paths {
		if rel, err := filepath.Rel(m.eng.Workspace.Root, p); err == nil && !strings.HasPrefix(rel, "..") {
			p = rel
		}
		out[i] = p
	}
	return strings.Join(out, ", ")
}

// withUndoNote puts the pending undo note before the next prompt, once.
func (m *Model) withUndoNote(prompt string) string {
	if m.undoNote == "" {
		return prompt
	}
	note := m.undoNote
	m.undoNote = ""
	return note + "\n\n" + prompt
}

// stripUndoNote removes a leading undo note from a stored prompt, so input
// history shows what the user typed.
func stripUndoNote(text string) string {
	if !strings.HasPrefix(text, undoNotePrefix) {
		return text
	}
	if _, rest, ok := strings.Cut(text, "\n\n"); ok {
		return rest
	}
	return text
}
