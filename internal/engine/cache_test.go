package engine

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/undeadops/yolo/internal/config"
)

// anthropicServer answers like the Anthropic API: the first request with a tool
// call, later ones with text. It records every request body.
func anthropicServer(t *testing.T, toolFirst bool) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		first := len(bodies) == 0
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		sseEvent(w, "message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude-test","usage":{"input_tokens":1,"output_tokens":1}}}`)
		if first && toolFirst {
			sseEvent(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"read_file","input":{}}}`)
			sseEvent(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"f.txt\"}"}}`)
			sseEvent(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
			sseEvent(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":2}}`)
		} else {
			sseEvent(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
			sseEvent(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`)
			sseEvent(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
			sseEvent(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`)
		}
		sseEvent(w, "message_stop", `{"type":"message_stop"}`)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), bodies...)
	}
}

// cacheMarks returns where a request asks for caching: "system" and the index
// of each message with a cache_control block.
func cacheMarks(t *testing.T, body string) (marks []string, total int) {
	t.Helper()
	var req struct {
		System   []map[string]any `json:"system"`
		Messages []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
		Tools []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("bad body: %v\n%s", err, body)
	}
	for _, b := range req.System {
		if _, ok := b["cache_control"]; ok {
			marks = append(marks, "system")
		}
	}
	for i, m := range req.Messages {
		for _, c := range m.Content {
			if _, ok := c["cache_control"]; ok {
				marks = append(marks, "m"+string(rune('0'+i)))
			}
		}
	}
	for _, tool := range req.Tools {
		if _, ok := tool["cache_control"]; ok {
			marks = append(marks, "tool")
		}
	}
	return marks, strings.Count(body, `"cache_control"`)
}

func claudeEngine(t *testing.T, url string) *Engine {
	eng := newEngine(t, "http://unused.invalid", config.Model{})
	eng.Config.Provider["claude"] = config.Provider{
		Type:    config.TypeAnthropic,
		Options: config.Options{BaseURL: url, APIKey: "test-key"},
	}
	if err := os.WriteFile(filepath.Join(eng.Workspace.Root, "f.txt"), []byte("file-contents-42"), 0o644); err != nil {
		t.Fatal(err)
	}
	return eng
}

func TestClaudeRequestsMarkTheSystemPromptAndTheLastTwoMessages(t *testing.T) {
	srv, requests := anthropicServer(t, true)
	eng := claudeEngine(t, srv.URL)

	res, err := eng.Run(context.Background(), Turn{ModelRef: "claude/claude-test", Prompt: "read f.txt"}, Events{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Run(context.Background(), Turn{SessionID: res.SessionID, ModelRef: "claude/claude-test", Prompt: "and again?"}, Events{}); err != nil {
		t.Fatal(err)
	}

	reqs := requests()
	if len(reqs) != 3 {
		t.Fatalf("expected the tool step, its follow-up and the second turn: %d requests", len(reqs))
	}
	want := [][]string{
		{"system", "m0"},       // one user message
		{"system", "m1", "m2"}, // user, assistant tool_use, user tool_result: the last two
		{"system", "m3", "m4"}, // five messages: the last two
	}
	for i, body := range reqs {
		marks, total := cacheMarks(t, body)
		if strings.Join(marks, ",") != strings.Join(want[i], ",") {
			t.Errorf("request %d marks = %v, want %v", i, marks, want[i])
		}
		if total != len(marks) || total > 4 {
			t.Errorf("request %d: %d cache_control entries, Anthropic allows 4", i, total)
		}
	}
}

func TestOnlyAnthropicRequestsAskForCaching(t *testing.T) {
	var bodies []string
	srv := localToolServer(t, "list_dir", `{}`, &bodies)
	eng := newEngine(t, srv.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	runTurn(t, eng, "hello")
	if len(bodies) == 0 {
		t.Fatal("no request")
	}
	for _, b := range bodies {
		if strings.Contains(b, "cache_control") {
			t.Fatalf("an OpenAI-compatible server must not be sent Anthropic's cache markers: %.300s", b)
		}
	}
}

func TestSubAgentsOnClaudeCacheToo(t *testing.T) {
	srv, requests := anthropicServer(t, false)
	parent := newScripted(t, toolCall("delegate", `{"task":"look"}`), say("ok"))
	eng := newEngine(t, parent.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	eng.Config.Provider["claude"] = config.Provider{Type: config.TypeAnthropic, Options: config.Options{BaseURL: srv.URL, APIKey: "k"}}
	eng.Config.Agents = map[string]config.Agent{"scout": {Model: "claude/claude-test", Trust: true}}
	runTurn(t, eng, "go")
	reqs := requests()
	if len(reqs) == 0 {
		t.Fatal("the sub-agent never called Claude")
	}
	if marks, _ := cacheMarks(t, reqs[0]); len(marks) == 0 || marks[0] != "system" {
		t.Fatalf("marks = %v", marks)
	}
}
