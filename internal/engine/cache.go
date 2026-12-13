package engine

import (
	"context"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"

	"github.com/undeadops/yolo/internal/config"
)

// cacheBreakpoints returns a step hook that asks Anthropic to cache the
// request's prefix, or nil for providers that need no asking. Anthropic caches
// only up to marked breakpoints, so without them every turn pays full price
// for the system prompt, tools and whole conversation.
//
// It marks three places: the system prompt (which also covers the tools, sent
// before it), and the last two messages. The newest message is where this
// request's cache ends. Anthropic finds the previous request's cache by looking
// back from a breakpoint over up to 20 blocks, and what a step adds is a few
// blocks, so the cache written last time is read.
func cacheBreakpoints(providerType string) fantasy.PrepareStepFunction {
	if providerType != config.TypeAnthropic {
		return nil
	}
	return func(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
		msgs := append([]fantasy.Message(nil), opts.Messages...) // the agent keeps its own copy
		mark := func(i int) {
			msgs[i].ProviderOptions = anthropic.NewProviderCacheControlOptions(&anthropic.ProviderCacheControlOptions{
				CacheControl: anthropic.CacheControl{Type: "ephemeral"},
			})
		}
		for i := range msgs {
			if msgs[i].Role == fantasy.MessageRoleSystem {
				mark(i)
				break
			}
		}
		for i := max(len(msgs)-2, 0); i < len(msgs); i++ {
			mark(i)
		}
		return ctx, fantasy.PrepareStepResult{Messages: msgs}, nil
	}
}

// cacheOptions is the agent options that turn on caching for a provider by id.
func (e *Engine) cacheOptions(providerID string) []fantasy.AgentOption {
	if step := cacheBreakpoints(e.Config.Provider[providerID].Type); step != nil {
		return []fantasy.AgentOption{fantasy.WithPrepareStep(step)}
	}
	return nil
}
