package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/tools"
)

// busyServer streams a short answer after a delay and reports how many
// requests it handled at the same time at most.
func busyServer(t *testing.T, delay time.Duration, peak *atomic.Int32) *httptest.Server {
	t.Helper()
	var now atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			http.NotFound(w, r)
			return
		}
		n := now.Add(1)
		defer now.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(delay)
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}))
	t.Cleanup(srv.Close)
	return srv
}

// parentOf delegates to the named agent n times, awaits them, then finishes.
func parentOf(t *testing.T, agent string, n int) *scripted {
	t.Helper()
	var steps []step
	for i := 0; i < n; i++ {
		steps = append(steps, toolCall("delegate", fmt.Sprintf(`{"agent":%q,"task":"job %d"}`, agent, i)))
	}
	steps = append(steps, toolCall("await_agents", `{}`), say("all done"))
	return newScripted(t, steps...)
}

func TestSubAgentsOnALocalServerStayWithinTheLimit(t *testing.T) {
	for name, c := range map[string]struct {
		setting  int // maxConcurrent in the config; 0 is the default
		wantPeak int32
	}{
		"default is 2":   {0, 2},
		"set to 1":       {1, 1},
		"unlimited (-1)": {-1, 4},
	} {
		var peak atomic.Int32
		srv := busyServer(t, 150*time.Millisecond, &peak)
		parent := parentOf(t, "w", 4)
		eng := newEngine(t, parent.URL, config.Model{})
		eng.Workspace.Approver = &decider{allow: true}
		// the sub-agents use the busy server, as their own provider "sub"
		eng.Config.Provider["sub"] = config.Provider{
			Type:    config.TypeOpenAICompat,
			Options: config.Options{BaseURL: srv.URL, MaxConcurrent: c.setting},
		}
		eng.Config.Agents = map[string]config.Agent{"w": {Model: "sub/worker", Trust: true}}
		runTurn(t, eng, "go")
		if peak.Load() != c.wantPeak {
			t.Errorf("%s: the server saw up to %d at once, want %d", name, peak.Load(), c.wantPeak)
		}
		if got := lastBody(parent); strings.Count(got, "[job") != 4 {
			t.Errorf("%s: all four reports should still arrive: %.300s", name, got)
		}
	}
}

// With one slot, the parent and its sub-agents share the same server. The
// parent is not asking while it waits for them, so this must not deadlock.
func TestOneSlotDoesNotDeadlockAParentWaitingOnItsAgents(t *testing.T) {
	var peak atomic.Int32
	srv := busyServer(t, 30*time.Millisecond, &peak)
	parent := parentOf(t, "w", 2)
	eng := newEngine(t, parent.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	p := eng.Config.Provider["fake"]
	p.Options.MaxConcurrent = 1
	eng.Config.Provider["fake"] = p
	// the agents are on the SAME provider as the parent
	eng.Config.Agents = map[string]config.Agent{"w": {Model: "fake/other", Trust: true}}
	_ = srv

	done := make(chan struct{})
	go func() { runTurn(t, eng, "go"); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("deadlock: the parent never finished")
	}
}

func TestAQueuedRequestSaysSo(t *testing.T) {
	defer func(d time.Duration) { slowWait = d }(slowWait)
	slowWait = 100 * time.Millisecond
	var peak atomic.Int32
	srv := busyServer(t, 600*time.Millisecond, &peak)
	eng := newEngine(t, srv.URL, config.Model{})
	p := eng.Config.Provider["fake"]
	p.Options.MaxConcurrent = 1
	eng.Config.Provider["fake"] = p
	eng.Workspace.Seen = tools.NewSeenFiles() // two turns at once is only done here; Run would set this lazily

	var mu sync.Mutex
	var hints []string
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go"}, Events{
				WaitHint: func(h string) { mu.Lock(); hints = append(hints, h); mu.Unlock() },
			})
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	queued := 0
	for _, h := range hints {
		if strings.Contains(h, "queued: this server takes 1 requests at a time and 1 are running") {
			queued++
		}
	}
	if queued == 0 {
		t.Fatalf("the waiting turn should say it is queued: %q", hints)
	}
	if peak.Load() != 1 {
		t.Fatalf("peak = %d", peak.Load())
	}
}
