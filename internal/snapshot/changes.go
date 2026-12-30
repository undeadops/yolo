package snapshot

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Peek returns what has been recorded this turn so far, using each file's
// current contents as its after state, without clearing anything. Files that
// are back to how they began are left out.
func (r *Recorder) Peek() []Change {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Change
	for _, p := range r.order {
		c := *r.files[p]
		c.After, _ = os.ReadFile(p)
		if c.Existed && bytes.Equal(c.Before, c.After) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// Changes returns the net change to each file across the turns currently
// applied: the first before state and the last after state. Undone turns are
// not included.
func (s *Store) Changes(id string) ([]Change, error) {
	st := s.load(id)
	var all [][]Change
	for n := 1; n <= st.Head; n++ {
		turn, err := s.readTurn(id, n)
		if err != nil {
			return nil, err
		}
		all = append(all, turn)
	}
	return Net(all...), nil
}

func (s *Store) readTurn(id string, n int) ([]Change, error) {
	dir := s.turnDir(id, n)
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	out := make([]Change, 0, len(m.Files))
	for i, f := range m.Files {
		before, _ := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d.before", i)))
		after, _ := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d.after", i)))
		out = append(out, Change{Path: f.Path, Existed: f.Existed, Before: before, After: after})
	}
	return out, nil
}

// Net folds changes from successive turns, oldest first, into one change per
// file: where a file first started and where it ended. Files that ended as
// they began are dropped.
func Net(turns ...[]Change) []Change {
	var order []string
	byPath := map[string]*Change{}
	for _, turn := range turns {
		for _, c := range turn {
			if prev, ok := byPath[c.Path]; ok {
				prev.After = c.After
				continue
			}
			c := c
			byPath[c.Path] = &c
			order = append(order, c.Path)
		}
	}
	var out []Change
	for _, p := range order {
		c := byPath[p]
		if c.Existed && bytes.Equal(c.Before, c.After) {
			continue
		}
		out = append(out, *c)
	}
	return out
}
