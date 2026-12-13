package engine

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadops/yolo/internal/config"
)

// slowServer answers a chat request after a delay, as a model that has to load first.
func slowServer(t *testing.T, delay time.Duration, requests *int) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*requests++
		mu.Unlock()
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}]}`)
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestWaitingIsReportedFromRequestToFirstReply(t *testing.T) {
	var n int
	srv := slowServer(t, 300*time.Millisecond, &n)
	eng := newEngine(t, srv.URL, config.Model{})

	type mark struct {
		on bool
		at time.Time
	}
	var marks []mark
	var text time.Time
	start := time.Now()
	_, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go"}, Events{
		Waiting: func(on bool) { marks = append(marks, mark{on, time.Now()}) },
		Text: func(string) {
			if text.IsZero() {
				text = time.Now()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(marks) != 2 || !marks[0].on || marks[1].on {
		t.Fatalf("want waiting true then false once, got %+v", marks)
	}
	if held := marks[1].at.Sub(marks[0].at); held < 250*time.Millisecond {
		t.Fatalf("waiting should last while the server is silent, lasted %v", held)
	}
	if marks[0].at.Sub(start) > 200*time.Millisecond || marks[1].at.After(text) {
		t.Fatalf("waiting starts with the request and ends no later than the first text")
	}
}

func TestWaitingEndsWhenTheTurnIsCancelled(t *testing.T) {
	var n int
	srv := slowServer(t, 5*time.Second, &n)
	eng := newEngine(t, srv.URL, config.Model{})
	ctx, cancel := context.WithCancel(context.Background())
	var marks []bool
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	_, err := eng.Run(ctx, Turn{ModelRef: "fake/m", Prompt: "go"}, Events{
		Waiting: func(on bool) { marks = append(marks, on) },
	})
	if err == nil {
		t.Fatal("a cancelled turn is an error")
	}
	if len(marks) != 2 || !marks[0] || marks[1] {
		t.Fatalf("a cancelled wait must still end, got %v", marks)
	}
}

func TestOneShotSaysWhenTheModelIsSlowAndWhenItAnswers(t *testing.T) {
	defer func(d time.Duration) { slowWait = d }(slowWait)
	slowWait = 100 * time.Millisecond
	var n int
	srv := slowServer(t, 500*time.Millisecond, &n)
	eng := newEngine(t, srv.URL, config.Model{})
	var out, status bytes.Buffer
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go"}, PrintEvents(&out, &status)); err != nil {
		t.Fatal(err)
	}
	got := status.String()
	if !strings.Contains(got, "waiting for the model") || !strings.Contains(got, "answered after") {
		t.Fatalf("status = %q", got)
	}
	if strings.Index(got, "waiting for the model") > strings.Index(got, "answered after") {
		t.Fatalf("the notice comes first: %q", got)
	}
	if out.String() != "hi" {
		t.Fatalf("out = %q", out.String())
	}
}

func TestOneShotStaysQuietWhenTheModelIsQuick(t *testing.T) {
	defer func(d time.Duration) { slowWait = d }(slowWait)
	slowWait = 2 * time.Second
	var n int
	srv := slowServer(t, 10*time.Millisecond, &n)
	eng := newEngine(t, srv.URL, config.Model{})
	var out, status bytes.Buffer
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go"}, PrintEvents(&out, &status)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if status.Len() != 0 {
		t.Fatalf("a fast model needs no notes: %q", status.String())
	}
}
