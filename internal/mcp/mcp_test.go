package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/tools"
)

// TestMain doubles as a stdio MCP server: the stdio test re-runs this binary
// with YOLO_MCP_HELPER set.
func TestMain(m *testing.M) {
	if os.Getenv("YOLO_MCP_HELPER") == "1" {
		if ms, err := strconv.Atoi(os.Getenv("YOLO_MCP_EXIT_AFTER_MS")); err == nil {
			go func() { time.Sleep(time.Duration(ms) * time.Millisecond); os.Exit(3) }() // a server that dies
		}
		srv := newFakeServer(os.Getenv("YOLO_MCP_GREETING"))
		if err := srv.Run(context.Background(), &mcpsdk.StdioTransport{}); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

type echoIn struct {
	Text string `json:"text" jsonschema:"text to echo"`
}

// newFakeServer has an echo tool, one that reports an error, and one with a
// large result.
func newFakeServer(greeting string) *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "fake", Version: "0"}, nil)
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "echo", Description: "echo text back"},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, in echoIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: greeting + in.Text}}}, nil, nil
		})
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "boom.now", Description: "always fails"},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{IsError: true, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "it broke"}}}, nil, nil
		})
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "big", Description: "large output"},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: strings.Repeat("z", 500)}}}, nil, nil
		})
	return srv
}

// inMemory connects each server name to its own fake server.
func inMemory(failing ...string) func(string, config.MCPServer) (mcpsdk.Transport, error) {
	return func(name string, _ config.MCPServer) (mcpsdk.Transport, error) {
		for _, f := range failing {
			if f == name {
				return nil, errors.New("cannot start " + name)
			}
		}
		client, server := mcpsdk.NewInMemoryTransports()
		if _, err := newFakeServer(name+": ").Connect(context.Background(), server, nil); err != nil {
			return nil, err
		}
		return client, nil
	}
}

type recordingApprover struct {
	allow bool
	asked []string
}

func (a *recordingApprover) Approve(_ context.Context, action, detail string) (bool, error) {
	a.asked = append(a.asked, action+" "+detail)
	return a.allow, nil
}

func start(t *testing.T, servers map[string]config.MCPServer, opts Options) *Manager {
	t.Helper()
	m := NewManager(servers, nil, opts)
	t.Cleanup(m.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	m.Start(ctx)
	m.Wait(ctx)
	return m
}

func byName(ts []fantasy.AgentTool) map[string]fantasy.AgentTool {
	out := map[string]fantasy.AgentTool{}
	for _, t := range ts {
		out[t.Info().Name] = t
	}
	return out
}

func call(t *testing.T, tool fantasy.AgentTool, input string) fantasy.ToolResponse {
	t.Helper()
	resp, err := tool.Run(context.Background(), fantasy.ToolCall{ID: "1", Name: tool.Info().Name, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func remote() config.MCPServer {
	return config.MCPServer{Type: config.MCPRemote, URL: "http://unused.example/mcp"}
}

func TestToolsAreBridgedWithApproval(t *testing.T) {
	m := start(t, map[string]config.MCPServer{"alpha": remote(), "beta": remote()}, Options{Transport: inMemory()})
	ws := &tools.Workspace{Root: t.TempDir()}
	appr := &recordingApprover{allow: true}
	all := byName(m.Tools(appr, ws))

	for _, want := range []string{"alpha_echo", "alpha_boom_now", "alpha_big", "beta_echo"} {
		if all[want] == nil {
			t.Fatalf("missing tool %s in %v", want, all)
		}
	}
	info := all["alpha_echo"].Info()
	if _, ok := info.Parameters["text"]; !ok || len(info.Required) != 1 || info.Required[0] != "text" {
		t.Fatalf("schema not carried over: %+v", info)
	}
	if !strings.Contains(info.Description, "[alpha]") || !strings.Contains(info.Description, "echo text back") {
		t.Fatalf("description = %q", info.Description)
	}

	resp := call(t, all["alpha_echo"], `{"text":"hi"}`)
	if resp.IsError || resp.Content != "alpha: hi" {
		t.Fatalf("resp = %+v", resp)
	}
	if len(appr.asked) != 1 || !strings.HasPrefix(appr.asked[0], "mcp:alpha:echo ") || !strings.Contains(appr.asked[0], "hi") {
		t.Fatalf("approver asked %v", appr.asked)
	}

	if resp := call(t, all["alpha_boom_now"], `{}`); !resp.IsError || resp.Content != "it broke" {
		t.Fatalf("a tool error must come back as an error: %+v", resp)
	}
	if resp := call(t, all["alpha_echo"], `not json`); !resp.IsError {
		t.Fatal("bad arguments must be an error")
	}
}

func TestDeniedCallNeverReachesServer(t *testing.T) {
	m := start(t, map[string]config.MCPServer{"alpha": remote()}, Options{Transport: inMemory()})
	appr := &recordingApprover{allow: false}
	all := byName(m.Tools(appr, &tools.Workspace{Root: t.TempDir()}))
	resp := call(t, all["alpha_echo"], `{"text":"secret"}`)
	if !resp.IsError || !strings.Contains(resp.Content, "permission denied") {
		t.Fatalf("resp = %+v", resp)
	}
	if byName(m.Tools(nil, &tools.Workspace{Root: t.TempDir()}))["alpha_echo"] == nil {
		t.Fatal("tools still listed")
	}
	nilApprover := byName(m.Tools(nil, &tools.Workspace{Root: t.TempDir()}))["alpha_echo"]
	if resp := call(t, nilApprover, `{"text":"x"}`); !resp.IsError {
		t.Fatal("no approver means deny")
	}
}

func TestTrustSkipsApproval(t *testing.T) {
	srv := remote()
	srv.Trust = true
	m := start(t, map[string]config.MCPServer{"alpha": srv}, Options{Transport: inMemory()})
	appr := &recordingApprover{allow: false}
	all := byName(m.Tools(appr, &tools.Workspace{Root: t.TempDir()}))
	if resp := call(t, all["alpha_echo"], `{"text":"hi"}`); resp.IsError || len(appr.asked) != 0 {
		t.Fatalf("trusted server should not prompt: %+v asked=%v", resp, appr.asked)
	}
}

func TestOutputIsTruncated(t *testing.T) {
	srv := remote()
	srv.Trust = true
	m := start(t, map[string]config.MCPServer{"alpha": srv}, Options{Transport: inMemory()})
	ws := &tools.Workspace{Root: t.TempDir(), MaxOutput: 50}
	resp := call(t, byName(m.Tools(nil, ws))["alpha_big"], `{}`)
	if len(resp.Content) > 100 || !strings.Contains(resp.Content, "[output truncated]") {
		t.Fatalf("got %d bytes: %q", len(resp.Content), resp.Content)
	}
}

func TestFailedAndDisabledServersDoNotBlockOthers(t *testing.T) {
	off := remote()
	off.Enabled = new(bool)
	m := start(t, map[string]config.MCPServer{"good": remote(), "bad": remote(), "off": off}, Options{Transport: inMemory("bad")})

	states := map[string]Status{}
	for _, st := range m.Status() {
		states[st.Name] = st
	}
	if states["good"].State != StateConnected || states["good"].Tools != 3 {
		t.Fatalf("good = %+v", states["good"])
	}
	if states["bad"].State != StateFailed || !strings.Contains(states["bad"].Err, "cannot start bad") {
		t.Fatalf("bad = %+v", states["bad"])
	}
	if states["off"].State != StateDisabled {
		t.Fatalf("off = %+v", states["off"])
	}
	for name := range byName(m.Tools(nil, &tools.Workspace{Root: t.TempDir()})) {
		if !strings.HasPrefix(name, "good_") {
			t.Fatalf("only the connected server contributes tools, got %s", name)
		}
	}
	if !strings.Contains(states["bad"].Summary(), "failed") || !strings.Contains(states["good"].Summary(), "3 tools") {
		t.Fatalf("summaries: %q / %q", states["bad"].Summary(), states["good"].Summary())
	}
}

func TestToolNameIsSafeAndBounded(t *testing.T) {
	if got := ToolName("my server", "do.it/now"); got != "my_server_do_it_now" {
		t.Fatalf("got %q", got)
	}
	if got := ToolName(strings.Repeat("s", 50), strings.Repeat("t", 50)); len(got) != 64 {
		t.Fatalf("len = %d", len(got))
	}
}

func TestStdioServerGetsItsEnvironment(t *testing.T) {
	srv := config.MCPServer{
		Type:        config.MCPLocal,
		Command:     []string{os.Args[0]},
		Environment: map[string]string{"YOLO_MCP_HELPER": "1", "YOLO_MCP_GREETING": "${YOLO_TEST_GREETING}"},
		Trust:       true,
	}
	t.Setenv("YOLO_TEST_GREETING", "hello from stdio: ")
	m := start(t, map[string]config.MCPServer{"local": srv}, Options{})
	st := m.Status()[0]
	if st.State != StateConnected {
		t.Fatalf("status = %+v", st)
	}
	resp := call(t, byName(m.Tools(nil, &tools.Workspace{Root: t.TempDir()}))["local_echo"], `{"text":"x"}`)
	if resp.IsError || resp.Content != "hello from stdio: x" {
		t.Fatalf("resp = %+v", resp)
	}
}

func TestStdioCommandThatCannotStartFails(t *testing.T) {
	m := start(t, map[string]config.MCPServer{"nope": {Type: config.MCPLocal, Command: []string{"/definitely/not/here"}}}, Options{})
	if st := m.Status()[0]; st.State != StateFailed {
		t.Fatalf("status = %+v", st)
	}
}

func TestHTTPServerReceivesConfiguredHeaders(t *testing.T) {
	var sawHeader atomic.Value
	handler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return newFakeServer("http: ") }, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "key-123" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		sawHeader.Store(r.Header.Get("X-Api-Key"))
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close) // registered before the managers, so they close first

	t.Setenv("YOLO_TEST_KEY", "key-123")
	srv := config.MCPServer{
		Type: config.MCPRemote, URL: ts.URL, Transport: "http", Trust: true,
		Headers: map[string]string{"X-Api-Key": "${YOLO_TEST_KEY}"},
		OAuth:   &config.MCPOAuth{Disabled: true},
	}
	m := start(t, map[string]config.MCPServer{"web": srv}, Options{})
	if st := m.Status()[0]; st.State != StateConnected || st.Tools != 3 {
		t.Fatalf("status = %+v", st)
	}
	if sawHeader.Load() != "key-123" {
		t.Fatal("header was not sent with the expanded value")
	}
	resp := call(t, byName(m.Tools(nil, &tools.Workspace{Root: t.TempDir()}))["web_echo"], `{"text":"x"}`)
	if resp.Content != "http: x" {
		t.Fatalf("resp = %+v", resp)
	}

	wrong := srv
	wrong.Headers = map[string]string{"X-Api-Key": "wrong"}
	m2 := start(t, map[string]config.MCPServer{"web": wrong}, Options{})
	if st := m2.Status()[0]; st.State != StateFailed {
		t.Fatalf("a rejected header should fail the connection, got %+v", st)
	}
}

func TestAuthStoreRoundTripAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "mcp-auth.json")
	s := NewAuthStore(path)
	if _, _, ok := s.Load("x", "https://a/mcp"); ok {
		t.Fatal("empty store has nothing")
	}
	cfg := oauthConfigFixture()
	tok := oauthTokenFixture("acc", "ref")
	if err := s.Save("x", "https://a/mcp", cfg, tok); err != nil {
		t.Fatal(err)
	}
	gotCfg, gotTok, ok := s.Load("x", "https://a/mcp")
	if !ok || gotCfg.ClientID != "cid" || gotTok.AccessToken != "acc" || gotTok.RefreshToken != "ref" {
		t.Fatalf("got %+v %+v %v", gotCfg, gotTok, ok)
	}
	if _, _, ok := s.Load("x", "https://other/mcp"); ok {
		t.Fatal("a login for another URL must not be reused")
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	if had, err := s.Delete("x"); !had || err != nil {
		t.Fatalf("delete: %v %v", had, err)
	}
	if had, _ := s.Delete("x"); had {
		t.Fatal("already gone")
	}
}

func TestApprovalActionsCarryTheServer(t *testing.T) {
	for _, c := range []struct{ server, tool, action string }{
		{"browse", "execute", "mcp:browse:execute"},
		{"my:server", "do:it", "mcp:my_server:do:it"}, // a colon in the server name is replaced; the tool keeps its own
	} {
		action := ApprovalAction(c.server, c.tool)
		if action != c.action {
			t.Errorf("ApprovalAction(%q,%q) = %q, want %q", c.server, c.tool, action, c.action)
		}
		server, tool := ParseAction(action)
		wantServer := strings.ReplaceAll(c.server, ":", "_")
		if server != wantServer || tool != c.tool || ServerOfAction(action) != wantServer {
			t.Errorf("ParseAction(%q) = %q, %q", action, server, tool)
		}
	}
	for _, other := range []string{"bash", "write_file", "consult:claude/opus", "delegate:explorer", "mcp:", "mcp:nosecondpart", ""} {
		if server, tool := ParseAction(other); server != "" || tool != "" || ServerOfAction(other) != "" {
			t.Errorf("%q is not an MCP action, got %q %q", other, server, tool)
		}
	}
}

func TestFormatArgsReadsLikeText(t *testing.T) {
	for name, c := range map[string]struct {
		args map[string]any
		want string
	}{
		"none":             {map[string]any{}, "(no arguments)"},
		"lone string":      {map[string]any{"code": "a\nb"}, "a\nb"},
		"several":          {map[string]any{"url": "https://x", "n": float64(3), "deep": map[string]any{"k": "v"}}, "deep: {\"k\":\"v\"}\nn: 3\nurl: https://x"},
		"multi-line among": {map[string]any{"a": "one", "b": "x\ny"}, "a: one\nb:\nx\ny"},
	} {
		if got := formatArgs(c.args); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestAskListKeepsPromptingOnATrustedServer(t *testing.T) {
	srv := remote()
	srv.Trust = true
	srv.Ask = []string{"echo"}
	m := start(t, map[string]config.MCPServer{"alpha": srv}, Options{Transport: inMemory()})
	appr := &recordingApprover{allow: true}
	all := byName(m.Tools(appr, &tools.Workspace{Root: t.TempDir()}))

	call(t, all["alpha_big"], `{}`)
	if len(appr.asked) != 0 {
		t.Fatalf("a trusted server's other tools must not ask: %v", appr.asked)
	}
	call(t, all["alpha_echo"], `{"text":"x"}`)
	if len(appr.asked) != 1 || !strings.HasPrefix(appr.asked[0], "mcp:alpha:echo ") {
		t.Fatalf("a tool on the ask list must still ask: %v", appr.asked)
	}

	if !AlwaysAsks(map[string]config.MCPServer{"alpha": srv}, "alpha", "echo") || AlwaysAsks(map[string]config.MCPServer{"alpha": srv}, "alpha", "big") || AlwaysAsks(nil, "alpha", "echo") {
		t.Fatal("AlwaysAsks should follow the ask list")
	}
}

func TestReloadAppliesTrustChangesWithoutReconnecting(t *testing.T) {
	f := newFleet()
	cfg := servers("a")
	var current = cfg
	m := start(t, cfg, Options{Transport: f.transport, Source: func() (map[string]config.MCPServer, error) { return current, nil }})
	appr := &recordingApprover{allow: true}
	call(t, byName(m.Tools(appr, &tools.Workspace{Root: t.TempDir()}))["a_echo"], `{"text":"x"}`)
	if len(appr.asked) != 1 {
		t.Fatal("untrusted asks")
	}

	trusted := cfg["a"]
	trusted.Trust = true
	current = map[string]config.MCPServer{"a": trusted}
	if _, err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.count("a") != 1 {
		t.Fatalf("a trust-only change must not reconnect (connects = %d)", f.count("a"))
	}
	call(t, byName(m.Tools(appr, &tools.Workspace{Root: t.TempDir()}))["a_echo"], `{"text":"x"}`)
	if len(appr.asked) != 1 {
		t.Fatalf("after the reload the server is trusted: %v", appr.asked)
	}
}

func TestStdioServerDyingIsNoticed(t *testing.T) {
	srv := config.MCPServer{
		Type:    config.MCPLocal,
		Command: []string{os.Args[0]},
		Environment: map[string]string{
			"YOLO_MCP_HELPER": "1", "YOLO_MCP_EXIT_AFTER_MS": "700",
		},
		Trust: true,
	}
	m := start(t, map[string]config.MCPServer{"mortal": srv}, Options{})
	if st := statusOf(m, "mortal"); st.State != StateConnected {
		t.Fatalf("it should start out connected: %+v", st)
	}
	eventually(t, "the dead process to be noticed", func() bool { return statusOf(m, "mortal").State == StateFailed })
	st := statusOf(m, "mortal")
	if !strings.Contains(st.Err, "connection lost") || st.Tools != 0 {
		t.Fatalf("status = %+v", st)
	}
	if up, total := m.Counts(); up != 0 || total != 1 {
		t.Fatalf("counts = %d/%d", up, total)
	}
	if len(m.Tools(nil, &tools.Workspace{Root: t.TempDir()})) != 0 {
		t.Fatal("a dead server must not offer tools")
	}
}
