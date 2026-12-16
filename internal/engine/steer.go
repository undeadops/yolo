package engine

import (
	"context"
	"strings"
	"sync"

	"charm.land/fantasy"
)

// Steering is a queue of messages typed while a turn is running. The engine
// takes them at the next step boundary of the turn (after the current tool
// results), so the model can change course without waiting for the turn to
// end. Messages it does not get to stay in the queue for the caller.
type Steering struct {
	mu   sync.Mutex
	msgs []string
}

// Push adds a message to be delivered.
func (s *Steering) Push(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, text)
}

// Take removes and returns everything queued.
func (s *Steering) Take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.msgs
	s.msgs = nil
	return out
}

// injection is a steering message placed in a turn: before step beforeStep,
// after the first at messages of the request.
type injection struct {
	beforeStep int
	at         int
	text       string
}

// steerer delivers steering messages inside a turn. A step's request is
// rebuilt from the turn's own messages each time, so an injected message is
// put back at the same place in every later step, which also keeps the start
// of the request unchanged for a server's prefix cache.
type steerer struct {
	queue *Steering
	ev    Events
	done  []injection
}

func (s *steerer) prepare(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
	if opts.StepNumber > 0 { // step 0 is the request that starts the turn
		if texts := s.queue.Take(); len(texts) > 0 {
			s.done = append(s.done, injection{beforeStep: opts.StepNumber, at: len(opts.Messages), text: strings.Join(texts, "\n\n")})
			if s.ev.Steered != nil {
				s.ev.Steered(len(texts))
			}
		}
	}
	return ctx, fantasy.PrepareStepResult{Messages: s.apply(opts.Messages)}, nil
}

// apply puts the injected messages into a step's messages.
func (s *steerer) apply(base []fantasy.Message) []fantasy.Message {
	if len(s.done) == 0 {
		return base
	}
	out := make([]fantasy.Message, 0, len(base)+len(s.done))
	prev := 0
	for _, in := range s.done {
		at := min(in.at, len(base))
		out = append(out, base[prev:at]...)
		out = append(out, fantasy.NewUserMessage(in.text))
		prev = at
	}
	return append(out, base[prev:]...)
}

// chainSteps runs step hooks in order, each seeing the messages the last left.
func chainSteps(steps ...fantasy.PrepareStepFunction) fantasy.PrepareStepFunction {
	var live []fantasy.PrepareStepFunction
	for _, f := range steps {
		if f != nil {
			live = append(live, f)
		}
	}
	switch len(live) {
	case 0:
		return nil
	case 1:
		return live[0]
	}
	return func(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
		var last fantasy.PrepareStepResult
		for _, f := range live {
			var err error
			ctx, last, err = f(ctx, opts)
			if err != nil {
				return ctx, last, err
			}
			if last.Messages != nil {
				opts.Messages = last.Messages
			}
		}
		last.Messages = opts.Messages
		return ctx, last, nil
	}
}

// stepOptions is the agent options for what happens at each step: delivering
// steering messages (when there is a queue) and cache breakpoints (for
// providers that need them).
func (e *Engine) stepOptions(providerID string, st *steerer, mid *midTurn) []fantasy.AgentOption {
	var steer fantasy.PrepareStepFunction
	if st != nil {
		steer = st.prepare
	}
	var fold fantasy.PrepareStepFunction
	if mid != nil {
		fold = mid.prepare
	}
	if step := chainSteps(steer, fold, cacheBreakpoints(e.Config.Provider[providerID].Type)); step != nil {
		return []fantasy.AgentOption{fantasy.WithPrepareStep(step)}
	}
	return nil
}
