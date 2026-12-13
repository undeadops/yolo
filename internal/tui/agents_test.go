package tui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/engine"
	"github.com/undeadops/yolo/internal/session"
	"github.com/undeadops/yolo/internal/tools"
)

func approvals(n int) []approvalMsg {
	out := make([]approvalMsg, n)
	for i := range out {
		out[i] = approvalMsg{action: fmt.Sprintf("bash%d", i), detail: "ls", reply: make(chan approvalAnswer, 1)}
	}
	return out
}

func TestApprovalsFromSeveralAgentsQueueInsteadOfOverwriting(t *testing.T) {
	m, _ := newModel(t)
	a := approvals(3)
	for _, msg := range a {
		m.Update(msg)
	}
	if m.pending == nil || m.pending.action != "bash0" || len(m.queued) != 2 {
		t.Fatalf("the first is shown, the rest wait: pending=%v queued=%d", m.pending, len(m.queued))
	}

	m.Update(press("y"))
	if got := <-a[0].reply; got != answerYes {
		t.Fatalf("first answer = %v", got)
	}
	if m.pending == nil || m.pending.action != "bash1" {
		t.Fatalf("the next one is shown: %+v", m.pending)
	}
	m.Update(press("n"))
	m.Update(press("y"))
	if got := <-a[1].reply; got != answerNo {
		t.Fatalf("second answer = %v", got)
	}
	if got := <-a[2].reply; got != answerYes {
		t.Fatalf("third answer = %v", got)
	}
	if m.pending != nil || len(m.queued) != 0 {
		t.Fatal("all answered")
	}
}

func TestInterruptAnswersEveryWaitingApprovalNo(t *testing.T) {
	m, _ := newModel(t)
	cancelled := false
	m.cancel = func() { cancelled = true }
	a := approvals(2)
	m.Update(a[0])
	m.Update(a[1])
	m.interrupt()
	if !cancelled || m.pending != nil || len(m.queued) != 0 {
		t.Fatalf("cancelled=%v pending=%v queued=%d", cancelled, m.pending, len(m.queued))
	}
	for i, ch := range []chan approvalAnswer{a[0].reply, a[1].reply} {
		select {
		case got := <-ch:
			if got != answerNo {
				t.Errorf("approval %d answered %v", i, got)
			}
		default:
			t.Errorf("approval %d was left hanging", i)
		}
	}
}

func TestInterruptWhenIdleWithNothingRunningDoesNothing(t *testing.T) {
	m, _ := newModel(t)
	before := len(m.blocks)
	m.interrupt()
	if len(m.blocks) != before {
		t.Fatal("nothing to stop, nothing to say")
	}
	if cmd := m.followUp(); cmd != nil {
		t.Fatal("no reports, no follow-up turn")
	}
}

// agentModel is a model whose "fake" provider delegates once, then answers; its
// sub-agent (on the same server) reports "sub report".
func agentModel(t *testing.T) (*Model, *[]string, *sync.Mutex) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		text := func(s string) {
			fmt.Fprintf(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", s)
		}
		switch {
		case strings.Contains(body, "sub-agent named"):
			time.Sleep(200 * time.Millisecond)
			text("sub report")
		case strings.Contains(body, "Background agents finished"):
			text("thanks for the reports")
		case strings.Contains(body, `"role":"tool"`):
			text("started it")
		default:
			args := `{"task":"look around"}`
			fmt.Fprintf(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"delegate\",\"arguments\":%q}}]}}]}\n\ndata: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", args)
		}
	}))
	t.Cleanup(srv.Close)
	store, err := session.Open(filepath.Join(t.TempDir(), "yolo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	cfg := &config.Config{
		Provider: map[string]config.Provider{"fake": {Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL}}},
		Agents:   map[string]config.Agent{"finder": {Model: "fake/other", Trust: true}},
	}
	eng := &engine.Engine{Config: cfg, Workspace: &tools.Workspace{Root: t.TempDir(), Approver: allowEverything{}}, Store: store}
	m := New(eng, "", "fake/m")
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	return m, &bodies, &mu
}

type allowEverything struct{}

func (allowEverything) Approve(context.Context, string, string) (bool, error) { return true, nil }

func TestFinishedAgentReportsStartAFollowUpTurn(t *testing.T) {
	m, bodies, mu := agentModel(t)
	var msgs []tea.Msg
	m.send = func(msg tea.Msg) { msgs = append(msgs, msg) }
	m.input.SetValue("explore")
	_, cmd := m.Update(press("enter"))
	var next tea.Cmd
	for _, msg := range runCmd(cmd) {
		if _, cmd := m.Update(msg); cmd != nil {
			next = cmd
		}
	}
	if m.busy() && next == nil {
		t.Fatal("the turn should have ended")
	}
	if m.eng.RunningAgents() == 0 && next == nil {
		// the sub-agent finished before the turn ended; its report was already sent
		t.Fatal("expected a follow-up turn")
	}
	if m.eng.RunningAgents() > 0 {
		if !strings.Contains(plain(m.statusLine(100)), "1 background agent") {
			t.Fatalf("the status line should say an agent is working: %q", plain(m.statusLine(100)))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.eng.WaitAgents(ctx); err != nil {
			t.Fatal(err)
		}
		_, next = m.Update(agentDoneMsg{})
	}
	if next == nil || !m.busy() {
		t.Fatal("a finished agent while idle starts a turn")
	}
	for _, msg := range runCmd(next) {
		m.Update(msg)
	}
	for _, msg := range msgs { // what the turns streamed through m.send
		m.Update(msg)
	}

	mu.Lock()
	defer mu.Unlock()
	last := (*bodies)[len(*bodies)-1]
	if !strings.Contains(last, "Background agents finished") || !strings.Contains(last, "sub report") || !strings.Contains(last, "[job1: finder]") {
		t.Fatalf("the model should be sent the report: %.500s", last)
	}
	var shown []string
	for _, b := range m.blocks {
		shown = append(shown, b.text)
	}
	if joined := strings.Join(shown, "\n"); !strings.Contains(joined, "background agents finished") || !strings.Contains(joined, "thanks for the reports") {
		t.Fatalf("the exchange is visible: %s", joined)
	}
	if m.busy() {
		t.Fatal("the follow-up turn should be over")
	}
	if cmd := m.followUp(); cmd != nil {
		t.Fatal("the report is delivered once")
	}
}
