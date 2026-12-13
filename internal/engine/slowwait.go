package engine

import (
	"context"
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

// loadHint asks the model's server why it is slow. It is "" for servers that
// cannot say, which is most of them.
func (e *Engine) loadHint(ctx context.Context, modelRef string) string {
	providerID, modelID, err := config.ParseModelRef(modelRef)
	if err != nil {
		return ""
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
