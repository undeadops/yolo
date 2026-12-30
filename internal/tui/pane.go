package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/undeadops/yolo/internal/engine"
	"github.com/undeadops/yolo/internal/lsp"
	"github.com/undeadops/yolo/internal/mcp"
)

const (
	paneWidth    = 34  // columns the side pane takes, border included
	paneMinWidth = 110 // narrower terminals never show the pane
)

// paneVisible reports whether the side pane is on and the terminal is wide
// enough for it.
func (m *Model) paneVisible() bool { return m.paneOn && m.width >= paneMinWidth }

// mainWidth is the width left for the transcript and the panels over it.
func (m *Model) mainWidth() int {
	if m.paneVisible() {
		return m.width - paneWidth
	}
	return m.width
}

func (m *Model) togglePane() {
	m.paneOn = !m.paneOn
	if m.paneOn && m.width < paneMinWidth {
		m.notice(fmt.Sprintf("the pane needs a terminal at least %d columns wide (this one is %d)", paneMinWidth, m.width))
	}
	m.resize(m.width, m.height)
}

type paneKey struct {
	session string
	tokens  int
	model   string
}

// paneReport is the context report for the pane. It reads the session store,
// so it is recomputed only when the session, its size or the model changes.
func (m *Model) paneReport() engine.ContextReport {
	key := paneKey{m.sessionID, m.ctxTokens, m.modelRef}
	if m.paneCached != key {
		rep, _ := m.eng.ContextReport(m.sessionID, m.modelRef)
		m.paneRep, m.paneCached = rep, key
	}
	return m.paneRep
}

// paneView draws the pane as height rows, each paneWidth columns wide.
func (m *Model) paneView(height int) string {
	inner := paneWidth - 2
	var lines []string
	lines = append(lines, m.contextSection(inner)...)
	for _, section := range [][]string{m.lspSection(inner), m.mcpSection(inner)} {
		if len(section) > 0 {
			lines = append(lines, "")
			lines = append(lines, section...)
		}
	}

	border := dimStyle.Render("│ ")
	rows := make([]string, height)
	for i := range rows {
		line := ""
		if i < len(lines) {
			line = lines[i]
		}
		pad := max(inner-lipgloss.Width(line), 0)
		rows[i] = border + line + strings.Repeat(" ", pad)
	}
	return strings.Join(rows, "\n")
}

func (m *Model) contextSection(width int) []string {
	out := []string{boldStyle.Render("Context")}
	rep := m.paneReport()
	if m.ctxTokens <= 0 {
		return append(out, dimStyle.Render("nothing sent yet"))
	}
	if pct, ok := m.contextPercent(); ok {
		out = append(out, usageBar(pct, rep.PruneAtPercent, width)+" "+fmt.Sprintf("%d%%", pct))
		out = append(out, dimStyle.Render(formatTokens(m.ctxTokens)+" of "+formatTokens(rep.Window)))
	} else {
		out = append(out, dimStyle.Render(formatTokens(m.ctxTokens)+" (window unknown)"))
	}
	basis := ""
	if !rep.OverheadMeasured {
		basis = " est."
	}
	out = append(out,
		dimStyle.Render(fmt.Sprintf("system+tools %s%s", formatTokens(rep.Overhead), basis)),
		dimStyle.Render(fmt.Sprintf("messages     %s (%d)", formatTokens(rep.Messages), rep.MessageCount)),
		dimStyle.Render(fmt.Sprintf("tool output  %s, %d pruned", formatTokens(rep.ToolResults), rep.PrunedResults)),
	)
	if rep.Summary > 0 {
		out = append(out, dimStyle.Render("summary      "+formatTokens(rep.Summary)))
	}
	if rep.Window > 0 {
		out = append(out, dimStyle.Render(fmt.Sprintf("prune %d%% · compact %d%%", rep.PruneAtPercent, rep.CompactAtPct)))
	}
	return out
}

// usageBar draws a filled bar, tinted once usage passes the prune line.
func usageBar(pct, pruneAt, width int) string {
	barWidth := max(width-5, 4) // room for " 100%"
	filled := min(max(pct, 0), 100) * barWidth / 100
	style := lipgloss.NewStyle().Foreground(colAccent)
	if pruneAt > 0 && pct >= pruneAt {
		style = lipgloss.NewStyle().Foreground(colWarn)
	}
	return style.Render(strings.Repeat("█", filled)) + dimStyle.Render(strings.Repeat("░", barWidth-filled))
}

func (m *Model) mcpSection(width int) []string {
	if m.eng.MCP == nil {
		return nil
	}
	servers := m.eng.MCP.Status()
	if len(servers) == 0 {
		return nil
	}
	out := []string{boldStyle.Render("MCP")}
	for _, s := range servers {
		dot, detail := dimStyle.Render("○"), dimStyle.Render(s.State)
		switch s.State {
		case mcp.StateConnected:
			dot = lipgloss.NewStyle().Foreground(colAccent).Render("●")
			detail = dimStyle.Render(fmt.Sprintf("%d tools", s.Tools))
		case mcp.StateFailed:
			dot, detail = warnStyle.Render("●"), warnStyle.Render("failed")
		}
		name := lipgloss.NewStyle().MaxWidth(max(width-14, 6)).Render(s.Name)
		out = append(out, dot+" "+name+" "+detail)
	}
	return out
}

// maxPaneFiles caps the files listed under a server with errors.
const maxPaneFiles = 3

type lspStatuser interface{ Status() []lsp.Status }

func (m *Model) lspSection(width int) []string {
	src, ok := m.eng.Workspace.Diagnostics.(lspStatuser)
	if !ok {
		return nil
	}
	servers := src.Status()
	if len(servers) == 0 {
		return nil
	}
	out := []string{boldStyle.Render("LSP")}
	for _, s := range servers {
		dot, detail := dimStyle.Render("○"), dimStyle.Render("idle")
		switch s.State {
		case "ready":
			dot = lipgloss.NewStyle().Foreground(colAccent).Render("●")
			detail = dimStyle.Render("no errors")
			if s.Errors > 0 {
				detail = lipgloss.NewStyle().Foreground(colError).Render(fmt.Sprintf("%d %s", s.Errors, plural(s.Errors, "error", "errors")))
			}
		case "starting":
			dot, detail = dimStyle.Render("●"), dimStyle.Render("starting")
		case "failed":
			dot, detail = warnStyle.Render("●"), warnStyle.Render("failed")
		}
		out = append(out, dot+" "+s.Name+" "+detail)
		for i, f := range s.Files {
			if i == maxPaneFiles {
				out = append(out, dimStyle.Render(fmt.Sprintf("  … %d more", len(s.Files)-maxPaneFiles)))
				break
			}
			out = append(out, dimStyle.Render("  "+truncateLeft(f.Path, width-6)+fmt.Sprintf(" %d", f.Errors)))
		}
	}
	return out
}

// truncateLeft shortens s to at most width columns, keeping the end, which is
// the part of a path that tells files apart.
func truncateLeft(s string, width int) string {
	if width <= 1 || lipgloss.Width(s) <= width {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r))+1 > width {
		r = r[1:]
	}
	return "…" + string(r)
}
