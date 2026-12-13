package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/provider"
)

// slowWait is how long a request may go unanswered before the engine looks
// for an explanation.
var slowWait = 3 * time.Second

// slowWatch delivers compute's answer once if a wait lasts slowWait. Nothing is
// delivered after stop, even if compute was already running. It can be started
// again for the next wait.
type slowWatch struct {
	mu      sync.Mutex
	compute func() string
	deliver func(string) // called with the lock held, so stop waits for it
	timer   *time.Timer
	active  bool
}

func newSlowWait(compute func() string, deliver func(string)) *slowWatch {
	return &slowWatch{compute: compute, deliver: deliver}
}

func (s *slowWatch) start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelLocked()
	s.active = true
	s.timer = time.AfterFunc(slowWait, func() {
		hint := s.compute() // may take a moment; the wait may end meanwhile
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.active {
			s.active = false // once per wait
			s.deliver(hint)
		}
	})
}

func (s *slowWatch) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelLocked()
}

func (s *slowWatch) cancelLocked() {
	s.active = false
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
}

// limiter returns the limit on concurrent requests to a provider, shared by
// everything that talks to it: the main turn, sub-agents, consults. It is nil
// when the provider is not limited.
func (e *Engine) limiter(providerID string) *provider.Limiter {
	e.limitMu.Lock()
	defer e.limitMu.Unlock()
	if lim, ok := e.limiters[providerID]; ok {
		return lim
	}
	if e.limiters == nil {
		e.limiters = map[string]*provider.Limiter{}
	}
	lim := provider.NewLimiter(provider.ConcurrencyLimit(e.Config.Provider[providerID]))
	e.limiters[providerID] = lim
	return lim
}

// loadHint explains a slow first answer: the request is queued behind others,
// or (for servers that can say, like oMLX) the model is loading. It is "" when
// nothing can be said.
func (e *Engine) loadHint(ctx context.Context, modelRef string) string {
	providerID, modelID, err := config.ParseModelRef(modelRef)
	if err != nil {
		return ""
	}
	if lim := e.limiter(providerID); lim.Queued() > 0 {
		return fmt.Sprintf("queued: this server takes %d requests at a time and %d are running", lim.Limit(), lim.InFlight())
	}
	p, ok := e.Config.Provider[providerID]
	if !ok || p.Type != config.TypeOpenAICompat {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	info, err := provider.LoadStatus(ctx, p, modelID)
	if err != nil {
		return ""
	}
	return info.Hint(modelID)
}
