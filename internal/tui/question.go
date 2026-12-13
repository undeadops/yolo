package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/undeadops/yolo/internal/tools"
)

const typeOwnLabel = "Type my own answer…"

// questionState is a question from the model waiting for the user.
type questionState struct {
	question string
	options  []string
	cursor   int  // index into choices(); the last entry is "type my own"
	typing   bool // the user is writing a free-text answer in the prompt box
	reply    chan tools.Answer
}

func newQuestion(msg askMsg) *questionState {
	return &questionState{
		question: msg.question,
		options:  msg.options,
		typing:   len(msg.options) == 0, // nothing to pick: go straight to typing
		reply:    msg.reply,
	}
}

func (q *questionState) choices() []string {
	return append(append([]string(nil), q.options...), typeOwnLabel)
}

func (q *questionState) move(delta int) {
	n := len(q.choices())
	q.cursor = (q.cursor + delta + n) % n
}

// handleQuestionKey drives an open question. It returns true when the key was
// used, which is always while a question is open.
func (m *Model) handleQuestionKey(msg tea.KeyPressMsg) tea.Cmd {
	q := m.question
	key := msg.String()

	if q.typing {
		switch key {
		case "enter":
			if text := strings.TrimSpace(m.input.Value()); text != "" {
				m.input.Reset()
				full := m.pastes.expand(text)
				m.pastes.forget()
				m.answerQuestion(tools.Answer{Text: full})
			}
			return nil
		case "backspace":
			if m.deletePlaceholderBeforeCursor() {
				return nil
			}
		case "esc":
			if len(q.options) == 0 {
				m.input.Reset()
				m.answerQuestion(tools.Answer{Dismissed: true})
				return nil
			}
			q.typing = false
			return nil
		case "ctrl+c":
			return m.cancelTurn()
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return cmd
	}

	switch key {
	case "up", "k", "shift+tab":
		q.move(-1)
	case "down", "j", "tab":
		q.move(1)
	case "enter":
		if q.cursor == len(q.options) {
			q.typing = true
			return nil
		}
		m.answerQuestion(tools.Answer{Text: q.options[q.cursor]})
	case "esc":
		m.answerQuestion(tools.Answer{Dismissed: true})
	case "ctrl+c":
		return m.cancelTurn()
	default:
		if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
			if n := int(key[0] - '0'); n <= len(q.options) {
				m.answerQuestion(tools.Answer{Text: q.options[n-1]})
			}
		}
	}
	return nil
}

func (m *Model) cancelTurn() tea.Cmd {
	if m.busy() {
		m.interrupt()
	}
	return nil
}

// answerQuestion sends the answer and records the exchange in the transcript.
func (m *Model) answerQuestion(ans tools.Answer) {
	q := m.question
	m.question = nil
	q.reply <- ans
	reply := collapseLong(ans.Text, longUserLines)
	if ans.Dismissed {
		reply = "(skipped)"
	}
	m.blocks = append(m.blocks, block{kind: blockQuestion, text: q.question + "\n" + reply})
	m.refresh()
}

// view renders the question in place of the transcript, in exactly height lines.
func (q *questionState) view(width, height int) string {
	wrap := lipgloss.NewStyle().Width(max(width-2, 10))
	lines := []string{boldStyle.Render("Question"), ""}
	lines = append(lines, strings.Split(wrap.Render(q.question), "\n")...)
	lines = append(lines, "")
	if len(q.options) > 0 {
		for i, c := range q.choices() {
			label := c
			if i < len(q.options) {
				label = fmt.Sprintf("%d. %s", i+1, c)
			}
			label = truncateRunes("  "+label, width)
			switch {
			case q.typing:
				lines = append(lines, dimStyle.Render(label))
			case i == q.cursor:
				lines = append(lines, pickerSelected.Render(label))
			default:
				lines = append(lines, label)
			}
		}
		lines = append(lines, "")
	}
	switch {
	case q.typing && len(q.options) > 0:
		lines = append(lines, dimStyle.Render("Type your answer below, enter to send, esc to go back to the choices."))
	case q.typing:
		lines = append(lines, dimStyle.Render("Type your answer below, enter to send, esc to skip."))
	default:
		lines = append(lines, dimStyle.Render("↑/↓ or number to choose · enter to select · esc to skip"))
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	if len(lines) > height {
		lines = lines[:height]
	}
	return strings.Join(lines, "\n")
}
