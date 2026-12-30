package mcp

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolBrief names one tool as the model sees it, with a short description.
type ToolBrief struct {
	Name        string
	Description string
}

// Status describes one server for display.
type Status struct {
	Name        string
	Type        string // local or remote
	Target      string // the command or URL, without headers or environment
	State       string
	Err         string
	Tools       int
	ToolTokens  int // rough size of the tool definitions sent every turn
	ToolList    []ToolBrief
	Transport   string // stdio, http or sse
	Server      string // the server's own name and version
	Protocol    string
	Auth        string
	Trust       bool
	ConnectedAt time.Time
}

// Status lists every configured server, sorted by name.
func (m *Manager) Status() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Status, 0, len(m.servers))
	for _, s := range m.servers {
		st := Status{
			Name: s.name, Type: s.cfg.Type, State: s.state, Tools: len(s.tools), ToolTokens: toolTokens(s.tools),
			Transport: s.transport, Server: s.info, Protocol: s.protocol,
			Trust: s.cfg.Trust, ConnectedAt: s.connectedAt,
		}
		if s.cfg.Type == "local" {
			st.Target = strings.Join(s.cfg.Command, " ")
		} else {
			st.Target = s.cfg.URL
			st.Auth = m.authDescription(s)
		}
		if s.err != nil {
			st.Err = s.err.Error()
		}
		for _, t := range s.tools {
			st.ToolList = append(st.ToolList, ToolBrief{Name: ToolName(s.name, t.Name), Description: briefly(t.Description)})
		}
		sort.Slice(st.ToolList, func(i, j int) bool { return st.ToolList[i].Name < st.ToolList[j].Name })
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// authDescription says how a remote server is authenticated, never showing a
// secret. The caller holds the lock.
func (m *Manager) authDescription(s *server) string {
	cfg := s.cfg
	switch {
	case len(cfg.Headers) > 0 && cfg.OAuth != nil && cfg.OAuth.Disabled:
		return "static headers"
	case cfg.OAuth != nil && cfg.OAuth.Disabled:
		return "none"
	}
	login := "not logged in"
	if m.store != nil {
		if _, tok, ok := m.store.Load(s.name, cfg.URL); ok {
			switch {
			case tok.Valid():
				login = "logged in, token valid until " + tok.Expiry.Local().Format("2006-01-02 15:04")
			case tok.RefreshToken != "":
				login = "logged in, refreshes automatically"
			default:
				login = "login expired"
			}
		}
	}
	if len(cfg.Headers) > 0 {
		return "static headers; oauth: " + login
	}
	return "oauth: " + login
}

// briefly keeps the first line of a description, shortened.
func briefly(s string) string {
	line := strings.TrimSpace(firstLine(strings.TrimSpace(s)))
	if r := []rune(line); len(r) > 90 {
		return string(r[:90]) + "…"
	}
	return line
}

// Summary is a one-line description of a server's state.
func (s Status) Summary() string {
	switch s.State {
	case StateConnected:
		extra := s.Transport
		if s.Server != "" {
			extra += ", " + s.Server
		}
		return fmt.Sprintf("%s: connected, %d tools (%s)", s.Name, s.Tools, extra)
	case StateNeedsAuth:
		return fmt.Sprintf("%s: needs login (run: yolo mcp auth %s)", s.Name, s.Name)
	case StateFailed:
		return fmt.Sprintf("%s: failed: %s", s.Name, firstLine(s.Err))
	}
	return fmt.Sprintf("%s: %s", s.Name, s.State)
}

// Detail is a multi-line description for `yolo mcp get` and `/mcp NAME`.
func (s Status) Detail() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", s.Name)
	fmt.Fprintf(&b, "  state:     %s\n", s.State)
	fmt.Fprintf(&b, "  type:      %s\n", s.Type)
	fmt.Fprintf(&b, "  target:    %s\n", s.Target)
	if s.Transport != "" {
		fmt.Fprintf(&b, "  transport: %s\n", s.Transport)
	}
	if s.Server != "" {
		fmt.Fprintf(&b, "  server:    %s (protocol %s)\n", s.Server, s.Protocol)
	}
	if s.Auth != "" {
		fmt.Fprintf(&b, "  auth:      %s\n", s.Auth)
	}
	approval := "asks before each call"
	if s.Trust {
		approval = "trusted, no prompts"
	}
	fmt.Fprintf(&b, "  approval:  %s\n", approval)
	if !s.ConnectedAt.IsZero() {
		fmt.Fprintf(&b, "  connected: %s\n", s.ConnectedAt.Format("15:04:05"))
	}
	if s.Err != "" {
		fmt.Fprintf(&b, "  error:     %s\n", strings.ReplaceAll(strings.TrimSpace(s.Err), "\n", "\n             "))
	}
	if s.State == StateNeedsAuth {
		fmt.Fprintf(&b, "  next:      yolo mcp auth %s\n", s.Name)
	}
	if len(s.ToolList) > 0 {
		fmt.Fprintf(&b, "  tools (%d):\n", len(s.ToolList))
		for _, t := range s.ToolList {
			if t.Description != "" {
				fmt.Fprintf(&b, "    %s: %s\n", t.Name, t.Description)
			} else {
				fmt.Fprintf(&b, "    %s\n", t.Name)
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// toolTokens roughly sizes a server's tool definitions the way the rest of
// yolo sizes text: JSON bytes divided by four.
func toolTokens(tools []*mcpsdk.Tool) int {
	total := 0
	for _, t := range tools {
		if b, err := json.Marshal(t); err == nil {
			total += len(b) / 4
		}
	}
	return total
}
