// Package mcp connects to MCP servers and exposes their tools to the agent.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"reflect"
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

// Options tune a Manager. The zero value is what the agent uses.
type Options struct {
	// Interactive lets a remote server's OAuth flow open a browser. Only
	// `yolo mcp auth` sets it.
	Interactive bool
	// Logf reports login instructions. Defaults to discarding them.
	Logf func(string, ...any)
	// Source re-reads the configured servers on Reload, so servers added or
	// changed with `yolo mcp add` show up without restarting. Nil means Reload
	// only refreshes the servers it already has.
	Source func() (map[string]config.MCPServer, error)
	// Transport replaces the real transports; tests use it.
	Transport func(name string, srv config.MCPServer) (mcpsdk.Transport, error)
}

type server struct {
	name string
	cfg  config.MCPServer

	state string
	err   error

	session     *mcpsdk.ClientSession
	tools       []*mcpsdk.Tool
	cleanup     func()
	transport   string // "stdio", "http" or "sse"
	info        string // the server's own name and version
	protocol    string
	connectedAt time.Time
}

// Manager owns the connections to every configured server.
type Manager struct {
	opts  Options
	store *AuthStore

	mu      sync.Mutex
	servers map[string]*server
	wg      sync.WaitGroup
	closed  bool
}

// NewManager prepares a manager for the configured servers. Nothing connects
// until Start. store may be nil, which disables saved logins.
func NewManager(servers map[string]config.MCPServer, store *AuthStore, opts Options) *Manager {
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	m := &Manager{opts: opts, store: store, servers: map[string]*server{}}
	for name, cfg := range servers {
		m.servers[name] = newServer(name, cfg)
	}
	return m
}

// sameExceptApproval reports whether two configs differ at most in how tool
// calls are approved, which needs no reconnection.
func sameExceptApproval(a, b config.MCPServer) bool {
	a.Trust, a.Ask, b.Trust, b.Ask = false, nil, false, nil
	return reflect.DeepEqual(a, b)
}

func newServer(name string, cfg config.MCPServer) *server {
	s := &server{name: name, cfg: cfg, state: StateConnecting}
	if !cfg.IsEnabled() {
		s.state = StateDisabled
	}
	return s
}

// Start connects to every enabled server in the background. A server that
// fails or needs a login never holds up the others.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	var pending []*server
	for _, s := range m.servers {
		if s.state == StateConnecting {
			pending = append(pending, s)
		}
	}
	m.mu.Unlock()
	for _, s := range pending {
		m.wg.Add(1)
		go func(s *server) {
			defer m.wg.Done()
			m.connect(ctx, s)
		}(s)
	}
}

// Wait blocks until every connection attempt from Start has finished or ctx ends.
func (m *Manager) Wait(ctx context.Context) {
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// current reports whether s is still the manager's server of that name.
func (m *Manager) current(s *server) bool { return !m.closed && m.servers[s.name] == s }

func (m *Manager) connect(ctx context.Context, s *server) {
	attempts := m.transports(s)
	var session *mcpsdk.ClientSession
	var transportName string
	var cleanupFn func()
	var err error
	for _, a := range attempts {
		var tr mcpsdk.Transport
		var cleanup func()
		if tr, cleanup, err = a.build(); err != nil {
			break
		}
		cctx, cancel := context.WithTimeout(ctx, defaultConnectTimeout)
		client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "yolo", Version: update.Version}, &mcpsdk.ClientOptions{
			ToolListChangedHandler: func(context.Context, *mcpsdk.ToolListChangedRequest) { go m.relist(s) },
		})
		session, err = client.Connect(cctx, tr, nil)
		cancel()
		if err == nil {
			transportName, cleanupFn = a.name, cleanup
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
		lctx, cancel := context.WithTimeout(ctx, defaultConnectTimeout)
		tools, err = listAll(lctx, session)
		cancel()
		if err != nil {
			session.Close()
			if cleanupFn != nil {
				cleanupFn()
			}
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil && !m.current(s) { // removed or replaced while connecting
		session.Close()
		if cleanupFn != nil {
			cleanupFn()
		}
		return
	}
	switch {
	case err == nil:
		s.state, s.err, s.session, s.tools, s.cleanup = StateConnected, nil, session, tools, cleanupFn
		s.transport, s.connectedAt = transportName, time.Now()
		if init := session.InitializeResult(); init != nil {
			s.protocol = init.ProtocolVersion
			if init.ServerInfo != nil {
				s.info = strings.TrimSpace(init.ServerInfo.Name + " " + init.ServerInfo.Version)
			}
		}
		go m.watch(s, session)
	case errors.Is(err, ErrNeedsAuth):
		s.state, s.err = StateNeedsAuth, err
	default:
		s.state, s.err = StateFailed, err
	}
}

// listAll fetches every page of a server's tools.
func listAll(ctx context.Context, session *mcpsdk.ClientSession) ([]*mcpsdk.Tool, error) {
	var tools []*mcpsdk.Tool
	for t, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		tools = append(tools, t)
	}
	return tools, nil
}

// watch notices when a connection drops, such as a server process dying, and
// marks the server failed so its tools stop being offered.
func (m *Manager) watch(s *server, session *mcpsdk.ClientSession) {
	err := session.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.session != session || m.closed {
		return // closed on purpose, or already replaced
	}
	if err == nil {
		err = errors.New("the server closed the connection")
	}
	s.state, s.err = StateFailed, fmt.Errorf("connection lost: %w", err)
	s.session, s.tools = nil, nil
	if s.cleanup != nil {
		s.cleanup()
		s.cleanup = nil
	}
}

// relist re-reads a server's tools after it says they changed.
func (m *Manager) relist(s *server) {
	m.mu.Lock()
	session := s.session
	m.mu.Unlock()
	if session == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), defaultConnectTimeout)
	defer cancel()
	tools, err := listAll(ctx, session)
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.session == session {
		s.tools = tools
	}
}

type transportBuilder struct {
	name  string
	build func() (mcpsdk.Transport, func(), error)
}

// transports lists the ways to reach a server, in the order to try them.
func (m *Manager) transports(s *server) []transportBuilder {
	name, cfg := s.name, s.cfg
	if m.opts.Transport != nil {
		return []transportBuilder{{"test", func() (mcpsdk.Transport, func(), error) {
			tr, err := m.opts.Transport(name, cfg)
			return tr, nil, err
		}}}
	}
	if cfg.Type == config.MCPLocal {
		return []transportBuilder{{"stdio", func() (mcpsdk.Transport, func(), error) {
			cmd := exec.Command(config.ExpandEnv(cfg.Command[0]), expandAll(cfg.Command[1:])...)
			cmd.Env = os.Environ()
			for k, v := range cfg.Environment {
				cmd.Env = append(cmd.Env, k+"="+config.ExpandEnv(v))
			}
			if cfg.CWD != "" {
				cmd.Dir = config.ExpandEnv(cfg.CWD)
			}
			return &mcpsdk.CommandTransport{Command: cmd}, nil, nil
		}}}
	}

	httpClient := &http.Client{Transport: &headerTransport{base: http.DefaultTransport, headers: cfg.Headers}}
	streamable := transportBuilder{"http", func() (mcpsdk.Transport, func(), error) {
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
	}}
	sse := transportBuilder{"sse", func() (mcpsdk.Transport, func(), error) {
		return &mcpsdk.SSEClientTransport{Endpoint: cfg.URL, HTTPClient: httpClient}, nil, nil
	}}
	switch cfg.Transport {
	case "http":
		return []transportBuilder{streamable}
	case "sse":
		return []transportBuilder{sse}
	}
	return []transportBuilder{streamable, sse}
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

// Close ends every session and stops local server processes.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for _, s := range m.servers {
		closeServer(s)
	}
}

// closeServer drops a server's connection. The caller holds the lock.
func closeServer(s *server) {
	if s.session != nil {
		session := s.session
		s.session = nil
		go session.Close() // may wait on the process; never block the lock
	}
	if s.cleanup != nil {
		s.cleanup()
		s.cleanup = nil
	}
	s.tools = nil
}

// Counts reports how many enabled servers are connected out of all enabled
// ones, for the status bar.
func (m *Manager) Counts() (connected, enabled int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.servers {
		if s.state == StateDisabled {
			continue
		}
		enabled++
		if s.state == StateConnected {
			connected++
		}
	}
	return connected, enabled
}

// Change describes what a reload did to one server.
type Change struct {
	Name   string
	Action string // added, removed, changed, retried, refreshed, restarted
	Before int    // tool count before
	After  int
	State  string // state afterwards; empty for a removed server
	Err    string
}

func (c Change) String() string {
	switch {
	case c.Action == "removed":
		return c.Name + ": removed"
	case c.State == StateDisabled && c.Action == "turned off":
		return fmt.Sprintf("%s: turned off, %d tools no longer sent", c.Name, c.Before)
	case c.Action == "unchanged":
		return fmt.Sprintf("%s: already %s", c.Name, map[bool]string{true: "off", false: "on"}[c.State == StateDisabled])
	case c.State == StateConnected && c.Action != "added" && c.Before != c.After:
		return fmt.Sprintf("%s: %s, tools %d → %d", c.Name, c.Action, c.Before, c.After)
	case c.State == StateConnected:
		return fmt.Sprintf("%s: %s, %d tools", c.Name, c.Action, c.After)
	case c.State == StateNeedsAuth:
		return fmt.Sprintf("%s: needs login (run: yolo mcp auth %s)", c.Name, c.Name)
	case c.State == StateFailed:
		return fmt.Sprintf("%s: failed: %s", c.Name, firstLine(c.Err))
	case c.State == "":
		return fmt.Sprintf("%s: %s", c.Name, c.Action)
	}
	return fmt.Sprintf("%s: %s", c.Name, c.State)
}

// Reload brings the manager in line with the configuration: servers that were
// added are connected, removed ones are dropped, changed ones reconnect, ones
// that were failing or waiting for a login are retried, and healthy ones have
// their tool list refreshed.
func (m *Manager) Reload(ctx context.Context) ([]Change, error) {
	desired := map[string]config.MCPServer{}
	if m.opts.Source != nil {
		var err error
		if desired, err = m.opts.Source(); err != nil {
			return nil, err
		}
	} else {
		m.mu.Lock()
		for name, s := range m.servers {
			desired[name] = s.cfg
		}
		m.mu.Unlock()
	}

	var changes []Change
	var reconnect []*server
	var refresh []*server
	before := map[string]int{}

	m.mu.Lock()
	for name, s := range m.servers {
		if _, ok := desired[name]; !ok {
			changes = append(changes, Change{Name: name, Action: "removed", Before: len(s.tools)})
			closeServer(s)
			delete(m.servers, name)
		}
	}
	for name, cfg := range desired {
		old, exists := m.servers[name]
		switch {
		case !exists:
			s := newServer(name, cfg)
			m.servers[name] = s
			changes = append(changes, Change{Name: name, Action: "added"})
			if s.state == StateConnecting {
				reconnect = append(reconnect, s)
			}
		case sameExceptApproval(old.cfg, cfg) && !reflect.DeepEqual(old.cfg, cfg):
			// Only trust or the ask list changed: apply it, keep the connection.
			old.cfg.Trust, old.cfg.Ask = cfg.Trust, cfg.Ask
			if old.state == StateConnected {
				before[name] = len(old.tools)
				refresh = append(refresh, old)
				changes = append(changes, Change{Name: name, Action: "refreshed", Before: before[name]})
			}
		case !reflect.DeepEqual(old.cfg, cfg):
			before[name] = len(old.tools)
			closeServer(old)
			s := newServer(name, cfg)
			m.servers[name] = s
			changes = append(changes, Change{Name: name, Action: "changed", Before: before[name]})
			if s.state == StateConnecting {
				reconnect = append(reconnect, s)
			}
		case old.state == StateConnected:
			before[name] = len(old.tools)
			refresh = append(refresh, old)
			changes = append(changes, Change{Name: name, Action: "refreshed", Before: before[name]})
		case old.state == StateFailed || old.state == StateNeedsAuth:
			closeServer(old)
			s := newServer(name, cfg)
			m.servers[name] = s
			changes = append(changes, Change{Name: name, Action: "retried"})
			reconnect = append(reconnect, s)
		}
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, s := range reconnect {
		wg.Add(1)
		go func(s *server) { defer wg.Done(); m.connect(ctx, s) }(s)
	}
	for _, s := range refresh {
		wg.Add(1)
		go func(s *server) { defer wg.Done(); m.relist(s) }(s)
	}
	waited := make(chan struct{})
	go func() { wg.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-ctx.Done():
	}

	m.fillChanges(changes)
	sort.Slice(changes, func(i, j int) bool { return changes[i].Name < changes[j].Name })
	return changes, nil
}

// Restart drops one server's connection and connects again from its config.
func (m *Manager) Restart(ctx context.Context, name string) (Change, error) {
	m.mu.Lock()
	old, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return Change{}, fmt.Errorf("no MCP server named %q", name)
	}
	before := len(old.tools)
	closeServer(old)
	s := newServer(name, old.cfg)
	m.servers[name] = s
	m.mu.Unlock()

	if s.state == StateConnecting {
		m.connect(ctx, s)
	}
	changes := []Change{{Name: name, Action: "restarted", Before: before}}
	m.fillChanges(changes)
	return changes[0], nil
}

// SetEnabled turns one server on or off for this session. Off closes its
// connection, so its tools leave the next request and stop costing context;
// on connects it again. Nothing is written to the config, and /mcp reload
// brings the servers back in line with it.
func (m *Manager) SetEnabled(ctx context.Context, name string, on bool) (Change, error) {
	m.mu.Lock()
	old, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return Change{}, fmt.Errorf("no MCP server named %q", name)
	}
	if old.cfg.IsEnabled() == on {
		change := Change{Name: name, Action: "unchanged", Before: len(old.tools), After: len(old.tools), State: old.state}
		m.mu.Unlock()
		return change, nil
	}
	before := len(old.tools)
	closeServer(old)
	cfg := old.cfg
	cfg.Enabled = &on
	s := newServer(name, cfg)
	m.servers[name] = s
	m.mu.Unlock()

	if s.state == StateConnecting {
		m.connect(ctx, s)
	}
	action := "turned off"
	if on {
		action = "turned on"
	}
	changes := []Change{{Name: name, Action: action, Before: before}}
	m.fillChanges(changes)
	return changes[0], nil
}

// fillChanges records each surviving server's state and tool count.
func (m *Manager) fillChanges(changes []Change) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range changes {
		s, ok := m.servers[changes[i].Name]
		if !ok {
			continue
		}
		changes[i].After, changes[i].State = len(s.tools), s.state
		if s.err != nil {
			changes[i].Err = s.err.Error()
		}
	}
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
