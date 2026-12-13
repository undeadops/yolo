package mcp

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/tools"
)

// fleet hands out in-process servers and lets a test break or change them.
type fleet struct {
	mu       sync.Mutex
	servers  map[string]*mcpsdk.Server
	connects map[string]int
	failing  map[string]bool
}

func newFleet() *fleet {
	return &fleet{servers: map[string]*mcpsdk.Server{}, connects: map[string]int{}, failing: map[string]bool{}}
}

func (f *fleet) transport(name string, _ config.MCPServer) (mcpsdk.Transport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connects[name]++
	if f.failing[name] {
		return nil, errors.New(name + " is down")
	}
	client, server := mcpsdk.NewInMemoryTransports()
	srv := newFakeServer(name + ": ")
	if _, err := srv.Connect(context.Background(), server, nil); err != nil {
		return nil, err
	}
	f.servers[name] = srv
	return client, nil
}

func (f *fleet) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connects[name]
}

func (f *fleet) server(name string) *mcpsdk.Server {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.servers[name]
}

// dropConnection simulates a lost connection by closing the client end, which
// is what a dying transport looks like to the manager. It must not close the
// server end instead: ServerSession.Close can deadlock inside the SDK's
// in-memory transport when the process has a single CPU, which is what made
// this test hang on small CI machines.
func dropConnection(m *Manager, name string) {
	m.mu.Lock()
	session := m.servers[name].session
	m.mu.Unlock()
	go session.Close()
}

func (f *fleet) setFailing(name string, v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failing[name] = v
}

func servers(names ...string) map[string]config.MCPServer {
	out := map[string]config.MCPServer{}
	for _, n := range names {
		out[n] = config.MCPServer{Type: config.MCPRemote, URL: "http://" + n + ".example/mcp"}
	}
	return out
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func statusOf(m *Manager, name string) Status {
	for _, st := range m.Status() {
		if st.Name == name {
			return st
		}
	}
	return Status{}
}

func findChange(changes []Change, name string) Change {
	for _, c := range changes {
		if c.Name == name {
			return c
		}
	}
	return Change{}
}

func TestStatusCarriesDetails(t *testing.T) {
	f := newFleet()
	m := start(t, servers("alpha"), Options{Transport: f.transport})
	st := statusOf(m, "alpha")
	if st.State != StateConnected || st.Server != "fake 0" || st.Protocol == "" || st.Transport != "test" || st.ConnectedAt.IsZero() {
		t.Fatalf("status = %+v", st)
	}
	if len(st.ToolList) != 3 || st.ToolList[0].Name != "alpha_big" || st.ToolList[2].Description != "echo text back" {
		t.Fatalf("tool list = %+v", st.ToolList)
	}
	detail := st.Detail()
	for _, want := range []string{"alpha\n", "state:     connected", "http://alpha.example/mcp", "fake 0", "tools (3):", "alpha_echo: echo text back", "asks before each call"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail missing %q:\n%s", want, detail)
		}
	}
	if !strings.Contains(st.Summary(), "connected, 3 tools (test, fake 0)") {
		t.Fatalf("summary = %q", st.Summary())
	}
}

func TestToolListChangeIsPickedUp(t *testing.T) {
	f := newFleet()
	m := start(t, servers("a"), Options{Transport: f.transport})
	if statusOf(m, "a").Tools != 3 {
		t.Fatal("setup")
	}
	mcpsdk.AddTool(f.server("a"), &mcpsdk.Tool{Name: "late", Description: "added later"},
		func(context.Context, *mcpsdk.CallToolRequest, struct{}) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "late!"}}}, nil, nil
		})
	eventually(t, "the new tool to appear", func() bool { return statusOf(m, "a").Tools == 4 })
	names := byName(m.Tools(nil, &tools.Workspace{Root: t.TempDir()}))
	if names["a_late"] == nil {
		t.Fatalf("new tool should be offered, have %v", names)
	}
}

func TestDroppedConnectionIsReportedAndRestartRecovers(t *testing.T) {
	f := newFleet()
	m := start(t, servers("a", "b"), Options{Transport: f.transport})
	if up, total := m.Counts(); up != 2 || total != 2 {
		t.Fatalf("counts = %d/%d", up, total)
	}
	dropConnection(m, "a")
	eventually(t, "the drop to be noticed", func() bool { return statusOf(m, "a").State == StateFailed })
	if st := statusOf(m, "a"); !strings.Contains(st.Err, "connection lost") || st.Tools != 0 {
		t.Fatalf("status = %+v", st)
	}
	if up, total := m.Counts(); up != 1 || total != 2 {
		t.Fatalf("counts after drop = %d/%d", up, total)
	}
	for name := range byName(m.Tools(nil, &tools.Workspace{Root: t.TempDir()})) {
		if strings.HasPrefix(name, "a_") {
			t.Fatalf("a dead server must not offer tools: %s", name)
		}
	}

	change, err := m.Restart(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	if change.State != StateConnected || change.After != 3 || f.count("a") != 2 {
		t.Fatalf("change = %+v connects=%d", change, f.count("a"))
	}
	if _, err := m.Restart(context.Background(), "nope"); err == nil {
		t.Fatal("unknown server must be an error")
	}
}

func TestReloadReconcilesConfig(t *testing.T) {
	f := newFleet()
	var mu sync.Mutex
	desired := servers("a", "b")
	m := start(t, desired, Options{
		Transport: f.transport,
		Source: func() (map[string]config.MCPServer, error) {
			mu.Lock()
			defer mu.Unlock()
			out := map[string]config.MCPServer{}
			for k, v := range desired {
				out[k] = v
			}
			return out, nil
		},
	})

	mu.Lock()
	desired = servers("b", "c") // a removed, c added, b untouched
	mu.Unlock()
	changes, err := m.Reload(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c := findChange(changes, "a"); c.Action != "removed" || c.Before != 3 {
		t.Fatalf("a: %+v", c)
	}
	if c := findChange(changes, "c"); c.Action != "added" || c.State != StateConnected || c.After != 3 {
		t.Fatalf("c: %+v", c)
	}
	if c := findChange(changes, "b"); c.Action != "refreshed" || c.State != StateConnected {
		t.Fatalf("b: %+v", c)
	}
	if f.count("b") != 1 {
		t.Fatalf("an unchanged, healthy server must not reconnect (connects=%d)", f.count("b"))
	}
	var names []string
	for _, st := range m.Status() {
		names = append(names, st.Name)
	}
	if strings.Join(names, ",") != "b,c" {
		t.Fatalf("servers = %v", names)
	}
	for _, c := range changes {
		if c.String() == "" {
			t.Fatal("changes should describe themselves")
		}
	}
}

func TestReloadRetriesFailedAndReconnectsChanged(t *testing.T) {
	f := newFleet()
	f.setFailing("x", true)
	var mu sync.Mutex
	desired := servers("b", "x")
	m := start(t, desired, Options{
		Transport: f.transport,
		Source: func() (map[string]config.MCPServer, error) {
			mu.Lock()
			defer mu.Unlock()
			out := map[string]config.MCPServer{}
			for k, v := range desired {
				out[k] = v
			}
			return out, nil
		},
	})
	if statusOf(m, "x").State != StateFailed {
		t.Fatal("setup: x should be down")
	}

	f.setFailing("x", false)
	mu.Lock()
	changed := desired["b"]
	changed.URL = "http://elsewhere.example/mcp"
	desired["b"] = changed
	mu.Unlock()

	changes, err := m.Reload(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c := findChange(changes, "x"); c.Action != "retried" || c.State != StateConnected {
		t.Fatalf("x: %+v", c)
	}
	if c := findChange(changes, "b"); c.Action != "changed" || c.State != StateConnected || f.count("b") != 2 {
		t.Fatalf("b: %+v connects=%d", c, f.count("b"))
	}
}

func TestReloadWithoutASourceStillRetries(t *testing.T) {
	f := newFleet()
	f.setFailing("x", true)
	m := start(t, servers("x"), Options{Transport: f.transport})
	f.setFailing("x", false)
	changes, err := m.Reload(context.Background())
	if err != nil || len(changes) != 1 || changes[0].State != StateConnected {
		t.Fatalf("changes = %+v err=%v", changes, err)
	}
}

func TestReloadSourceErrorIsReturned(t *testing.T) {
	m := NewManager(servers("a"), nil, Options{Source: func() (map[string]config.MCPServer, error) {
		return nil, errors.New("config is broken")
	}})
	defer m.Close()
	if _, err := m.Reload(context.Background()); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("err = %v", err)
	}
}

func TestEmptyManagerCanPickUpServersLater(t *testing.T) {
	f := newFleet()
	m := start(t, map[string]config.MCPServer{}, Options{
		Transport: f.transport,
		Source:    func() (map[string]config.MCPServer, error) { return servers("late"), nil },
	})
	if len(m.Status()) != 0 {
		t.Fatal("starts empty")
	}
	changes, err := m.Reload(context.Background())
	if err != nil || findChange(changes, "late").State != StateConnected {
		t.Fatalf("changes = %+v err=%v", changes, err)
	}
	if byName(m.Tools(nil, &tools.Workspace{Root: t.TempDir()}))["late_echo"] == nil {
		t.Fatal("the new server's tools should be offered")
	}
}

func TestCountsIgnoreDisabled(t *testing.T) {
	f := newFleet()
	cfg := servers("on", "off")
	off := cfg["off"]
	off.Enabled = new(bool)
	cfg["off"] = off
	m := start(t, cfg, Options{Transport: f.transport})
	if up, total := m.Counts(); up != 1 || total != 1 {
		t.Fatalf("counts = %d/%d", up, total)
	}
}

func TestChangeStrings(t *testing.T) {
	for _, c := range []struct {
		in   Change
		want string
	}{
		{Change{Name: "a", Action: "removed"}, "a: removed"},
		{Change{Name: "a", Action: "refreshed", Before: 3, After: 4, State: StateConnected}, "a: refreshed, tools 3 → 4"},
		{Change{Name: "a", Action: "added", After: 2, State: StateConnected}, "a: added, 2 tools"},
		{Change{Name: "a", Action: "retried", State: StateNeedsAuth}, "a: needs login (run: yolo mcp auth a)"},
		{Change{Name: "a", Action: "retried", State: StateFailed, Err: "boom\nmore"}, "a: failed: boom"},
	} {
		if got := c.in.String(); got != c.want {
			t.Errorf("got %q want %q", got, c.want)
		}
	}
}

func TestAuthDescriptionNeverShowsSecrets(t *testing.T) {
	store := NewAuthStore(filepath.Join(t.TempDir(), "auth.json"))
	url := "https://svc.example/mcp"
	m := NewManager(map[string]config.MCPServer{
		"hdr":  {Type: config.MCPRemote, URL: url, Headers: map[string]string{"Authorization": "Bearer SECRET-VALUE"}, OAuth: &config.MCPOAuth{Disabled: true}},
		"none": {Type: config.MCPRemote, URL: url, OAuth: &config.MCPOAuth{Disabled: true}},
		"oa":   {Type: config.MCPRemote, URL: url},
		"both": {Type: config.MCPRemote, URL: url, Headers: map[string]string{"X": "SECRET-VALUE"}},
	}, store, Options{})
	defer m.Close()

	desc := func(name string) string { return statusOf(m, name).Auth }
	if desc("hdr") != "static headers" || desc("none") != "none" || desc("oa") != "oauth: not logged in" {
		t.Fatalf("got %q / %q / %q", desc("hdr"), desc("none"), desc("oa"))
	}
	if !strings.HasPrefix(desc("both"), "static headers; oauth:") {
		t.Fatalf("both = %q", desc("both"))
	}

	cfg := oauthConfigFixture()
	_ = store.Save("oa", url, cfg, oauthTokenFixture("SECRET-ACCESS", "SECRET-REFRESH"))
	if got := desc("oa"); !strings.Contains(got, "logged in, token valid until") {
		t.Fatalf("valid token: %q", got)
	}
	expired := oauthTokenFixture("SECRET-ACCESS", "SECRET-REFRESH")
	expired.Expiry = time.Now().Add(-time.Hour)
	_ = store.Save("oa", url, cfg, expired)
	if got := desc("oa"); got != "oauth: logged in, refreshes automatically" {
		t.Fatalf("expired with refresh: %q", got)
	}
	expired.RefreshToken = ""
	_ = store.Save("oa", url, cfg, expired)
	if got := desc("oa"); got != "oauth: login expired" {
		t.Fatalf("expired without refresh: %q", got)
	}
	for _, st := range m.Status() {
		if strings.Contains(st.Detail(), "SECRET") || strings.Contains(st.Auth, "SECRET") {
			t.Fatalf("a secret leaked into %s: %s", st.Name, st.Detail())
		}
	}
}
