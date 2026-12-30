package lsp

import (
	"sort"
)

// Status describes one language server for the UI.
type Status struct {
	Name     string
	Root     string
	State    string // "starting", "ready", "failed", or "idle" (installed, not started yet)
	Errors   int
	Warnings int
	Files    []FileProblems // files with errors, most errors first
}

// FileProblems counts what a server last reported for one file.
type FileProblems struct {
	Path   string // relative to the workspace when it is inside it
	Errors int
}

type counts struct{ errors, warnings int }

// record remembers how many problems the server found in path on its latest
// check, so the UI can show them without asking again.
func (m *Manager) record(inst *instance, path string, diags []diagnostic) {
	var c counts
	for _, d := range diags {
		switch d.Severity {
		case 1:
			c.errors++
		case 2:
			c.warnings++
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if inst.files == nil {
		inst.files = map[string]counts{}
	}
	if c == (counts{}) {
		delete(inst.files, path)
		return
	}
	inst.files[path] = c
}

// Status lists the servers that have been started, with their problem counts,
// followed by installed servers that have not been needed yet. A nil Manager
// has none.
func (m *Manager) Status() []Status {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Status
	started := map[string]bool{}
	for _, inst := range m.running {
		started[inst.name] = true
		st := Status{Name: inst.name, Root: m.display(inst.root), State: inst.state()}
		for path, c := range inst.files {
			st.Errors += c.errors
			st.Warnings += c.warnings
			if c.errors > 0 {
				st.Files = append(st.Files, FileProblems{m.display(path), c.errors})
			}
		}
		sort.Slice(st.Files, func(i, j int) bool {
			if st.Files[i].Errors != st.Files[j].Errors {
				return st.Files[i].Errors > st.Files[j].Errors
			}
			return st.Files[i].Path < st.Files[j].Path
		})
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Root < out[j].Root
	})
	for _, s := range m.servers {
		if started[s.name] || len(s.command) == 0 {
			continue
		}
		if _, err := m.lookup(s.command[0]); err == nil {
			out = append(out, Status{Name: s.name, State: "idle"})
		}
	}
	return out
}

func (i *instance) state() string {
	select {
	case <-i.ready:
		if i.err != nil {
			return "failed"
		}
		return "ready"
	default:
		return "starting"
	}
}
