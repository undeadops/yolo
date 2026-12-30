package engine

import (
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/local"
)

// lastUsage is what the provider reported for a session's latest request.
type lastUsage struct {
	input, cacheRead, cacheWrite int
	at                           time.Time
}

var usageBySession sync.Map // session id -> lastUsage; lost on restart

func recordUsage(sessionID string, result *fantasy.AgentResult) {
	n := len(result.Steps)
	if sessionID == "" || n == 0 {
		return
	}
	u := result.Steps[n-1].Usage
	usageBySession.Store(sessionID, lastUsage{
		input: int(u.InputTokens), cacheRead: int(u.CacheReadTokens), cacheWrite: int(u.CacheCreationTokens), at: time.Now(),
	})
}

// ContextReport sizes what a session would send now, part by part.
type ContextReport struct {
	Window           int  // 0 if unknown
	Overhead         int  // system prompt and tool definitions
	OverheadMeasured bool // Overhead comes from the provider's count, not the fixed estimate
	Summary          int
	Messages         int
	MessageCount     int
	ToolResults      int // tokens in whole (unpruned) tool results
	PrunedResults    int // tool results replaced by stubs
	ProviderCount    int // the provider's own count at the last request; 0 if unknown
	HasUsage         bool
	CacheRead        int // tokens of the last request served from Anthropic's cache
	CacheWrite       int
	Uncached         int
	CacheCold        bool // the cache has likely expired
	SinceLastTurn    time.Duration
	PruneAtPercent   int
	CompactAtPct     int
}

// Total is the estimated size of the next request, before the new prompt.
func (r ContextReport) Total() int { return r.Overhead + r.Summary + r.Messages }

// ContextReport describes a session's context. It reads only; nothing changes.
func (e *Engine) ContextReport(sessionID, modelRef string) (ContextReport, error) {
	rep := ContextReport{Window: e.ContextWindow(modelRef), Overhead: requestOverhead}
	rep.PruneAtPercent, _ = e.Config.Compact.PruneSettings()
	rep.CompactAtPct, _ = e.Config.Compact.Thresholds()
	if sessionID == "" {
		return rep, nil
	}
	live, err := e.loadLive(sessionID)
	if err != nil {
		return rep, err
	}
	if live.summary != "" {
		rep.Summary = local.EstimateTokens([]fantasy.Message{fantasy.NewUserMessage(live.summary)})
	}
	rep.Messages = estimateRows(live.rows)
	rep.MessageCount = len(live.rows)
	rep.ProviderCount = live.lastTokens
	if gap := rep.ProviderCount - rep.Summary - rep.Messages; gap > requestOverhead {
		rep.Overhead, rep.OverheadMeasured = gap, true
	}
	for _, r := range live.rows {
		for _, part := range r.Message.Content {
			p, ok := part.(fantasy.ToolResultPart)
			if !ok {
				continue
			}
			if strings.HasPrefix(toolOutputText(p), prunedStubPrefix) {
				rep.PrunedResults++
				continue
			}
			rep.ToolResults += len(toolOutputText(p)) / 4
		}
	}
	if u, ok := usageBySession.Load(sessionID); ok {
		last := u.(lastUsage)
		rep.HasUsage = true
		rep.CacheRead, rep.CacheWrite, rep.Uncached = last.cacheRead, last.cacheWrite, last.input
	}
	if providerID, _, err := config.ParseModelRef(modelRef); err == nil {
		rep.CacheCold = e.cacheIsCold(providerID, live.updatedAt)
	}
	rep.SinceLastTurn = time.Since(live.updatedAt)
	return rep, nil
}
