package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/tools"
)

func sse(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, c := range chunks {
		fmt.Fprintf(w, "data: %s\n\n", c)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// fakeLocal streams a read_file tool call first, then streams "done" once the
// tool result shows up in the request.
func fakeLocal(sawResult *bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "hello-from-file") {
			*sawResult = true
			sse(w,
				`{"id":"2","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"do"}}]}`,
				`{"id":"2","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"ne"},"finish_reason":"stop"}]}`,
			)
			return
		}
		sse(w,
			`{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"testdata/hello.txt\"}"}}]}}]}`,
			`{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		)
	}))
}

func TestStreamingToolLoop(t *testing.T) {
	var sawResult bool
	srv := fakeLocal(&sawResult)
	defer srv.Close()

	cfg := &config.Config{Provider: map[string]config.Provider{
		"fake": {Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL}},
	}}
	var out, status bytes.Buffer
	if err := run(&out, &status, cfg, &tools.Workspace{Root: "."}, "fake/m", "read the file"); err != nil {
		t.Fatal(err)
	}
	if !sawResult {
		t.Fatal("tool result never reached the model")
	}
	if got := strings.TrimSpace(out.String()); got != "done" {
		t.Fatalf("streamed output = %q", got)
	}
	if !strings.Contains(status.String(), "[tool] read_file") {
		t.Fatalf("status = %q", status.String())
	}
}
