package engine

import (
	"bytes"
	"context"
	"fmt"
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
		if r.Method == http.MethodGet { // model lookups answer at once
			http.NotFound(w, r)
			return
		}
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

// omlxServer is slowServer that also answers /models/status like oMLX.
func omlxServer(t *testing.T, delay time.Duration, loaded bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if !strings.HasSuffix(r.URL.Path, "/models/status") {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"load_seconds_per_gb_estimate":0.5,"models":[{"id":"m","loaded":%v,"is_loading":false,"estimated_size":20000000000}]}`, loaded)
			return
		}
		time.Sleep(delay)
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSlowWaitAsksTheServerWhyAndSaysItOnce(t *testing.T) {
	defer func(d time.Duration) { slowWait = d }(slowWait)
	slowWait = 100 * time.Millisecond
	for name, c := range map[string]struct {
		loaded bool
		want   string
	}{
		"not loaded": {false, "the server is loading m (20.0 GB, load takes about 10s, then it reads the prompt)"},
		"loaded":     {true, "the model is loaded, so this is the server reading the prompt"},
	} {
		eng := newEngine(t, omlxServer(t, 500*time.Millisecond, c.loaded).URL, config.Model{})
		var mu sync.Mutex
		var hints []string
		_, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go"}, Events{
			WaitHint: func(h string) { mu.Lock(); hints = append(hints, h); mu.Unlock() },
		})
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		if len(hints) != 1 || hints[0] != c.want {
			t.Errorf("%s: hints = %q, want one saying %q", name, hints, c.want)
		}
		mu.Unlock()
	}
}

func TestNoHintForAServerThatCannotSay(t *testing.T) {
	defer func(d time.Duration) { slowWait = d }(slowWait)
	slowWait = 100 * time.Millisecond
	var n int
	eng := newEngine(t, slowServer(t, 500*time.Millisecond, &n).URL, config.Model{})
	var hints []string
	var mu sync.Mutex
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go"}, Events{
		WaitHint: func(h string) { mu.Lock(); hints = append(hints, h); mu.Unlock() },
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hints) != 1 || hints[0] != "" {
		t.Fatalf("the signal still comes, with nothing to add: %q", hints)
	}
}

func TestOneShotPrintsTheServersExplanation(t *testing.T) {
	defer func(d time.Duration) { slowWait = d }(slowWait)
	slowWait = 100 * time.Millisecond
	eng := newEngine(t, omlxServer(t, 500*time.Millisecond, false).URL, config.Model{})
	var out, status bytes.Buffer
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go"}, PrintEvents(&out, &status)); err != nil {
		t.Fatal(err)
	}
	if got := status.String(); !strings.Contains(got, "waiting for the model... (the server is loading m (20.0 GB, load takes about 10s, then it reads the prompt))") || !strings.Contains(got, "answered after") {
		t.Fatalf("status = %q", got)
	}
}

func TestAHintArrivingAfterTheAnswerIsDropped(t *testing.T) {
	defer func(d time.Duration) { slowWait = d }(slowWait)
	slowWait = 50 * time.Millisecond
	var mu sync.Mutex
	var hints []string
	w := newSlowWait(func() string { time.Sleep(200 * time.Millisecond); return "late" },
		func(h string) { mu.Lock(); hints = append(hints, h); mu.Unlock() })
	w.start()
	time.Sleep(100 * time.Millisecond) // the lookup is under way
	w.stop()                           // the model answered
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(hints) != 0 {
		t.Fatalf("a hint after the answer is noise: %q", hints)
	}
}
