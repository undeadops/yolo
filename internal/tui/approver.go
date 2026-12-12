package tui

import (
	"context"
	"sync"

	tea "charm.land/bubbletea/v2"
)

// approvalMsg asks the UI to show a prompt; the answer goes back on reply.
type approvalMsg struct {
	action, detail string
	reply          chan approvalAnswer
}

type approvalAnswer int

const (
	answerNo approvalAnswer = iota
	answerYes
	answerAlways
)

// Approver implements tools.Approver by round-tripping through the UI.
type Approver struct {
	send func(tea.Msg)

	mu      sync.Mutex
	allowed map[string]bool
}

func NewApprover() *Approver {
	return &Approver{allowed: map[string]bool{}}
}

// Bind sets how the approver reaches the UI; Run calls it.
func (a *Approver) Bind(send func(tea.Msg)) { a.send = send }

func (a *Approver) Approve(ctx context.Context, action, detail string) (bool, error) {
	a.mu.Lock()
	always := a.allowed[action]
	a.mu.Unlock()
	if always {
		return true, nil
	}

	reply := make(chan approvalAnswer, 1)
	a.send(approvalMsg{action: action, detail: detail, reply: reply})
	select {
	case ans := <-reply:
		if ans == answerAlways {
			a.mu.Lock()
			a.allowed[action] = true
			a.mu.Unlock()
		}
		return ans != answerNo, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}
