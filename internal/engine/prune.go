package engine

import (
	"fmt"
	"strings"
	"time"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/session"
)

// anthropicCacheTTL is how long Anthropic keeps a cached prefix without a new
// request reading it.
const anthropicCacheTTL = 5 * time.Minute

// coldCachePruneDivisor lowers the prune threshold when the prompt cache has
// expired: the whole prompt is rewritten anyway, so shrinking it costs nothing.
const coldCachePruneDivisor = 2

// pruneLive stubs tool results in rows up to and including throughID.
// The watermark is stored, not recomputed, so the request stays the same from
// turn to turn and prefix caches keep hitting.
func pruneLive(rows []session.Row, throughID int64) []session.Row {
	if throughID <= 0 {
		return rows
	}
	out := make([]session.Row, len(rows))
	copy(out, rows)
	for i, r := range out {
		if r.ID > throughID {
			break
		}
		out[i].Message = stubToolResults(r.Message)
	}
	return out
}

func stubToolResults(m fantasy.Message) fantasy.Message {
	var content []fantasy.MessagePart
	for i, part := range m.Content {
		p, ok := part.(fantasy.ToolResultPart)
		if !ok || strings.HasPrefix(toolOutputText(p), prunedStubPrefix) {
			continue
		}
		if content == nil {
			content = append([]fantasy.MessagePart(nil), m.Content...)
		}
		p.Output = fantasy.ToolResultOutputContentText{Text: prunedStub(p)}
		content[i] = p
	}
	if content != nil {
		m.Content = content
	}
	return m
}

const prunedStubPrefix = "[tool result pruned to save context"

func prunedStub(p fantasy.ToolResultPart) string {
	return fmt.Sprintf("%s: %d bytes]", prunedStubPrefix, len(toolOutputText(p)))
}

// pruneWatermark returns the id of the newest row that may be stubbed while the
// newest keepResults tool results stay whole, or 0 if there is nothing older
// than those to prune.
func pruneWatermark(rows []session.Row, keepResults int) int64 {
	seen := 0
	for i := len(rows) - 1; i >= 0; i-- {
		if !hasToolResult(rows[i].Message) {
			continue
		}
		seen++
		if seen > keepResults {
			return rows[i].ID
		}
	}
	return 0
}

func hasToolResult(m fantasy.Message) bool {
	for _, part := range m.Content {
		if _, ok := part.(fantasy.ToolResultPart); ok {
			return true
		}
	}
	return false
}

// cacheIsCold reports whether the model's prompt cache has likely expired
// since the session's last request. Only Anthropic's cache has a known
// lifetime; for local servers this is always false.
func (e *Engine) cacheIsCold(providerID string, last time.Time) bool {
	if e.Config.Provider[providerID].Type != config.TypeAnthropic || last.IsZero() {
		return false
	}
	return time.Since(last) > anthropicCacheTTL
}

// pruneIfFull replaces old tool results with stubs once the conversation
// passes the prune threshold (half of it when the cache is cold), then returns
// the history to send. It does nothing without a known window.
func (e *Engine) pruneIfFull(sessionID, providerID, prompt string, live liveHistory, window int) liveHistory {
	if sessionID == "" || window <= 0 || e.Config.Compact.NoPrune || e.Config.Compact.Disabled {
		return live
	}
	at, keep := e.Config.Compact.PruneSettings()
	if e.cacheIsCold(providerID, live.updatedAt) {
		at /= coldCachePruneDivisor
	}
	if live.used(prompt)*100 <= window*at {
		return live
	}
	mark := pruneWatermark(live.rows, keep)
	if mark <= live.prunedThrough {
		return live
	}
	if err := e.Store.SetPrunedThrough(sessionID, mark); err != nil {
		return live
	}
	fresh, err := e.loadLive(sessionID)
	if err != nil {
		return live
	}
	fresh.lastTokens = 0 // the provider's count was for the unpruned history
	return fresh
}
