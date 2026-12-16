package engine

import (
	"context"
	"fmt"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/local"
	"github.com/undeadops/yolo/internal/session"
)

// midTurn summarizes the older part of a request inside a running turn, when
// tool results make it outgrow the window between two steps. It changes only
// what is sent: the turn's messages are saved in full when it ends, and the
// next turn's own compaction folds them into a stored summary.
//
// Once a part is folded, every later step folds the same part the same way, so
// the start of the request stays put for prefix caches until it folds again.
type midTurn struct {
	window     int
	atPercent  int
	keepTokens int
	historyLen int // messages loaded before this turn's prompt
	summarize  func(ctx context.Context, prior string, old []session.Row) (string, error)
	notice     func(string)

	summary  string // what is folded so far; "" until the first fold
	cut      int    // index in the step's messages where the kept tail begins
	foldedAt int    // len(opts.Steps) when the last fold happened
	gaveUp   bool   // a summary failed; stop trying for the rest of the turn
	folds    int
}

func (m *midTurn) prepare(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
	msgs := opts.Messages
	offset := 0
	if len(msgs) > 0 && msgs[0].Role == fantasy.MessageRoleSystem {
		offset = 1
	}
	promptIdx := offset + m.historyLen
	if promptIdx >= len(msgs) || msgs[promptIdx].Role != fantasy.MessageRoleUser {
		return ctx, fantasy.PrepareStepResult{Messages: msgs}, nil
	}
	view := m.view(msgs, offset, promptIdx)
	if m.gaveUp || !m.overLimit(view, opts) {
		return ctx, fantasy.PrepareStepResult{Messages: view}, nil
	}
	cut := m.chooseCut(msgs, promptIdx)
	if cut <= 0 {
		return ctx, fantasy.PrepareStepResult{Messages: view}, nil
	}
	from := offset
	if m.summary != "" {
		from = m.cut
	}
	old := rowsFrom(msgs, from, cut, promptIdx)
	summary, err := m.summarize(ctx, m.summary, old)
	if err != nil {
		m.gaveUp = true
		m.notice("could not summarize mid-turn (" + firstLine(err.Error()) + "); continuing without")
		return ctx, fantasy.PrepareStepResult{Messages: view}, nil
	}
	m.summary, m.cut, m.foldedAt = summary, cut, len(opts.Steps)
	m.folds++
	view = m.view(msgs, offset, promptIdx)
	m.notice(fmt.Sprintf("context was filling up: summarized %d messages mid-turn; about %d tokens now", len(old), local.EstimateTokens(view)+requestOverhead))
	return ctx, fantasy.PrepareStepResult{Messages: view}, nil
}

// view is what the model is sent: the system prompt, the summary standing in
// for everything folded, the turn's prompt, then the messages after the cut.
func (m *midTurn) view(msgs []fantasy.Message, offset, promptIdx int) []fantasy.Message {
	if m.summary == "" {
		return msgs
	}
	out := append([]fantasy.Message(nil), msgs[:offset]...)
	out = append(out, summaryExchange(m.summary)...)
	out = append(out, msgs[promptIdx])
	return append(out, msgs[m.cut:]...)
}

func (m *midTurn) overLimit(view []fantasy.Message, opts fantasy.PrepareStepFunctionOptions) bool {
	used := local.EstimateTokens(view) + requestOverhead
	if n := len(opts.Steps); n > m.foldedAt && n > 0 {
		u := opts.Steps[n-1].Usage
		used = max(used, int(u.InputTokens+u.CacheReadTokens+u.CacheCreationTokens+u.OutputTokens))
	}
	return used*100 > m.window*m.atPercent
}

// chooseCut picks where the kept tail begins: the start of the oldest
// assistant message after the prompt such that it and everything after fit in
// keepTokens. Assistant messages are cut points because each begins a
// tool call whose results follow it. 0 means no usable point yet.
func (m *midTurn) chooseCut(msgs []fantasy.Message, promptIdx int) int {
	floor := max(promptIdx+2, m.cut+1) // fold at least one message beyond what is folded
	best := 0
	for i := len(msgs) - 1; i >= floor; i-- {
		if msgs[i].Role != fantasy.MessageRoleAssistant {
			continue
		}
		if local.EstimateTokens(msgs[i:]) > m.keepTokens && best != 0 {
			break
		}
		best = i
	}
	return best
}

func rowsFrom(msgs []fantasy.Message, from, to, promptIdx int) []session.Row {
	var rows []session.Row
	for i := from; i < to; i++ {
		if i == promptIdx {
			continue
		}
		rows = append(rows, session.Row{Message: msgs[i]})
	}
	return rows
}

func summaryExchange(summary string) []fantasy.Message {
	return []fantasy.Message{
		fantasy.NewUserMessage(fmt.Sprintf(summaryFraming, summary)),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.TextPart{Text: "Understood. I have the summary of our earlier work and will continue from it."},
		}},
	}
}

// newMidTurn returns the step hook state for a turn, or nil when compaction is
// off or the window is unknown.
func (e *Engine) newMidTurn(model fantasy.LanguageModel, window, historyLen int, ev Events) *midTurn {
	if window <= 0 || e.Config.Compact.Disabled {
		return nil
	}
	at, keep := e.Config.Compact.Thresholds()
	return &midTurn{
		window: window, atPercent: at, keepTokens: window * keep / 100, historyLen: historyLen,
		summarize: func(ctx context.Context, prior string, old []session.Row) (string, error) {
			return e.summarize(ctx, model, prior, old, window)
		},
		notice: func(text string) { notify(ev, text) },
	}
}
