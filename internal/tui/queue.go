package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const (
	scrollLines   = 3 // lines moved by shift+up and shift+down
	wheelLines    = 3 // lines moved per mouse wheel notch
	maxQueueShown = 3 // queued messages listed above the input before "+N more"
)

// steeredMsg says the engine gave n queued messages to the model.
type steeredMsg int

// queueInput handles enter while yolo is working. A message typed during a
// turn is delivered to the model at the next step boundary; if the turn ends
// first, it is sent next. Anything else that is busy (a consult, compaction),
// and commands, stay in the box.
func (m *Model) queueInput(text string) tea.Cmd {
	if !m.running || strings.HasPrefix(text, "/") {
		return nil
	}
	if len(m.images.referenced(text)) > 0 {
		m.notice("images can be sent once yolo is idle. Your message is still in the box.")
		return nil
	}
	e := m.pastes.entryFor(text)
	m.history.add(e)
	m.steer.Push(m.pastes.expand(text))
	m.steerQ = append(m.steerQ, e)
	m.pastes.forget()
	m.input.Reset()
	m.relayout()
	return nil
}

// deliverQueued moves the first n queued messages into the transcript: the
// model has them now.
func (m *Model) deliverQueued(n int) {
	n = min(n, len(m.steerQ))
	for _, e := range m.steerQ[:n] {
		m.blocks = append(m.blocks, block{kind: blockUser, text: e.text})
	}
	m.steerQ = m.steerQ[n:]
	m.relayout()
	m.dirty = true
}

// leftoverQueue deals with messages the model never got because the turn ended
// first: after a normal end they are sent together as the next message; after
// a cancel or an error they go back to the box, so nothing typed is lost.
func (m *Model) leftoverQueue(turnErr error) tea.Cmd {
	if len(m.steerQ) == 0 {
		return nil
	}
	m.steer.Take()
	left := m.steerQ
	m.steerQ = nil
	m.relayout()

	if turnErr != nil {
		m.restoreToBox(left)
		return nil
	}
	shown := make([]string, len(left))
	full := make([]string, len(left))
	for i, e := range left {
		shown[i], full[i] = e.text, e.expanded()
	}
	m.blocks = append(m.blocks, block{kind: blockUser, text: strings.Join(shown, "\n\n")})
	m.refresh()
	return m.startTurn(strings.Join(full, "\n\n"), nil)
}

// restoreToBox puts queued messages back in the prompt box, ahead of whatever
// was typed since.
func (m *Model) restoreToBox(left []histEntry) {
	parts := make([]string, 0, len(left)+1)
	for _, e := range left {
		parts = append(parts, m.pastes.restore(e))
	}
	if typed := strings.TrimSpace(m.input.Value()); typed != "" {
		parts = append(parts, typed)
	}
	m.input.SetValue(strings.Join(parts, "\n"))
	m.notice(fmt.Sprintf("%d queued %s went back to the prompt box", len(left), plural(len(left), "message", "messages")))
}

func (m *Model) queueRows() int {
	n := len(m.steerQ)
	if n > maxQueueShown {
		return maxQueueShown + 1
	}
	return n
}

// queueLines lists the messages waiting for the model, above the input.
func (m *Model) queueLines(width int) []string {
	if len(m.steerQ) == 0 {
		return nil
	}
	onPanel := func(c interface{ RGBA() (r, g, b, a uint32) }) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(c).Background(colPanel)
	}
	var lines []string
	for i, e := range m.steerQ {
		if i == maxQueueShown {
			lines = append(lines, onPanel(colDim).Render(fmt.Sprintf("  +%d more queued", len(m.steerQ)-maxQueueShown)))
			break
		}
		first, _, _ := strings.Cut(strings.TrimSpace(e.text), "\n")
		lines = append(lines, onPanel(colDim).Render("queued ")+onPanel(colText).Render(truncateRunes(first, max(width-14, 10))))
	}
	return lines
}

// expanded is the entry's text with each paste placeholder replaced by its text.
func (e histEntry) expanded() string {
	p := pastes{items: e.pastes}
	return p.expand(e.text)
}
