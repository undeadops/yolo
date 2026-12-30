package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/undeadops/yolo/internal/config"
)

const (
	inputRows  = 2
	promptRows = inputRows + 3 // top pad, info line, bottom pad
	statusRows = 1
	tickEvery  = 100 * time.Millisecond
)

type tickMsg struct{}

// waitHintMsg is the server's explanation for a slow wait.
type waitHintMsg string

// waitMsg says whether the model has been asked and not yet answered.
type waitMsg bool

const (
	waitNotice = 3 * time.Second  // before the status line says it is waiting
	waitLoad   = 10 * time.Second // before it suggests the model is still loading
)

func tick() tea.Cmd {
	return func() tea.Msg {
		time.Sleep(tickEvery)
		return tickMsg{}
	}
}

func (m *Model) resize(w, h int) {
	m.width, m.height, m.ready = w, h, true
	m.input.SetWidth(max(m.width-4, 10))
	m.vp.SetWidth(m.mainWidth())
	m.relayout()
	m.refresh()
}

// relayout fits the transcript to what is left once the prompt box (which grows
// with queued messages) and the status line have their rows.
func (m *Model) relayout() {
	atBottom := m.vp.AtBottom()
	m.vp.SetHeight(max(m.height-promptRows-m.queueRows()-statusRows, 3))
	if atBottom {
		m.vp.GotoBottom()
	}
}

func (m *Model) refresh() {
	if !m.ready {
		return
	}
	m.dirty = false
	atBottom := m.vp.AtBottom()
	content := render(m.blocks, renderOpts{
		width: m.mainWidth(), showTools: m.showTools, busy: m.busy(), md: &m.md,
	})
	m.vp.SetContent(content)
	m.plain = strings.Split(ansi.Strip(content), "\n")
	if atBottom {
		m.vp.GotoBottom()
	}
}

func (m *Model) View() tea.View {
	if !m.ready {
		return tea.NewView("starting…")
	}
	body := m.highlight(m.vp.View())
	switch {
	case m.picker != nil:
		body = m.picker.view(m.mainWidth(), m.vp.Height())
	case m.question != nil:
		body = m.question.view(m.mainWidth(), m.vp.Height())
	}
	if m.pending != nil { // the prompt sits just above the input, where it is noticed
		body = withPanel(body, m.approvalPanel(m.mainWidth(), m.vp.Height()))
	}
	if panel := m.slashPanel(m.mainWidth()); panel != "" { // just above the input, over the transcript
		body = withPanel(body, panel)
	}
	if m.paneVisible() {
		body = lipgloss.JoinHorizontal(lipgloss.Top, body, m.paneView(m.vp.Height()))
	}
	var v tea.View
	v.AltScreen = true
	// Without mouse reporting the terminal turns the wheel into arrow keys,
	// which recall input history instead of scrolling. Hold shift to select text.
	v.MouseMode = tea.MouseModeCellMotion
	v.SetContent(lipgloss.JoinVertical(lipgloss.Left, body, m.promptBox(m.width), m.statusLine(m.width)))
	return v
}

// modelParts splits "provider/model" into a display name for each.
func (m *Model) modelParts() (model, providerName string) {
	id, name, err := config.ParseModelRef(m.modelRef)
	if err != nil {
		return "", ""
	}
	providerName = id
	if p, ok := m.eng.Config.Provider[id]; ok && p.Name != "" {
		providerName = p.Name
	}
	return name, providerName
}

func (m *Model) promptBox(width int) string {
	onPanel := func(c interface{ RGBA() (r, g, b, a uint32) }) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(c).Background(colPanel)
	}
	model, providerName := m.modelParts()
	info := onPanel(colAccent).Render("yolo") + onPanel(colDim).Render(" · ")
	if model == "" {
		info += onPanel(colDim).Render("no model: type /model")
	} else {
		info += onPanel(colText).Render(model) + onPanel(colDim).Render(" "+providerName)
		switch {
		case m.vision.known && m.vision.supported:
			info += onPanel(colDim).Render(" · vision")
		case m.vision.known:
			info += onPanel(colDim).Render(" · text only")
		}
	}
	rows := append([]string{""}, m.queueLines(width)...)
	return bar(strings.Join(append(rows, m.input.View(), info, ""), "\n"), width, colAccent)
}

func (m *Model) statusLine(width int) string {
	var left string
	switch {
	case m.picker != nil:
		left = dimStyle.Render("esc cancel")
	case m.question != nil:
		left = warnStyle.Render("the model is asking you a question")
	case m.pending != nil:
		left = warnStyle.Render("waiting for your answer above")
	case m.busy():
		left = m.spinner() + " " + m.busyText()
		if label := m.agentsLabel(); label != "" {
			left += dimStyle.Render("  ·  " + label)
		}
	case m.eng.RunningAgents() > 0:
		left = dimStyle.Render(m.agentsLabel()) + "  " + boldStyle.Render("esc") + " " + dimStyle.Render("stop")
	}
	if !m.vp.AtBottom() && m.picker == nil && m.question == nil && m.pending == nil {
		hint := dimStyle.Render("scrolled up  ") + boldStyle.Render("ctrl+end") + " " + dimStyle.Render("latest")
		if left != "" {
			left += "  ·  "
		}
		left += hint
	}
	if m.flash != "" {
		if left != "" {
			left += "  ·  "
		}
		left += dimStyle.Render(m.flash)
	}
	right := boldStyle.Render("/help") + " " + dimStyle.Render("commands")
	if m.eng.MCP != nil {
		if up, total := m.eng.MCP.Counts(); total > 0 {
			style := dimStyle
			if up < total {
				style = warnStyle
			}
			right = style.Render(fmt.Sprintf("MCP %d/%d", up, total)) + "  " + right
		}
	}
	if m.ctxTokens > 0 {
		used := formatTokens(m.ctxTokens)
		if pct, ok := m.contextPercent(); ok {
			used += fmt.Sprintf(" (%d%%)", pct)
		}
		right = dimStyle.Render(used) + "  " + right
	}
	gap := max(width-lipgloss.Width(left)-lipgloss.Width(right), 1)
	return left + strings.Repeat(" ", gap) + right
}

// busyText is what follows the spinner while a turn runs: the way to
// interrupt, or, once the model has been silent for a few seconds, how long
// it has been and why that can happen.
func (m *Model) busyText() string {
	interrupt := boldStyle.Render("esc") + " " + dimStyle.Render("interrupt")
	if m.waitingAt.IsZero() {
		return interrupt
	}
	waited := m.clock().Sub(m.waitingAt)
	if waited < waitNotice {
		return interrupt
	}
	text := fmt.Sprintf("waiting for the model %ds", int(waited.Seconds()))
	switch {
	case m.waitHint != "":
		text += " · " + m.waitHint
	case waited >= waitLoad:
		text += " · a local model may still be loading"
	}
	return warnStyle.Render(text) + "  " + interrupt
}

// agentsLabel says how many background sub-agents are working, or "".
func (m *Model) agentsLabel() string {
	n := m.eng.RunningAgents()
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d background %s", n, plural(n, "agent", "agents"))
}

// spinner is a row of dots with one bright dot sweeping across.
func (m *Model) spinner() string {
	const dots = 8
	var b strings.Builder
	for i := 0; i < dots; i++ {
		if i == m.frame%dots {
			b.WriteString(warnStyle.Render("•"))
		} else {
			b.WriteString(dimStyle.Render("·"))
		}
	}
	return b.String()
}

func (m *Model) contextWindow() int { return m.eng.ContextWindow(m.modelRef) }

func (m *Model) contextPercent() (int, bool) {
	window := m.contextWindow()
	if window <= 0 {
		return 0, false
	}
	return m.ctxTokens * 100 / window, true
}

// formatTokens writes 64265 as "64.3K".
func formatTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%.1fK", float64(n)/1000)
	}
	return fmt.Sprint(n)
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return s
}
