package tui

import (
	"fmt"

	tea "charm.land/bubbletea/v2"
)

// agentDoneMsg says a background sub-agent finished.
type agentDoneMsg struct{}

// interrupt stops what is running: the turn, and any background sub-agents it
// started. Approvals waiting on them are dropped. With nothing running but
// background agents, it stops those.
func (m *Model) interrupt() {
	agents := m.eng.RunningAgents()
	if !m.busy() && agents == 0 {
		return
	}
	if m.busy() {
		m.cancel()
	}
	m.eng.CancelAgents()
	m.dropApprovals()
	if !m.busy() {
		m.notice(fmt.Sprintf("stopped %d background %s", agents, plural(agents, "agent", "agents")))
	}
}

// dropApprovals answers every waiting approval with no.
func (m *Model) dropApprovals() {
	if m.pending != nil {
		m.pending.reply <- answerNo
		m.pending = nil
	}
	for _, q := range m.queued {
		q.reply <- answerNo
	}
	m.queued = nil
}

// followUp starts a turn that hands finished background reports to the model,
// when the UI is free to. Reports that arrive during a turn wait for it to end.
func (m *Model) followUp() tea.Cmd {
	if m.busy() || m.picker != nil {
		return nil
	}
	report, ok := m.eng.TakeReports()
	if !ok {
		return nil
	}
	m.notice("background agents finished: sending their reports to the model")
	return m.startTurn(report, nil)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
