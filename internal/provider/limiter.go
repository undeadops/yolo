package provider

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/undeadops/yolo/internal/config"
)

// defaultLocalConcurrency is how many requests a local server is sent at once
// when the config does not say. Local servers like oMLX run requests one after
// another anyway, and each extra one slows the others and takes memory.
const defaultLocalConcurrency = 2

// ConcurrencyLimit is how many requests may be in flight to a provider at
// once, or 0 for no limit: the configured maxConcurrent (negative means none),
// else a small default for OpenAI-compatible (local) servers.
func ConcurrencyLimit(p config.Provider) int {
	switch n := p.Options.MaxConcurrent; {
	case n > 0:
		return n
	case n < 0:
		return 0
	case p.Type == config.TypeOpenAICompat:
		return defaultLocalConcurrency
	}
	return 0
}

// Limiter lets a fixed number of requests run at once; the rest wait their turn.
type Limiter struct {
	slots  chan struct{}
	queued atomic.Int32
}

// NewLimiter returns a limiter for n requests at a time, or nil when n is 0.
func NewLimiter(n int) *Limiter {
	if n <= 0 {
		return nil
	}
	return &Limiter{slots: make(chan struct{}, n)}
}

// Acquire waits for a free slot, or for ctx to end.
func (l *Limiter) Acquire(ctx context.Context) error {
	select {
	case l.slots <- struct{}{}:
		return nil
	default:
	}
	l.queued.Add(1)
	defer l.queued.Add(-1)
	select {
	case l.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *Limiter) release() { <-l.slots }

// Limit, InFlight and Queued describe the limiter for a status message. They
// are safe on a nil limiter.
func (l *Limiter) Limit() int {
	if l == nil {
		return 0
	}
	return cap(l.slots)
}

func (l *Limiter) InFlight() int {
	if l == nil {
		return 0
	}
	return len(l.slots)
}

func (l *Limiter) Queued() int {
	if l == nil {
		return 0
	}
	return int(l.queued.Load())
}

// limitedClient is an HTTP client whose requests hold a slot from the moment
// they are sent until the response body is closed, which for a streamed reply
// is the end of the stream.
type limitedClient struct {
	lim   *Limiter
	inner *http.Client
}

func (c limitedClient) Do(req *http.Request) (*http.Response, error) {
	if err := c.lim.Acquire(req.Context()); err != nil {
		return nil, err
	}
	resp, err := c.inner.Do(req)
	if err != nil {
		c.lim.release()
		return nil, err
	}
	resp.Body = &releasingBody{ReadCloser: resp.Body, release: c.lim.release}
	return resp, nil
}

type releasingBody struct {
	io.ReadCloser
	once    sync.Once
	release func()
}

func (b *releasingBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.release)
	return err
}
