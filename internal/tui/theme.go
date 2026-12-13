package tui

import (
	"charm.land/bubbles/v2/textarea"
	"charm.land/lipgloss/v2"
)

// Colors follow opencode's dark look, with a muted green accent instead of its
// red so the two are easy to tell apart: a raised panel for the prompt and
// user messages, an accent bar, and quiet grey for secondary text. Red is kept
// for errors.
var (
	colPanel     = lipgloss.Color("#2f3242")
	colPopout    = lipgloss.Color("#3e4159") // slightly brighter panel for slash popup
	colAccent    = lipgloss.Color("#6f9f82")
	colPopoutBar = lipgloss.Color("#e5c07b") // warm light yellow
	colError     = lipgloss.Color("#e06c75")
	colDim       = lipgloss.Color("#7f849c")
	colText      = lipgloss.Color("#d8dae5")
	colWarn      = lipgloss.Color("#e5c07b")
	colGood      = lipgloss.Color("#98c379")
)

var (
	dimStyle   = lipgloss.NewStyle().Foreground(colDim)
	boldStyle  = lipgloss.NewStyle().Bold(true).Foreground(colText)
	warnStyle  = lipgloss.NewStyle().Foreground(colWarn)
	errorStyle = lipgloss.NewStyle().Foreground(colError)
)

// bar renders text as a panel with a coloured bar down its left edge.
func bar(text string, width int, barColor interface{ RGBA() (r, g, b, a uint32) }) string {
	body := lipgloss.NewStyle().
		Background(colPanel).Foreground(colText).
		Padding(0, 1).Width(max(width-1, 1)).
		Render(text)
	mark := lipgloss.NewStyle().Foreground(barColor).Background(colPanel).Render("▌")
	lines := splitLines(body)
	for i, l := range lines {
		lines[i] = mark + l
	}
	return joinLines(lines)
}

// promptStyles paints the text area on the prompt panel so no cell falls back
// to the terminal background.
func promptStyles() textarea.Styles {
	s := textarea.DefaultStyles(true)
	panel := lipgloss.NewStyle().Background(colPanel).Foreground(colText)
	for _, st := range []*textarea.StyleState{&s.Focused, &s.Blurred} {
		st.Base = panel
		st.Text = panel
		st.CursorLine = panel
		st.EndOfBuffer = panel
		st.Prompt = panel
		st.Placeholder = lipgloss.NewStyle().Background(colPanel).Foreground(colDim)
	}
	return s
}
