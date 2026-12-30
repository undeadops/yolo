package engine

import (
	"path/filepath"

	"github.com/undeadops/yolo/internal/snapshot"
)

// snapshots returns the store for undo, or nil when there is no session store.
func (e *Engine) snapshots() *snapshot.Store {
	if e.Store == nil {
		return nil
	}
	return &snapshot.Store{Dir: filepath.Join(e.Store.DataDir(), "undo")}
}

// keepChanges files what the tools changed since the last call under a
// session, so /undo can revert it. Without a session the changes are dropped.
func (e *Engine) keepChanges(sessionID string) {
	turn := e.changes.Drain()
	if sessionID == "" {
		return
	}
	if s := e.snapshots(); s != nil {
		_ = s.Push(sessionID, turn)
	}
}

// Undo reverts the file changes of a session's latest applied turn.
func (e *Engine) Undo(sessionID string, force bool) (snapshot.Report, error) {
	s := e.snapshots()
	if s == nil || sessionID == "" {
		return snapshot.Report{Nothing: true}, nil
	}
	return s.Undo(sessionID, force)
}

// Redo re-applies the turn that Undo last reverted.
func (e *Engine) Redo(sessionID string, force bool) (snapshot.Report, error) {
	s := e.snapshots()
	if s == nil || sessionID == "" {
		return snapshot.Report{Nothing: true}, nil
	}
	return s.Redo(sessionID, force)
}

// SessionChanges is the net change to each file the tools have made in a
// session: the turns still applied, plus the turn in progress.
func (e *Engine) SessionChanges(sessionID string) []snapshot.Change {
	var stored []snapshot.Change
	if s := e.snapshots(); s != nil && sessionID != "" {
		stored, _ = s.Changes(sessionID)
	}
	return snapshot.Net(stored, e.changes.Peek())
}
