// Package snapshot remembers what the file tools changed in each turn, so the
// user can undo and redo a turn's edits. It copies bytes itself and does not
// use git, so it works anywhere and never touches the user's index.
package snapshot

import (
	"bytes"
	"os"
	"sync"
)

// Change is one file's state before and after a turn.
type Change struct {
	Path    string
	Existed bool // the file existed before the turn
	Before  []byte
	After   []byte
}

// Turn is everything one turn changed through the file tools.
type Turn struct {
	Changes []Change
	// Shell is true when the turn also ran bash, whose effects are not tracked.
	Shell bool
}

// Empty reports whether there is nothing to undo or note.
func (t Turn) Empty() bool { return len(t.Changes) == 0 && !t.Shell }

// Recorder collects changes while tools run. It is safe for concurrent use:
// sub-agents write through the same recorder as the main turn.
type Recorder struct {
	mu    sync.Mutex
	files map[string]*Change
	order []string
	shell bool
}

// Before records a file's current contents the first time it is about to
// change in this turn. Later calls for the same path do nothing.
func (r *Recorder) Before(path string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.files == nil {
		r.files = map[string]*Change{}
	}
	if _, ok := r.files[path]; ok {
		return
	}
	c := &Change{Path: path}
	if data, err := os.ReadFile(path); err == nil {
		c.Existed, c.Before = true, data
	}
	r.files[path] = c
	r.order = append(r.order, path)
}

// After records the file's contents once the tool (and formatter) is done.
func (r *Recorder) After(path string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.files[path]; ok {
		c.After, _ = os.ReadFile(path)
	}
}

// Shell notes that a shell command ran.
func (r *Recorder) Shell() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.shell = true
	r.mu.Unlock()
}

// Drain returns what was recorded and starts over. Files that ended up as they
// began are left out.
func (r *Recorder) Drain() Turn {
	if r == nil {
		return Turn{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t := Turn{Shell: r.shell}
	for _, p := range r.order {
		c := r.files[p]
		if c.Existed && bytes.Equal(c.Before, c.After) {
			continue
		}
		t.Changes = append(t.Changes, *c)
	}
	r.files, r.order, r.shell = nil, nil, false
	return t
}
