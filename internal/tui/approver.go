package tui

import (
	"context"
	"sync"

	tea "charm.land/bubbletea/v2"

	"github.com/undeadops/yolo/internal/tools"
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

// askMsg asks the UI to put a question to the user; the answer goes on reply.
type askMsg struct {
	question string
	options  []string
	reply    chan tools.Answer
}

// Ask implements tools.Asker the same way Approve works: hand the question to
// the UI loop and wait for the answer.
func (a *Approver) Ask(ctx context.Context, question string, options []string) (tools.Answer, error) {
	reply := make(chan tools.Answer, 1)
	a.send(askMsg{question: question, options: options, reply: reply})
	select {
	case ans := <-reply:
		return ans, nil
	case <-ctx.Done():
		return tools.Answer{}, ctx.Err()
	}
}
