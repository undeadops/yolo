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
	rep := m.paneRep
	rep.Window = m.contextWindow() // learned from the server after the report was cached
	return rep
}

// paneView draws the pane as height rows, each paneWidth columns wide.
func (m *Model) paneView(height int) string {
	inner := paneWidth - 2
	lines, _, _ := m.paneContent(inner)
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

// paneContent returns the pane's lines, and where the clickable changed-file
// rows start and how many there are, so a click can be matched to a file.
func (m *Model) paneContent(inner int) (lines []string, changesStart, changesShown int) {
	lines = append(lines, m.contextSection(inner)...)
	add := func(section []string) {
		if len(section) > 0 {
			lines = append(lines, "")
			lines = append(lines, section...)
		}
	}
	add(m.lspSection(inner))
	add(m.mcpSection(inner))
	section, shown := m.changesSection(inner)
	if shown > 0 {
		changesStart = len(lines) + 2 // after the blank line and the heading
	}
	add(section)
	return lines, changesStart, shown
}

// paneClick opens the diff of the changed file under a click in the pane.
func (m *Model) paneClick(y int) {
	_, start, shown := m.paneContent(paneWidth - 2)
	if i := y - start; shown > 0 && i >= 0 && i < shown {
		m.showDiffs(m.changedFiles()[i : i+1])
	}
}

// maxPaneChanges caps the changed files listed in the pane.
const maxPaneChanges = 8

// changesSection lists changed files, each a click target, and how many of
// them it shows.
func (m *Model) changesSection(width int) ([]string, int) {
	files := m.changedFiles()
	if len(files) == 0 {
		return nil, 0
	}
	out := []string{boldStyle.Render("Changes") + dimStyle.Render(" · click or /diff")}
	shown := min(len(files), maxPaneChanges)
	for i, f := range files[:shown] {
		kind := "M"
		if f.added {
			kind = "A"
		}
		stats := fmt.Sprintf(" +%d -%d", f.plus, f.minus)
		name := truncateLeft(f.path, width-len(stats)-5)
		out = append(out, dimStyle.Render(fmt.Sprintf("%d %s ", i+1, kind))+name+
			lipgloss.NewStyle().Foreground(colGood).Render(fmt.Sprintf(" +%d", f.plus))+
			lipgloss.NewStyle().Foreground(colError).Render(fmt.Sprintf(" -%d", f.minus)))
	}
	if len(files) > shown {
		out = append(out, dimStyle.Render(fmt.Sprintf("  … %d more (/diff)", len(files)-shown)))
	}
	return out, shown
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
	out := []string{boldStyle.Render("MCP") + dimStyle.Render(" · /mcp on|off")}
	for _, s := range servers {
		dot, detail := dimStyle.Render("○"), dimStyle.Render(s.State)
		switch s.State {
		case mcp.StateConnected:
			dot = lipgloss.NewStyle().Foreground(colAccent).Render("●")
			detail = dimStyle.Render(fmt.Sprintf("%d tools ~%s", s.Tools, formatTokens(s.ToolTokens)))
		case mcp.StateDisabled:
			detail = dimStyle.Render("off")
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
