package tui

import (
	"context"
	"sort"
	"sync"

	tea "charm.land/bubbletea/v2"

	"github.com/undeadops/yolo/internal/mcp"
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
	answerServer // allow everything from the MCP server for the rest of the session
)

// Approver implements tools.Approver by round-tripping through the UI.
type Approver struct {
	send func(tea.Msg)

	mu      sync.Mutex
	allowed map[string]bool // actions allowed for the session
	servers map[string]bool // MCP servers allowed for the session
	asks    func(server, tool string) bool
}

// SetAlwaysAsk sets which MCP tools still ask when their server is allowed as
// a whole, normally from the servers' `ask` lists in the config. An action
// allowed on its own with "always" is not affected.
func (a *Approver) SetAlwaysAsk(fn func(server, tool string) bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asks = fn
}

func NewApprover() *Approver {
	return &Approver{allowed: map[string]bool{}, servers: map[string]bool{}}
}

// TrustServer allows every tool of an MCP server without asking, until
// ClearTrust or the end of the session.
func (a *Approver) TrustServer(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.servers[name] = true
}

// ClearTrust forgets everything allowed "always" or by server this session.
func (a *Approver) ClearTrust() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.allowed, a.servers = map[string]bool{}, map[string]bool{}
}

// grant is one thing allowed without asking this session.
type grant struct {
	server string // set for a whole server
	action string // set for a single action
}

// Label is how a grant is shown to the user.
func (g grant) Label() string {
	if g.server != "" {
		return "everything from " + g.server
	}
	return approvalTitle(g.action)
}

// Grants lists what is allowed this session: servers first, then actions,
// each sorted. The order is stable so /trust can number them.
func (a *Approver) Grants() []grant {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []grant
	for name := range a.servers {
		out = append(out, grant{server: name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].server < out[j].server })
	var actions []grant
	for action := range a.allowed {
		actions = append(actions, grant{action: action})
	}
	sort.Slice(actions, func(i, j int) bool { return actions[i].action < actions[j].action })
	return append(out, actions...)
}

// Revoke removes one grant, so that thing asks again. It reports whether it
// was granted.
func (a *Approver) Revoke(g grant) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if g.server != "" {
		_, had := a.servers[g.server]
		delete(a.servers, g.server)
		return had
	}
	_, had := a.allowed[g.action]
	delete(a.allowed, g.action)
	return had
}

// Bind sets how the approver reaches the UI; Run calls it.
func (a *Approver) Bind(send func(tea.Msg)) { a.send = send }

func (a *Approver) Approve(ctx context.Context, action, detail string) (bool, error) {
	server, tool := mcp.ParseAction(action)
	a.mu.Lock()
	serverWide := server != "" && a.servers[server] && (a.asks == nil || !a.asks(server, tool))
	always := a.allowed[action] || serverWide
	a.mu.Unlock()
	if always {
		return true, nil
	}

	reply := make(chan approvalAnswer, 1)
	a.send(approvalMsg{action: action, detail: detail, reply: reply})
	select {
	case ans := <-reply:
		switch {
		case ans == answerAlways:
			a.mu.Lock()
			a.allowed[action] = true
			a.mu.Unlock()
		case ans == answerServer && server != "":
			a.TrustServer(server)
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
