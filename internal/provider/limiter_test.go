package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadops/yolo/internal/config"
)

func TestConcurrencyLimitDefaultsAndOverrides(t *testing.T) {
	local := config.Provider{Type: config.TypeOpenAICompat}
	hosted := config.Provider{Type: config.TypeAnthropic}
	with := func(p config.Provider, n int) config.Provider { p.Options.MaxConcurrent = n; return p }
	for name, c := range map[string]struct {
		p    config.Provider
		want int
	}{
		"local default is 2":      {local, 2},
		"hosted default is none":  {hosted, 0},
		"local set to 1":          {with(local, 1), 1},
		"local unlimited":         {with(local, -1), 0},
		"hosted can be limited":   {with(hosted, 3), 3},
		"hosted negative is none": {with(hosted, -5), 0},
	} {
		if got := ConcurrencyLimit(c.p); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	if NewLimiter(0) != nil {
		t.Fatal("no limit, no limiter")
	}
	var none *Limiter
	if none.Limit() != 0 || none.Queued() != 0 || none.InFlight() != 0 {
		t.Fatal("a nil limiter reads as empty")
	}
}

func TestLimiterQueuesAndHonoursCancel(t *testing.T) {
	l := NewLimiter(1)
	if err := l.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if l.InFlight() != 1 || l.Limit() != 1 {
		t.Fatalf("in flight %d, limit %d", l.InFlight(), l.Limit())
	}

	got := make(chan error, 1)
	go func() { got <- l.Acquire(context.Background()) }()
	deadline := time.Now().Add(2 * time.Second)
	for l.Queued() != 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if l.Queued() != 1 {
		t.Fatal("the second request should be queued")
	}
	l.release()
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	if l.Queued() != 0 {
		t.Fatalf("queued = %d after it got in", l.Queued())
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if err := l.Acquire(ctx); err != context.Canceled {
		t.Fatalf("a cancelled wait should say so, got %v", err)
	}
	if l.Queued() != 0 || l.InFlight() != 1 {
		t.Fatalf("a cancelled wait leaves nothing behind: queued %d, in flight %d", l.Queued(), l.InFlight())
	}
}

// The server must never see more requests than the limit, however many the
// client starts, and a streamed reply holds its slot until the stream is read
// to the end and closed.
func TestLimitedClientNeverExceedsTheLimit(t *testing.T) {
	var now, peak atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := now.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		w.(http.Flusher).Flush()
		time.Sleep(60 * time.Millisecond)
		io.WriteString(w, "body")
		now.Add(-1)
	}))
	defer srv.Close()

	c := limitedClient{lim: NewLimiter(2), inner: http.DefaultClient}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
			resp, err := c.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			resp.Body.Close() // closing twice must not free two slots
			if string(data) != "body" {
				t.Errorf("body = %q", data)
			}
		}()
	}
	wg.Wait()
	if peak.Load() != 2 {
		t.Fatalf("the server saw up to %d at once, want exactly 2", peak.Load())
	}
	if c.lim.InFlight() != 0 {
		t.Fatalf("slots leaked: %d", c.lim.InFlight())
	}
}

func TestLimitedClientFreesTheSlotWhenTheRequestFails(t *testing.T) {
	c := limitedClient{lim: NewLimiter(1), inner: http.DefaultClient}
	for i := 0; i < 3; i++ {
		req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:1/", nil) // nothing listens
		if _, err := c.Do(req); err == nil {
			t.Fatal("expected a connection error")
		}
	}
	if c.lim.InFlight() != 0 {
		t.Fatal("a failed request must not keep its slot")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequestWithContext(cancelled, http.MethodGet, "http://127.0.0.1:1/", nil)
	if _, err := c.Do(req); err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("err = %v", err)
	}
}
