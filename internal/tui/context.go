package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/undeadops/yolo/internal/engine"
)

func (m *Model) contextCommand() {
	rep, err := m.eng.ContextReport(m.sessionID, m.modelRef)
	if err != nil {
		m.notice("could not read the session: " + err.Error())
		return
	}
	m.notice(formatContextReport(rep))
}

func formatContextReport(r engine.ContextReport) string {
	var b strings.Builder
	total := r.Total()
	if r.Window > 0 {
		fmt.Fprintf(&b, "context: about %s of %s (%d%%); prune at %d%%, summarize at %d%%\n",
			formatTokens(total), formatTokens(r.Window), total*100/r.Window, r.PruneAtPercent, r.CompactAtPct)
	} else {
		fmt.Fprintf(&b, "context: about %s (window unknown)\n", formatTokens(total))
	}
	basis := "estimate"
	if r.OverheadMeasured {
		basis = "measured"
	}
	fmt.Fprintf(&b, "  system + tools   %s (%s)\n", formatTokens(r.Overhead), basis)
	if r.Summary > 0 {
		fmt.Fprintf(&b, "  summary          %s\n", formatTokens(r.Summary))
	}
	fmt.Fprintf(&b, "  messages         %s (%d)\n", formatTokens(r.Messages), r.MessageCount)
	fmt.Fprintf(&b, "    tool results   %s whole, %d pruned\n", formatTokens(r.ToolResults), r.PrunedResults)
	if r.ProviderCount > 0 {
		fmt.Fprintf(&b, "  provider count   %s at the last request\n", formatTokens(r.ProviderCount))
	}
	if r.HasUsage {
		fmt.Fprintf(&b, "  last request     %s cache read, %s cache write, %s uncached\n",
			formatTokens(r.CacheRead), formatTokens(r.CacheWrite), formatTokens(r.Uncached))
	}
	if r.CacheCold {
		fmt.Fprintf(&b, "  prompt cache     likely expired (idle %s)\n", r.SinceLastTurn.Round(time.Minute))
	}
	return strings.TrimRight(b.String(), "\n")
}
