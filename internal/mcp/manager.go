// Package mcp connects to MCP servers and exposes their tools to the agent.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/update"
)

// Connection states reported by Status.
const (
	StateConnecting = "connecting"
	StateConnected  = "connected"
	StateFailed     = "failed"
	StateNeedsAuth  = "needs login"
	StateDisabled   = "disabled"
)

const (
	defaultConnectTimeout = 30 * time.Second
	defaultCallTimeout    = 2 * time.Minute
)

// Status describes one server for display.
type Status struct {
	Name  string
	Type  string
	State string
	Err   string
	Tools int
}

// Options tune a Manager. The zero value is what the agent uses.
type Options struct {
	// Interactive lets a remote server's OAuth flow open a browser. Only
	// `yolo mcp auth` sets it.
	Interactive bool
	// Logf reports login instructions. Defaults to discarding them.
	Logf func(string, ...any)
	// Transport replaces the real transports; tests use it.
	Transport func(name string, srv config.MCPServer) (mcpsdk.Transport, error)
}

type server struct {
	cfg     config.MCPServer
	state   string
	err     error
	session *mcpsdk.ClientSession
	tools   []*mcpsdk.Tool
	cleanup func()
}

// Manager owns the connections to every configured server.
type Manager struct {
	opts  Options
	store *AuthStore

	mu      sync.Mutex
	servers map[string]*server
	wg      sync.WaitGroup
}

// NewManager prepares a manager for the configured servers. Nothing connects
// until Start. store may be nil, which disables saved logins.
func NewManager(servers map[string]config.MCPServer, store *AuthStore, opts Options) *Manager {
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	m := &Manager{opts: opts, store: store, servers: map[string]*server{}}
	for name, cfg := range servers {
		s := &server{cfg: cfg, state: StateConnecting}
		if !cfg.IsEnabled() {
			s.state = StateDisabled
		}
		m.servers[name] = s
	}
	return m
}

// Start connects to every enabled server in the background. A server that
// fails or needs a login never holds up the others.
func (m *Manager) Start(ctx context.Context) {
	for name, s := range m.servers {
		if s.state != StateConnecting {
			continue
		}
		m.wg.Add(1)
		go func(name string, s *server) {
			defer m.wg.Done()
			m.connect(ctx, name, s)
		}(name, s)
	}
}

// Wait blocks until every connection attempt has finished or ctx ends.
func (m *Manager) Wait(ctx context.Context) {
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (m *Manager) connect(ctx context.Context, name string, s *server) {
	timeout := defaultConnectTimeout
	attempts, err := m.transports(name, s)
	var session *mcpsdk.ClientSession
	for _, build := range attempts {
		var tr mcpsdk.Transport
		var cleanup func()
		if tr, cleanup, err = build(); err != nil {
			break
		}
		cctx, cancel := context.WithTimeout(ctx, timeout)
		client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "yolo", Version: update.Version}, nil)
		session, err = client.Connect(cctx, tr, nil)
		cancel()
		if err == nil {
			s.cleanup = cleanup
			break
		}
		if cleanup != nil {
			cleanup()
		}
		if errors.Is(err, ErrNeedsAuth) {
			break
		}
	}

	var tools []*mcpsdk.Tool
	if err == nil {
		lctx, cancel := context.WithTimeout(ctx, timeout)
		var res *mcpsdk.ListToolsResult
		if res, err = session.ListTools(lctx, nil); err == nil {
			tools = res.Tools
		}
		cancel()
		if err != nil {
			session.Close()
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case err == nil:
		s.state, s.session, s.tools = StateConnected, session, tools
	case errors.Is(err, ErrNeedsAuth):
		s.state, s.err = StateNeedsAuth, err
	default:
		s.state, s.err = StateFailed, err
	}
}

type transportBuilder func() (mcpsdk.Transport, func(), error)

// transports lists the ways to reach a server, in the order to try them.
func (m *Manager) transports(name string, s *server) ([]transportBuilder, error) {
	if m.opts.Transport != nil {
		return []transportBuilder{func() (mcpsdk.Transport, func(), error) {
			tr, err := m.opts.Transport(name, s.cfg)
			return tr, nil, err
		}}, nil
	}
	cfg := s.cfg
	if cfg.Type == config.MCPLocal {
		return []transportBuilder{func() (mcpsdk.Transport, func(), error) {
			cmd := exec.Command(config.ExpandEnv(cfg.Command[0]), expandAll(cfg.Command[1:])...)
			cmd.Env = os.Environ()
			for k, v := range cfg.Environment {
				cmd.Env = append(cmd.Env, k+"="+config.ExpandEnv(v))
			}
			if cfg.CWD != "" {
				cmd.Dir = config.ExpandEnv(cfg.CWD)
			}
			return &mcpsdk.CommandTransport{Command: cmd}, nil, nil
		}}, nil
	}

	httpClient := &http.Client{Transport: &headerTransport{base: http.DefaultTransport, headers: cfg.Headers}}
	streamable := func() (mcpsdk.Transport, func(), error) {
		tr := &mcpsdk.StreamableClientTransport{Endpoint: cfg.URL, HTTPClient: httpClient}
		if cfg.OAuth == nil || !cfg.OAuth.Disabled {
			h, cleanup, err := oauthHandler(name, cfg, m.store, m.opts.Interactive, m.opts.Logf)
			if err != nil {
				return nil, nil, err
			}
			tr.OAuthHandler = h
			return tr, cleanup, nil
		}
		return tr, nil, nil
	}
	sse := func() (mcpsdk.Transport, func(), error) {
		return &mcpsdk.SSEClientTransport{Endpoint: cfg.URL, HTTPClient: httpClient}, nil, nil
	}
	switch cfg.Transport {
	case "http":
		return []transportBuilder{streamable}, nil
	case "sse":
		return []transportBuilder{sse}, nil
	}
	return []transportBuilder{streamable, sse}, nil
}

func expandAll(values []string) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = config.ExpandEnv(v)
	}
	return out
}

// headerTransport adds the configured headers to every request without
// overriding one a layer above already set (such as an OAuth token).
type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
}

func (h *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for k, v := range h.headers {
		if req.Header.Get(k) == "" {
			req.Header.Set(k, config.ExpandEnv(v))
		}
	}
	return h.base.RoundTrip(req)
}

// Status lists every configured server, sorted by name.
func (m *Manager) Status() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Status, 0, len(m.servers))
	for name, s := range m.servers {
		st := Status{Name: name, Type: s.cfg.Type, State: s.state, Tools: len(s.tools)}
		if s.err != nil {
			st.Err = s.err.Error()
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Close ends every session and stops local server processes.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.servers {
		if s.session != nil {
			s.session.Close()
			s.session = nil
		}
		if s.cleanup != nil {
			s.cleanup()
			s.cleanup = nil
		}
	}
}

// Summary is a one-line description of a server's state for notices.
func (s Status) Summary() string {
	switch s.State {
	case StateConnected:
		return fmt.Sprintf("%s: connected, %d tools", s.Name, s.Tools)
	case StateNeedsAuth:
		return fmt.Sprintf("%s: needs login (run: yolo mcp auth %s)", s.Name, s.Name)
	case StateFailed:
		return fmt.Sprintf("%s: failed: %s", s.Name, firstLine(s.Err))
	}
	return fmt.Sprintf("%s: %s", s.Name, s.State)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
