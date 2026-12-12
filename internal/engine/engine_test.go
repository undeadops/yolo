package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"context"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/mcp"
	"github.com/undeadops/yolo/internal/provider"
	"github.com/undeadops/yolo/internal/session"
	"github.com/undeadops/yolo/internal/tools"
)

func newEngine(t *testing.T, url string, hints config.Model) *Engine {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // keep the real ~/.claude and ~/.config out of tests
	store, err := session.Open(filepath.Join(t.TempDir(), "yolo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	cfg := &config.Config{Provider: map[string]config.Provider{
		"fake": {
			Type:    config.TypeOpenAICompat,
			Options: config.Options{BaseURL: url},
			Models:  map[string]config.Model{"m": hints},
		},
	}}
	models := provider.NewCatalog()
	models.Seed("fake", nil) // these tests' servers only speak chat; skip the /models lookup
	return &Engine{Config: cfg, Workspace: &tools.Workspace{Root: t.TempDir()}, Store: store, Models: models}
}

func chunk(w io.Writer, body string) {
	fmt.Fprintf(w, "data: %s\n\n", body)
}

func TestStepLimitStopsToolLoop(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		// Always ask for a tool, with a sloppy name and argument spelling.
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c","type":"function","function":{"name":"readFile","arguments":"{\"file_path\":\"nope.txt\"}"}}]}}]}`)
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
		chunk(w, "[DONE]")
	}))
	defer srv.Close()
	eng := newEngine(t, srv.URL, config.Model{MaxSteps: 3})

	var notices []string
	_, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go"}, Events{
		Notice: func(s string) { notices = append(notices, s) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("model called %d times, want 3", calls.Load())
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "stopped after 3 steps") {
		t.Fatalf("notices = %v", notices)
	}
}

func TestSmallContextTrimsSentHistoryOnly(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"`+strings.Repeat("a", 6000)+`"},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}))
	defer srv.Close()
	eng := newEngine(t, srv.URL, config.Model{ContextTokens: 5000})
	eng.Config.Compact.Disabled = true // this test is about trimming

	res, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "first-prompt"}, Events{})
	if err != nil {
		t.Fatal(err)
	}
	var notices []string
	_, err = eng.Run(context.Background(), Turn{SessionID: res.SessionID, ModelRef: "fake/m", Prompt: "second-prompt"},
		Events{Notice: func(s string) { notices = append(notices, s) }})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(bodies[1], "first-prompt") || !strings.Contains(bodies[1], "second-prompt") {
		t.Fatalf("old turn should be left out of the request: %s", bodies[1][:200])
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "oldest") {
		t.Fatalf("notices = %v", notices)
	}
	msgs, _ := eng.Store.Messages(res.SessionID)
	if len(msgs) != 4 {
		t.Fatalf("stored history must stay complete, got %d messages", len(msgs))
	}
}

func sseEvent(w io.Writer, event, data string) {
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
}

// TestSessionMovesFromLocalToAnthropic starts a session on an OpenAI-compatible
// server with a tool call, then continues it on an Anthropic endpoint and
// checks the replayed history is well formed for Anthropic: tool_use and
// tool_result blocks that pair up.
func TestSessionMovesFromLocalToAnthropic(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(string(b), "file-contents-42") {
			chunk(w, `{"id":"2","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"read it"},"finish_reason":"stop"}]}`)
		} else {
			chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_abc","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"f.txt\"}"}}]}}]}`)
			chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
		}
		chunk(w, "[DONE]")
	}))
	defer local.Close()

	var anthropicBody string
	claude := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		anthropicBody = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		sseEvent(w, "message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude-test","usage":{"input_tokens":1,"output_tokens":1}}}`)
		sseEvent(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		sseEvent(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"claude here"}}`)
		sseEvent(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
		sseEvent(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`)
		sseEvent(w, "message_stop", `{"type":"message_stop"}`)
	}))
	defer claude.Close()

	eng := newEngine(t, local.URL, config.Model{})
	eng.Config.Provider["claude"] = config.Provider{
		Type:    config.TypeAnthropic,
		Options: config.Options{BaseURL: claude.URL, APIKey: "test-key"},
	}
	if err := os.WriteFile(filepath.Join(eng.Workspace.Root, "f.txt"), []byte("file-contents-42"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "read f.txt"}, Events{})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	_, err = eng.Run(context.Background(),
		Turn{SessionID: res.SessionID, ModelRef: "claude/claude-test", Prompt: "and now?"},
		Events{Text: func(d string) { text.WriteString(d) }})
	if err != nil {
		t.Fatal(err)
	}
	if text.String() != "claude here" {
		t.Fatalf("streamed %q", text.String())
	}

	var req struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type      string `json:"type"`
				ID        string `json:"id"`
				ToolUseID string `json:"tool_use_id"`
				Name      string `json:"name"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(anthropicBody), &req); err != nil {
		t.Fatalf("bad request body: %v\n%s", err, anthropicBody)
	}
	if req.Model != "claude-test" {
		t.Fatalf("model = %q", req.Model)
	}
	var useID, resultID string
	var order []string
	for _, m := range req.Messages {
		for _, c := range m.Content {
			order = append(order, m.Role+":"+c.Type)
			switch c.Type {
			case "tool_use":
				useID = c.ID
				if c.Name != "read_file" {
					t.Errorf("tool name = %q", c.Name)
				}
			case "tool_result":
				resultID = c.ToolUseID
			}
		}
	}
	if useID == "" || useID != resultID {
		t.Fatalf("tool_use %q and tool_result %q must pair up; sequence %v", useID, resultID, order)
	}
	if !strings.Contains(anthropicBody, "file-contents-42") {
		t.Fatal("tool output missing from replayed history")
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Role != "user" {
		t.Fatalf("request must end on a user turn, got %q (sequence %v)", last.Role, order)
	}
}

// TestSessionMovesFromAnthropicToLocal covers Claude replies that carry signed
// thinking blocks, which a local server must never be sent as-is.
func TestSessionMovesFromAnthropicToLocal(t *testing.T) {
	claude := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		sseEvent(w, "message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude-test","usage":{"input_tokens":1,"output_tokens":1}}}`)
		sseEvent(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
		sseEvent(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"secret-reasoning"}}`)
		sseEvent(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-xyz"}}`)
		sseEvent(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
		sseEvent(w, "content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)
		sseEvent(w, "content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"from claude"}}`)
		sseEvent(w, "content_block_stop", `{"type":"content_block_stop","index":1}`)
		sseEvent(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`)
		sseEvent(w, "message_stop", `{"type":"message_stop"}`)
	}))
	defer claude.Close()

	var localBody string
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		localBody = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"local here"},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}))
	defer local.Close()

	eng := newEngine(t, local.URL, config.Model{})
	eng.Config.Provider["claude"] = config.Provider{
		Type:    config.TypeAnthropic,
		Options: config.Options{BaseURL: claude.URL, APIKey: "test-key"},
	}
	res, err := eng.Run(context.Background(), Turn{ModelRef: "claude/claude-test", Prompt: "hi"}, Events{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Run(context.Background(), Turn{SessionID: res.SessionID, ModelRef: "fake/m", Prompt: "again"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(localBody, "from claude") {
		t.Fatalf("assistant text missing: %s", localBody)
	}
	if strings.Contains(localBody, "sig-xyz") {
		t.Fatalf("Anthropic thinking signature leaked to the local server: %s", localBody)
	}
}

func TestSystemPromptReachesModel(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}))
	defer srv.Close()
	eng := newEngine(t, srv.URL, config.Model{})
	eng.Workspace.ExtraRoots = []string{"/opt/extra"}

	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "pwd?"}, Events{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Working directory: " + eng.Workspace.Root, "/opt/extra", "never ask the user to run a command", "Match the surrounding comment density", "Investigate (read the file"} {
		if !strings.Contains(body, want) {
			t.Errorf("request missing %q", want)
		}
	}
}

func TestStandingInstructionsReachModel(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}))
	defer srv.Close()
	eng := newEngine(t, srv.URL, config.Model{})
	if err := os.WriteFile(filepath.Join(eng.Workspace.Root, "AGENTS.md"), []byte("always-say-ahoy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "hi"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "always-say-ahoy") || !strings.Contains(body, "Standing instructions") {
		t.Fatalf("AGENTS.md missing from the request: %s", body)
	}
}

type allowAll struct{ asked []string }

func (a *allowAll) Approve(_ context.Context, action, _ string) (bool, error) {
	a.asked = append(a.asked, action)
	return true, nil
}

// TestMCPToolsReachTheModelAndRun checks the whole path: a configured MCP
// server's tool is offered to the model, the model calls it, approval is
// asked, and the result goes back in the next request.
func TestMCPToolsReachTheModelAndRun(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(string(b), "SHOUTED-PINEAPPLE") {
			chunk(w, `{"id":"2","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
		} else {
			chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"demo_shout","arguments":"{\"text\":\"pineapple\"}"}}]}}]}`)
			chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
		}
		chunk(w, "[DONE]")
	}))
	defer srv.Close()

	mcpServer := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "demo", Version: "0"}, nil)
	type in struct {
		Text string `json:"text"`
	}
	mcpsdk.AddTool(mcpServer, &mcpsdk.Tool{Name: "shout", Description: "shout"},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, a in) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "SHOUTED-" + strings.ToUpper(a.Text)}}}, nil, nil
		})
	mgr := mcp.NewManager(map[string]config.MCPServer{"demo": {Type: config.MCPRemote, URL: "http://unused.example/mcp"}}, nil, mcp.Options{
		Transport: func(string, config.MCPServer) (mcpsdk.Transport, error) {
			client, server := mcpsdk.NewInMemoryTransports()
			_, err := mcpServer.Connect(context.Background(), server, nil)
			return client, err
		},
	})
	defer mgr.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	mgr.Start(ctx)
	mgr.Wait(ctx)

	eng := newEngine(t, srv.URL, config.Model{})
	appr := &allowAll{}
	eng.Workspace.Approver = appr
	eng.MCP = mgr

	var tools []string
	if _, err := eng.Run(ctx, Turn{ModelRef: "fake/m", Prompt: "shout"}, Events{ToolCall: func(n, _ string) { tools = append(tools, n) }}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bodies[0], `"name":"demo_shout"`) {
		t.Fatalf("MCP tool was not offered to the model: %s", bodies[0])
	}
	if len(tools) != 1 || tools[0] != "demo_shout" || len(appr.asked) != 1 || appr.asked[0] != "mcp:demo_shout" {
		t.Fatalf("tools=%v asked=%v", tools, appr.asked)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[1], "SHOUTED-PINEAPPLE") {
		t.Fatalf("tool result did not reach the model: %v", bodies)
	}
}

type fixedAsker struct{ asked []string }

func (a *fixedAsker) Ask(_ context.Context, q string, options []string) (tools.Answer, error) {
	a.asked = append(a.asked, q+" | "+strings.Join(options, ","))
	return tools.Answer{Text: "Forged"}, nil
}

func TestAskUserRoundTrip(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(string(b), "The user answered: Forged") {
			chunk(w, `{"id":"2","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"forged it is"},"finish_reason":"stop"}]}`)
		} else {
			chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"ask_user","arguments":"{\"question\":\"Which wedge?\",\"options\":[\"Tour\",\"Forged\"]}"}}]}}]}`)
			chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
		}
		chunk(w, "[DONE]")
	}))
	defer srv.Close()

	eng := newEngine(t, srv.URL, config.Model{})
	asker := &fixedAsker{}
	eng.Workspace.Asker = asker
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "help me pick"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bodies[0], `"name":"ask_user"`) || !strings.Contains(bodies[0], "call ask_user") {
		t.Fatalf("ask_user and its guidance should reach the model: %s", bodies[0])
	}
	if len(asker.asked) != 1 || asker.asked[0] != "Which wedge? | Tour,Forged" {
		t.Fatalf("asked = %v", asker.asked)
	}
	if len(bodies) != 2 {
		t.Fatalf("answer did not go back to the model: %d requests", len(bodies))
	}
}

func TestNoAskUserWithoutAsker(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}))
	defer srv.Close()
	eng := newEngine(t, srv.URL, config.Model{})
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "hi"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "ask_user") {
		t.Fatalf("nobody to ask, so the tool must not be offered: %s", body)
	}
}

// windowServer serves /models with a context window and streams a long reply
// to anything else.
func windowServer(t *testing.T, window int, bodies *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			fmt.Fprintf(w, `{"data":[{"id":"m","max_model_len":%d}]}`, window)
			return
		}
		b, _ := io.ReadAll(r.Body)
		*bodies = append(*bodies, string(b))
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"`+strings.Repeat("a", 6000)+`"},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestServerReportedWindowTrimsHistory(t *testing.T) {
	var bodies []string
	srv := windowServer(t, 5000, &bodies)
	eng := newEngine(t, srv.URL, config.Model{}) // no window in the config
	eng.Config.Compact.Disabled = true           // this test is about trimming
	eng.Models = provider.NewCatalog()
	eng.Config.Provider["fake"] = config.Provider{
		Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL},
	}

	res, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "first-prompt"}, Events{})
	if err != nil {
		t.Fatal(err)
	}
	var notices []string
	if _, err := eng.Run(context.Background(), Turn{SessionID: res.SessionID, ModelRef: "fake/m", Prompt: "second-prompt"},
		Events{Notice: func(s string) { notices = append(notices, s) }}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(bodies[1], "first-prompt") || !strings.Contains(bodies[1], "second-prompt") {
		t.Fatalf("the discovered 5000-token window should have dropped the old turn")
	}
	if len(notices) != 1 {
		t.Fatalf("notices = %v", notices)
	}
}

func TestContextWindowPrecedence(t *testing.T) {
	var bodies []string
	srv := windowServer(t, 100000, &bodies)
	eng := newEngine(t, srv.URL, config.Model{})
	eng.Config.Provider["fake"] = config.Provider{
		Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL},
		Models: map[string]config.Model{"m": {}, "pinned": {ContextTokens: 1234}},
	}
	updated := make(chan struct{}, 4)
	eng.Models = provider.NewCatalog()
	eng.Models.SetOnUpdate(func() { updated <- struct{}{} })

	if n := eng.ContextWindow("fake/m"); n != 0 {
		t.Fatalf("unknown until the server answers, got %d", n)
	}
	select {
	case <-updated:
	case <-time.After(5 * time.Second):
		t.Fatal("the background lookup never finished")
	}
	if n := eng.ContextWindow("fake/m"); n != 100000 {
		t.Fatalf("discovered window = %d", n)
	}
	if n := eng.ContextWindow("fake/pinned"); n != 1234 {
		t.Fatalf("a configured window must win, got %d", n)
	}
	if n := eng.ContextWindow("nonsense"); n != 0 {
		t.Fatalf("bad ref = %d", n)
	}
	if n := eng.ContextWindow("nosuch/m"); n != 0 {
		t.Fatalf("unknown provider = %d", n)
	}
}
