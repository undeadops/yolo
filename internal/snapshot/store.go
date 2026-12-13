package snapshot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// Store keeps each session's turns on disk under Dir/<session>/<n>/, with a
// head pointer saying how many of them are currently applied.
type Store struct{ Dir string }

type state struct {
	Head  int `json:"head"`  // turns applied (undo moves it down, redo up)
	Count int `json:"count"` // turns stored
}

type manifest struct {
	Shell bool        `json:"shell"`
	Files []manifestF `json:"files"`
}

type manifestF struct {
	Path    string `json:"path"`
	Existed bool   `json:"existed"`
}

// Report says what an undo or redo did.
type Report struct {
	Nothing   bool     // no turn to undo or redo
	Files     []string // files restored (or that would be, on a conflict)
	Conflicts []string // files that changed since; nothing was touched
	Shell     bool     // the turn also ran shell commands, which are not undone
}

func (s *Store) sessionDir(id string) string { return filepath.Join(s.Dir, id) }

func (s *Store) load(id string) state {
	var st state
	if data, err := os.ReadFile(filepath.Join(s.sessionDir(id), "state.json")); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	return st
}

func (s *Store) save(id string, st state) error {
	data, _ := json.Marshal(st)
	return os.WriteFile(filepath.Join(s.sessionDir(id), "state.json"), data, 0o644)
}

func (s *Store) turnDir(id string, n int) string {
	return filepath.Join(s.sessionDir(id), strconv.Itoa(n))
}

// Push stores a turn as the newest one. Turns that had been undone are gone:
// there is nothing left to redo once the work moves on.
func (s *Store) Push(id string, t Turn) error {
	if t.Empty() {
		return nil
	}
	st := s.load(id)
	for n := st.Head + 1; n <= st.Count; n++ {
		_ = os.RemoveAll(s.turnDir(id, n))
	}
	n := st.Head + 1
	dir := s.turnDir(id, n)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	m := manifest{Shell: t.Shell}
	for i, c := range t.Changes {
		m.Files = append(m.Files, manifestF{Path: c.Path, Existed: c.Existed})
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.before", i)), c.Before, 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.after", i)), c.After, 0o644); err != nil {
			return err
		}
	}
	data, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0o644); err != nil {
		return err
	}
	return s.save(id, state{Head: n, Count: n})
}

// Undo reverts the newest applied turn. If any of its files changed since the
// turn wrote them, nothing is touched unless force is set.
func (s *Store) Undo(id string, force bool) (Report, error) {
	st := s.load(id)
	if st.Head == 0 {
		return Report{Nothing: true}, nil
	}
	rep, err := s.apply(id, st.Head, true, force)
	if err != nil || len(rep.Conflicts) > 0 {
		return rep, err
	}
	st.Head--
	return rep, s.save(id, st)
}

// Redo applies the turn that was last undone.
func (s *Store) Redo(id string, force bool) (Report, error) {
	st := s.load(id)
	if st.Head >= st.Count {
		return Report{Nothing: true}, nil
	}
	rep, err := s.apply(id, st.Head+1, false, force)
	if err != nil || len(rep.Conflicts) > 0 {
		return rep, err
	}
	st.Head++
	return rep, s.save(id, st)
}

// apply moves every file of turn n to its before state (undo) or its after
// state (redo), after checking that each is still where the turn left it.
func (s *Store) apply(id string, n int, undo, force bool) (Report, error) {
	dir := s.turnDir(id, n)
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return Report{}, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Report{}, err
	}
	rep := Report{Shell: m.Shell}
	type move struct {
		path   string
		want   []byte
		remove bool
	}
	var moves []move
	for i, f := range m.Files {
		before, _ := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d.before", i)))
		after, _ := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d.after", i)))
		from, to, toExists := after, before, f.Existed
		if !undo {
			from, to, toExists = before, after, true
		}
		fromExists := true // a turn always leaves the file in place
		if !undo {
			fromExists = f.Existed
		}
		cur, rerr := os.ReadFile(f.Path)
		curExists := rerr == nil
		if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return rep, rerr
		}
		if curExists != fromExists || (curExists && !bytes.Equal(cur, from)) {
			rep.Conflicts = append(rep.Conflicts, f.Path)
			if !force {
				continue
			}
		}
		moves = append(moves, move{path: f.Path, want: to, remove: !toExists})
	}
	if len(rep.Conflicts) > 0 && !force {
		return rep, nil
	}
	rep.Conflicts = nil
	for _, mv := range moves {
		if mv.remove {
			if err := os.Remove(mv.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return rep, err
			}
		} else {
			if err := os.MkdirAll(filepath.Dir(mv.path), 0o755); err != nil {
				return rep, err
			}
			if err := os.WriteFile(mv.path, mv.want, 0o644); err != nil {
				return rep, err
			}
		}
		rep.Files = append(rep.Files, mv.path)
	}
	return rep, nil
}
