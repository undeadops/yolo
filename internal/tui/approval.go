package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/undeadops/yolo/internal/mcp"
)

const (
	maxDetailLineRunes = 400
	panelChrome        = 4 // title, blank line, key hints, and a spare line
)

// onPanel styles text with a foreground colour on the panel background, so the
// colour survives inside a panel without punching holes in its backdrop.
func onPanel(c interface{ RGBA() (r, g, b, a uint32) }) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(c).Background(colPanel)
}

// approvalTitle names what is asking: an MCP tool as "server › tool", anything
// else by its action name.
func approvalTitle(action string) string {
	if server := mcp.ServerOfAction(action); server != "" {
		return server + " › " + strings.TrimPrefix(action, "mcp:"+server+":")
	}
	return action
}

// approvalBody lays out the details of a request for reading: at most
// maxLines lines, each cut to a sensible length, with a note for what was left
// out. Diff lines of an edit are coloured.
func approvalBody(action, detail string, maxLines int) string {
	lines := strings.Split(strings.TrimRight(detail, "\n"), "\n")
	extra := 0
	if maxLines > 0 && len(lines) > maxLines {
		extra = len(lines) - maxLines
		lines = lines[:maxLines]
	}
	for i, line := range lines {
		if r := []rune(line); len(r) > maxDetailLineRunes {
			line = string(r[:maxDetailLineRunes]) + "…"
		}
		switch {
		case action == "edit_file" && strings.HasPrefix(line, "-"):
			line = onPanel(colError).Render(line)
		case action == "edit_file" && strings.HasPrefix(line, "+"):
			line = onPanel(colGood).Render(line)
		}
		lines[i] = line
	}
	if extra > 0 {
		lines = append(lines, onPanel(colDim).Render(fmt.Sprintf("… +%d more lines", extra)))
	}
	return strings.Join(lines, "\n")
}

// approvalKeys lists the answers on offer.
func approvalKeys(action string) string {
	label := action
	if server := mcp.ServerOfAction(action); server != "" {
		label = strings.TrimPrefix(action, "mcp:"+server+":")
	}
	keys := onPanel(colText).Bold(true).Render("[y]") + onPanel(colDim).Render(" yes   ") +
		onPanel(colText).Bold(true).Render("[a]") + onPanel(colDim).Render(" always "+label+"   ")
	if server := mcp.ServerOfAction(action); server != "" {
		keys += onPanel(colText).Bold(true).Render("[s]") + onPanel(colDim).Render(" everything from "+server+"   ")
	}
	return keys + onPanel(colText).Bold(true).Render("[n]") + onPanel(colDim).Render(" no")
}

// approvalPanel is the prompt shown just above the input box while a tool
// waits for permission. height is the room available above the input; the
// panel never takes more, so the screen keeps its size.
func (m *Model) approvalPanel(width, height int) string {
	p := m.pending
	title := onPanel(colWarn).Bold(true).Render("Allow " + approvalTitle(p.action) + "?")
	for maxBody := max(height-panelChrome-1, 1); ; maxBody-- {
		text := strings.Join([]string{title, "", approvalBody(p.action, p.detail, maxBody), "", approvalKeys(p.action)}, "\n")
		panel := bar(text, width, colWarn)
		if lipgloss.Height(panel) <= height || maxBody <= 1 {
			return keepLastLines(panel, height)
		}
	}
}

// keepLastLines trims s to its last n lines, so the key hints at the bottom of
// a panel survive on a very small screen.
func keepLastLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}

// withPanel puts panel at the bottom of body, taking its height from the top
// of body so the total stays the same and the newest lines stay visible.
func withPanel(body, panel string) string {
	lines := strings.Split(body, "\n")
	drop := lipgloss.Height(panel)
	if drop >= len(lines) {
		return keepLastLines(panel, len(lines))
	}
	return strings.Join(lines[drop:], "\n") + "\n" + panel
}
