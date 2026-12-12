package engine

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"context"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/session"
	"github.com/undeadops/yolo/internal/tools"
)

func newEngine(t *testing.T, url string, hints config.Model) *Engine {
	t.Helper()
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
	return &Engine{Config: cfg, Workspace: &tools.Workspace{Root: t.TempDir()}, Store: store}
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
