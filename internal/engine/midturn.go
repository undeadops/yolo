package engine

import (
	"context"
	"fmt"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/local"
	"github.com/undeadops/yolo/internal/session"
)

// midTurn summarizes the older part of a request inside a running turn, when
// tool results make it outgrow the window between two steps. It first stubs
// old tool results, and summarizes only if that is not enough. It changes only
// what is sent: the turn's messages are saved in full when it ends, and the
// next turn's own compaction folds them into a stored summary.
//
// Once a part is folded, every later step folds the same part the same way, so
// the start of the request stays put for prefix caches until it folds again.
type midTurn struct {
	window     int
	atPercent  int
	pruneAt    int // percent of the window; 0 turns pruning off
	keepWhole  int // newest tool results never pruned
	keepTokens int
	historyLen int // messages loaded before this turn's prompt
	summarize  func(ctx context.Context, prior string, old []session.Row) (string, error)
	notice     func(string)

	overhead     int  // what the provider counted beyond our estimate of the messages (system prompt, tool schemas); 0 until measured
	lastEstimate int  // our estimate of the messages in the last request sent
	pruneTold    bool // the pruning notice has been shown this turn

	pruneIdx int    // tool results in messages up to this index are stubbed; 0 if none
	summary  string // what is folded so far; "" until the first fold
	cut      int    // index in the step's messages where the kept tail begins
	foldedAt int    // len(opts.Steps) when the request last shrank
	gaveUp   bool   // a summary failed; stop trying for the rest of the turn
	folds    int
}

// minPruneGainDiv sets the least a prune must free, as a fraction of the
// window (1/50). A prune that frees less is skipped: it would only move the
// stubbed prefix, and the request would still be over the limit next step.
const minPruneGainDiv = 50

func (m *midTurn) prepare(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
	m.calibrate(opts)
	msgs := opts.Messages
	offset := 0
	if len(msgs) > 0 && msgs[0].Role == fantasy.MessageRoleSystem {
		offset = 1
	}
	promptIdx := offset + m.historyLen
	if promptIdx >= len(msgs) || msgs[promptIdx].Role != fantasy.MessageRoleUser {
		return ctx, fantasy.PrepareStepResult{Messages: msgs}, nil
	}
	pruned := m.pruned(msgs)
	view := m.view(pruned, offset, promptIdx)
	if m.pruneAt > 0 && m.overLimit(view, opts, m.pruneAt) {
		if mark := pruneMessageMark(msgs, m.keepWhole); mark > m.pruneIdx {
			prev := m.pruneIdx
			m.pruneIdx = mark
			pruned = m.pruned(msgs)
			next := m.view(pruned, offset, promptIdx)
			if local.EstimateTokens(view)-local.EstimateTokens(next) < m.window/minPruneGainDiv {
				m.pruneIdx = prev
				pruned = m.pruned(msgs)
			} else {
				view, m.foldedAt = next, len(opts.Steps)
				m.noticePrune(view)
			}
		}
	}
	if m.gaveUp || !m.overLimit(view, opts, m.atPercent) {
		return m.send(ctx, view)
	}
	cut := m.chooseCut(pruned, promptIdx)
	if cut <= 0 {
		return m.send(ctx, view)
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
		return m.send(ctx, view)
	}
	m.summary, m.cut, m.foldedAt = summary, cut, len(opts.Steps)
	m.folds++
	view = m.view(pruned, offset, promptIdx)
	m.notice(fmt.Sprintf("context was filling up: summarized %d messages mid-turn; about %d tokens now", len(old), local.EstimateTokens(view)+m.fixedOverhead()))
	return m.send(ctx, view)
}

// send returns view as the step's messages, remembering its size so the next
// step can compare it with what the provider counted.
func (m *midTurn) send(ctx context.Context, view []fantasy.Message) (context.Context, fantasy.PrepareStepResult, error) {
	m.lastEstimate = local.EstimateTokens(view)
	return ctx, fantasy.PrepareStepResult{Messages: view}, nil
}

// calibrate learns how much of a request our estimate misses (the system
// prompt and tool schemas) from the provider's count for the previous step.
func (m *midTurn) calibrate(opts fantasy.PrepareStepFunctionOptions) {
	n := len(opts.Steps)
	if n == 0 || m.lastEstimate == 0 {
		return
	}
	u := opts.Steps[n-1].Usage
	counted := int(u.InputTokens + u.CacheReadTokens + u.CacheCreationTokens)
	if gap := counted - m.lastEstimate; gap > 0 {
		m.overhead = gap
	}
}

func (m *midTurn) fixedOverhead() int {
	if m.overhead > 0 {
		return m.overhead
	}
	return requestOverhead
}

// noticePrune tells the user once per turn; later prunes in the same turn are
// routine.
func (m *midTurn) noticePrune(view []fantasy.Message) {
	if m.pruneTold {
		return
	}
	m.pruneTold = true
	m.notice(fmt.Sprintf("context was filling up: pruned old tool results mid-turn; about %d tokens now", local.EstimateTokens(view)+m.fixedOverhead()))
}

// pruned returns the step's messages with old tool results stubbed.
func (m *midTurn) pruned(msgs []fantasy.Message) []fantasy.Message {
	if m.pruneIdx <= 0 {
		return msgs
	}
	out := append([]fantasy.Message(nil), msgs...)
	for i := 0; i <= m.pruneIdx && i < len(out); i++ {
		out[i] = stubToolResults(out[i])
	}
	return out
}

// pruneMessageMark returns the index of the newest message that may be
// stubbed while the newest keep tool results stay whole; 0 if none.
func pruneMessageMark(msgs []fantasy.Message, keep int) int {
	seen := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if !hasToolResult(msgs[i]) {
			continue
		}
		if seen++; seen > keep {
			return i
		}
	}
	return 0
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

func (m *midTurn) overLimit(view []fantasy.Message, opts fantasy.PrepareStepFunctionOptions, percent int) bool {
	used := local.EstimateTokens(view) + m.fixedOverhead()
	if n := len(opts.Steps); n > m.foldedAt && n > 0 {
		u := opts.Steps[n-1].Usage
		used = max(used, int(u.InputTokens+u.CacheReadTokens+u.CacheCreationTokens+u.OutputTokens))
	}
	return used*100 > m.window*percent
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
	pruneAt, keepWhole := e.Config.Compact.PruneSettings()
	if e.Config.Compact.NoPrune {
		pruneAt = 0
	}
	return &midTurn{
		window: window, atPercent: at, pruneAt: pruneAt, keepWhole: keepWhole, keepTokens: window * keep / 100, historyLen: historyLen,
		summarize: func(ctx context.Context, prior string, old []session.Row) (string, error) {
			return e.summarize(ctx, model, prior, old, window)
		},
		notice: func(text string) { notify(ev, text) },
	}
}
