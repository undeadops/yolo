package engine

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadops/yolo/internal/config"
)

// after answers a request with next once gate is closed.
func after(gate <-chan struct{}, next step) step {
	return func(w http.ResponseWriter) {
		<-gate
		next(w)
	}
}

func lastBody(s *scripted) string {
	r := s.requests()
	return r[len(r)-1]
}

func TestDelegateReturnsAtOnceAndAwaitCollectsTheReport(t *testing.T) {
	gate := make(chan struct{})
	sub := newScripted(t, after(gate, say("the answer is 42")))
	parent := newScripted(t,
		toolCall("delegate", `{"task":"find the answer"}`),
		toolCall("await_agents", `{}`),
		say("all done"),
	)
	eng := newEngine(t, parent.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	withAgent(eng, "finder", sub, config.Agent{Trust: true})

	var done atomic.Int32
	eng.AgentDone = func() { done.Add(1) }

	finished := make(chan error, 1)
	go func() {
		_, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go"}, Events{})
		finished <- err
	}()

	// The parent gets its tool result and asks again while the sub-agent is still blocked.
	deadline := time.Now().Add(5 * time.Second)
	for len(parent.requests()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(parent.requests()) < 2 || !strings.Contains(parent.requests()[1], "Started finder") {
		t.Fatalf("delegate must return before the sub-agent finishes: %v", parent.requests())
	}
	if eng.RunningAgents() != 1 {
		t.Fatalf("running = %d", eng.RunningAgents())
	}
	select {
	case err := <-finished:
		t.Fatalf("await_agents should be waiting for the report (err=%v)", err)
	case <-time.After(150 * time.Millisecond):
	}

	close(gate)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if got := lastBody(parent); !strings.Contains(got, "[job1: finder]") || !strings.Contains(got, "the answer is 42") {
		t.Fatalf("await_agents returns the report: %.600s", got)
	}
	if _, left := eng.TakeReports(); left {
		t.Fatal("a collected report is not delivered again")
	}
	if done.Load() != 1 || eng.RunningAgents() != 0 {
		t.Fatalf("done callbacks = %d, running = %d", done.Load(), eng.RunningAgents())
	}
}

func TestSeveralAgentsRunAtTheSameTime(t *testing.T) {
	var running, peak atomic.Int32
	slow := func(w http.ResponseWriter) {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(300 * time.Millisecond)
		running.Add(-1)
		say("ok")(w)
	}
	sub := newScripted(t, slow)
	parent := newScripted(t,
		toolCall("delegate", `{"task":"one"}`),
		toolCall("delegate", `{"task":"two"}`),
		toolCall("await_agents", `{}`),
		say("done"),
	)
	eng := newEngine(t, parent.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	withAgent(eng, "w", sub, config.Agent{Trust: true})
	runTurn(t, eng, "go")
	if peak.Load() < 2 {
		t.Fatalf("both agents should have been running at once, peak %d", peak.Load())
	}
	got := lastBody(parent)
	if !strings.Contains(got, "[job1: w]") || !strings.Contains(got, "[job2: w]") {
		t.Fatalf("both reports reach the model: %.800s", got)
	}
}

func TestAwaitWithoutWaitingReturnsWhatIsReady(t *testing.T) {
	gate := make(chan struct{})
	defer close(gate)
	sub := newScripted(t, after(gate, say("never in time")))
	parent := newScripted(t,
		toolCall("delegate", `{"task":"slow"}`),
		toolCall("await_agents", `{"wait":false}`),
		say("moving on"),
	)
	eng := newEngine(t, parent.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	withAgent(eng, "slowpoke", sub, config.Agent{Trust: true})
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if got := lastBody(parent); !strings.Contains(got, "[job1: slowpoke] still working") {
		t.Fatalf("an unfinished job is reported as working: %.600s", got)
	}
	if eng.RunningAgents() != 1 {
		t.Fatal("it should keep running")
	}
	eng.CancelAgents()
	settle(t, eng)
	if report, ok := eng.TakeReports(); ok {
		t.Fatalf("a cancelled job has nothing to report: %q", report)
	}
	if eng.RunningAgents() != 0 {
		t.Fatal("cancelling stops the agent")
	}
}

func TestAwaitWithNothingToCollect(t *testing.T) {
	sub := newScripted(t, say("x"))
	parent := newScripted(t, toolCall("await_agents", `{}`), say("ok"))
	eng := newEngine(t, parent.URL, config.Model{})
	withAgent(eng, "w", sub, config.Agent{Trust: true})
	runTurn(t, eng, "go")
	if got := lastBody(parent); !strings.Contains(got, "No background agents are waiting") {
		t.Fatalf("%.500s", got)
	}
}

func TestInterruptingTheTurnLeavesTheAgentRunning(t *testing.T) {
	gate := make(chan struct{})
	sub := newScripted(t, after(gate, say("finished anyway")))
	parent := newScripted(t,
		toolCall("delegate", `{"task":"x"}`),
		toolCall("await_agents", `{}`),
		say("unreachable"),
	)
	eng := newEngine(t, parent.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	withAgent(eng, "w", sub, config.Agent{Trust: true})

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := eng.Run(ctx, Turn{ModelRef: "fake/m", Prompt: "go"}, Events{})
		errc <- err
	}()
	for len(parent.requests()) < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	cancel() // the user interrupts the turn while it waits
	if err := <-errc; err == nil {
		t.Fatal("an interrupted turn is an error")
	}
	if eng.RunningAgents() != 1 {
		t.Fatal("interrupting the turn does not stop the agent; CancelAgents does")
	}
	close(gate)
	settle(t, eng)
	report, ok := eng.TakeReports()
	if !ok || !strings.Contains(report, "finished anyway") || !strings.Contains(report, "Background agents finished") {
		t.Fatalf("the report is still there for the next turn: %q", report)
	}
}

func TestAwaitToolIsOfferedOnlyWithAgents(t *testing.T) {
	var bodies []string
	local := localToolServer(t, "delegate", `{"task":"x"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	runTurn(t, eng, "hi")
	if strings.Contains(bodies[0], "await_agents") {
		t.Fatal("no agents, no await_agents")
	}
	withAgent(eng, "w", newScripted(t, say("x")), config.Agent{Trust: true})
	bodies = nil
	runTurn(t, eng, "hi")
	if !strings.Contains(bodies[0], `"name":"await_agents"`) || !strings.Contains(bodies[0], "call await_agents") {
		t.Fatalf("the tool and the hint should be offered: %.300s", bodies[0])
	}
}
