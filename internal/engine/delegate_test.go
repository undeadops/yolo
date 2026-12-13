package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/undeadops/yolo/internal/config"
)

// scripted answers each POST from a list of steps, repeating the last one.
type scripted struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
}

type step func(w http.ResponseWriter)

func toolCall(name, args string) step {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":`+fmt.Sprintf("%q", name)+`,"arguments":`+fmt.Sprintf("%q", args)+`}}]}}]}`)
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
		chunk(w, "[DONE]")
	}
}

func say(text string) step {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"2","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":`+fmt.Sprintf("%q", text)+`},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}
}

func fail(w http.ResponseWriter) { http.Error(w, "model down", http.StatusInternalServerError) }

func newScripted(t *testing.T, steps ...step) *scripted {
	t.Helper()
	s := &scripted{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		i := len(s.bodies)
		s.bodies = append(s.bodies, string(b))
		s.mu.Unlock()
		steps[min(i, len(steps)-1)](w)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *scripted) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bodies...)
}

type recorded struct{ action, detail string }

// decider approves or denies and remembers what it was asked.
type decider struct {
	allow bool
	mu    sync.Mutex
	asked []recorded
}

func (d *decider) Approve(_ context.Context, action, detail string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked = append(d.asked, recorded{action, detail})
	return d.allow, nil
}

func (d *decider) actions() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, a := range d.asked {
		out = append(out, a.action)
	}
	return out
}

// withAgent adds a sub-agent on its own provider ("sub") backed by srv.
func withAgent(eng *Engine, name string, srv *scripted, a config.Agent) {
	eng.Config.Provider["sub"] = config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL}}
	if a.Model == "" {
		a.Model = "sub/worker"
	}
	if eng.Config.Agents == nil {
		eng.Config.Agents = map[string]config.Agent{}
	}
	eng.Config.Agents[name] = a
}

func toolNames(body string) []string {
	var names []string
	for _, n := range []string{"read_file", "list_dir", "glob", "grep", "write_file", "edit_file", "bash", "ask_user", "consult", "delegate"} {
		if strings.Contains(body, `"name":"`+n+`"`) {
			names = append(names, n)
		}
	}
	return names
}

func TestDelegateIsOfferedOnlyWhenConfigured(t *testing.T) {
	var bodies []string
	local := localToolServer(t, "delegate", `{"task":"x"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	runTurn(t, eng, "hello")
	if strings.Contains(bodies[0], `"name":"delegate"`) || strings.Contains(bodies[0], "sub-agents") {
		t.Fatal("no agents, no tool")
	}

	bodies = nil
	sub := newScripted(t, say("ok"))
	withAgent(eng, "explorer", sub, config.Agent{Description: "finds code in the project"})
	eng.Config.Agents[config.ConsultAgent] = config.Agent{Model: "sub/oracle"} // a consultant alone must not count as a sub-agent
	runTurn(t, eng, "hello")
	if !strings.Contains(bodies[0], `"name":"delegate"`) || !strings.Contains(bodies[0], "explorer (sub/worker, read-only tools): finds code in the project") {
		t.Fatalf("the tool and the agent list should be offered: %.500s", bodies[0])
	}
	if strings.Contains(bodies[0], "consult (sub/oracle") {
		t.Fatal("the consultant is not a sub-agent")
	}
}

func TestDelegateRoundTrip(t *testing.T) {
	var bodies []string
	local := localToolServer(t, "delegate", `{"agent":"explorer","task":"find the secret in notes.txt","context":"look in the project root"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	appr := &decider{allow: true}
	eng.Workspace.Approver = appr
	eng.Workspace.Asker = &fixedAsker{}
	if err := os.WriteFile(filepath.Join(eng.Workspace.Root, "notes.txt"), []byte("the secret is pineapple-42"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := newScripted(t, toolCall("read_file", `{"path":"notes.txt"}`), say("Found it in notes.txt: pineapple-42."))
	withAgent(eng, "explorer", sub, config.Agent{Prompt: "Be brief."})
	eng.Config.Agents[config.ConsultAgent] = config.Agent{Model: "sub/oracle"}

	var mu sync.Mutex
	var events []string
	var notices []string
	_, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "find the secret"}, Events{
		ToolCall: func(n, in string) { mu.Lock(); events = append(events, n); mu.Unlock() },
		Notice:   func(s string) { mu.Lock(); notices = append(notices, s); mu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	settle(t, eng)
	mu.Lock()
	defer mu.Unlock()

	reqs := sub.requests()
	if len(reqs) != 2 {
		t.Fatalf("sub-agent requests = %d", len(reqs))
	}
	if got := toolNames(reqs[0]); strings.Join(got, ",") != "read_file,list_dir,glob,grep" {
		t.Fatalf("a read-only sub-agent has only the looking tools, got %v", got)
	}
	for _, want := range []string{"sub-agent named explorer", "find the secret in notes.txt", "look in the project root", "Be brief.", "only read"} {
		if !strings.Contains(reqs[0], want) {
			t.Errorf("sub-agent request missing %q", want)
		}
	}
	if strings.Contains(reqs[0], "should I") { // sanity: it is not given the parent's conversation
		t.Fatal("unexpected content")
	}
	if !strings.Contains(reqs[1], "pineapple-42") {
		t.Fatal("the sub-agent should have seen the file it read")
	}

	if last := bodies[len(bodies)-1]; !strings.Contains(last, "Started explorer") || !strings.Contains(last, "job1") {
		t.Fatalf("delegate returns at once with the job id: %.400s", last)
	}
	report, ok := eng.TakeReports()
	if !ok || !strings.Contains(report, "[job1: explorer]") || !strings.Contains(report, "Report from explorer (sub/worker)") || !strings.Contains(report, "pineapple-42.") {
		t.Fatalf("the report waits for the model: %q", report)
	}
	if _, again := eng.TakeReports(); again {
		t.Fatal("a report is delivered once")
	}
	if len(appr.asked) != 1 || appr.asked[0].action != "delegate:explorer" || !strings.Contains(appr.asked[0].detail, "read-only tools") {
		t.Fatalf("approval = %+v", appr.asked)
	}
	joined := strings.Join(events, "|")
	if !strings.Contains(joined, "delegate") || !strings.Contains(joined, "explorer › read_file") {
		t.Fatalf("the sub-agent's tool calls should be visible: %v", events)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "explorer finished: 1 tool calls") {
		t.Fatalf("notices = %v", notices)
	}
}

func TestSubAgentCannotRecurseOrReachTheUser(t *testing.T) {
	var bodies []string
	local := localToolServer(t, "delegate", `{"task":"look around"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	eng.Workspace.Asker = &fixedAsker{}
	sub := newScripted(t, say("done"))
	withAgent(eng, "explorer", sub, config.Agent{Tools: config.ToolsAll})
	eng.Config.Agents[config.ConsultAgent] = config.Agent{Model: "sub/oracle"}
	runTurn(t, eng, "go")

	if parent := toolNames(bodies[0]); !strings.Contains(strings.Join(parent, ","), "delegate") || !strings.Contains(strings.Join(parent, ","), "ask_user") {
		t.Fatalf("the parent should have them: %v", parent)
	}
	got := strings.Join(toolNames(sub.requests()[0]), ",")
	if got != "read_file,list_dir,glob,grep,write_file,edit_file,bash" {
		t.Fatalf("an all-tools sub-agent still has no ask_user, consult or delegate, got %s", got)
	}
}

func TestSubAgentApprovalsGoThroughTheParentWithItsName(t *testing.T) {
	var bodies []string
	local := localToolServer(t, "delegate", `{"task":"write a file"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	appr := &decider{allow: true}
	eng.Workspace.Approver = appr
	sub := newScripted(t, toolCall("write_file", `{"path":"out.txt","content":"hello"}`), say("wrote it"))
	withAgent(eng, "builder", sub, config.Agent{Tools: config.ToolsAll, Trust: true})
	runTurn(t, eng, "go")

	if got := appr.actions(); len(got) != 1 || got[0] != "write_file" {
		t.Fatalf("a trusted agent skips the delegate prompt, but its write still asks: %v", got)
	}
	if d := appr.asked[0].detail; !strings.HasPrefix(d, "[builder] ") || !strings.Contains(d, "out.txt") {
		t.Fatalf("the prompt should say who is asking: %q", d)
	}
	if data, _ := os.ReadFile(filepath.Join(eng.Workspace.Root, "out.txt")); string(data) != "hello" {
		t.Fatal("an approved write should happen")
	}

	// Denied: nothing is written and the sub-agent is told.
	appr.allow = false
	os.Remove(filepath.Join(eng.Workspace.Root, "out.txt"))
	sub2 := newScripted(t, toolCall("write_file", `{"path":"out.txt","content":"hello"}`), say("could not"))
	withAgent(eng, "builder", sub2, config.Agent{Tools: config.ToolsAll, Trust: true})
	runTurn(t, eng, "go again")
	if _, err := os.Stat(filepath.Join(eng.Workspace.Root, "out.txt")); err == nil {
		t.Fatal("a denied write must not happen")
	}
	if !strings.Contains(sub2.requests()[1], "permission denied") {
		t.Fatal("the sub-agent should see the denial")
	}
}

func TestSubAgentMustReadBeforeOverwriting(t *testing.T) {
	var bodies []string
	local := localToolServer(t, "delegate", `{"task":"overwrite notes"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	path := filepath.Join(eng.Workspace.Root, "notes.txt")
	os.WriteFile(path, []byte("precious"), 0o644)
	// The parent has read it, but that must not count for the sub-agent.
	eng.Workspace.Seen = nil
	sub := newScripted(t, toolCall("write_file", `{"path":"notes.txt","content":"gone"}`), say("blocked"))
	withAgent(eng, "builder", sub, config.Agent{Tools: config.ToolsAll, Trust: true})
	runTurn(t, eng, "go")
	if data, _ := os.ReadFile(path); string(data) != "precious" {
		t.Fatalf("the file was overwritten: %q", data)
	}
	if !strings.Contains(sub.requests()[1], "have not read it") {
		t.Fatal("the sub-agent should be told to read first")
	}
}

func TestDelegateApprovalRule(t *testing.T) {
	for name, c := range map[string]struct {
		agent config.Agent
		asked bool
	}{
		"different provider asks": {config.Agent{}, true},
		"trusted skips":           {config.Agent{Trust: true}, false},
		"same provider skips":     {config.Agent{Model: "fake/other"}, false},
	} {
		var bodies []string
		local := localToolServer(t, "delegate", `{"task":"x"}`, &bodies)
		eng := newEngine(t, local.URL, config.Model{})
		appr := &decider{allow: true}
		eng.Workspace.Approver = appr
		sub := newScripted(t, say("ok"))
		withAgent(eng, "w", sub, c.agent)
		runTurn(t, eng, "go")
		if got := len(appr.asked) > 0; got != c.asked {
			t.Errorf("%s: asked = %v, want %v", name, got, c.asked)
		}
	}
}

func TestDeniedDelegateSendsNothing(t *testing.T) {
	var bodies []string
	local := localToolServer(t, "delegate", `{"task":"x"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: false}
	sub := newScripted(t, say("never"))
	withAgent(eng, "w", sub, config.Agent{})
	runTurn(t, eng, "go")
	if len(sub.requests()) != 0 {
		t.Fatal("a denied delegation must not reach the agent")
	}
	if !strings.Contains(bodies[len(bodies)-1], "permission denied") {
		t.Fatal("the model should be told")
	}
}

func TestSubAgentStepCap(t *testing.T) {
	var bodies []string
	local := localToolServer(t, "delegate", `{"task":"loop forever"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	sub := newScripted(t, toolCall("list_dir", `{}`)) // never stops on its own
	withAgent(eng, "looper", sub, config.Agent{MaxSteps: 3, Trust: true})
	runTurn(t, eng, "go")
	if n := len(sub.requests()); n != 3 {
		t.Fatalf("the sub-agent ran %d steps, want 3", n)
	}
	if report, _ := eng.TakeReports(); !strings.Contains(report, "stopped after 3 steps") {
		t.Fatalf("the report should say it was cut off: %.300s", report)
	}
}

func TestDelegateArgumentErrors(t *testing.T) {
	cases := map[string]struct {
		args string
		want string
		two  bool
	}{
		"empty task":     {`{"task":"  "}`, "task must not be empty", false},
		"unknown agent":  {`{"agent":"ghost","task":"x"}`, "no agent named", false},
		"agent required": {`{"task":"x"}`, "agent is required", true},
		"unknown of two": {`{"agent":"nope","task":"x"}`, "choose one of: a, b", true},
	}
	for name, c := range cases {
		var bodies []string
		local := localToolServer(t, "delegate", c.args, &bodies)
		eng := newEngine(t, local.URL, config.Model{})
		eng.Workspace.Approver = &decider{allow: true}
		sub := newScripted(t, say("ok"))
		withAgent(eng, "a", sub, config.Agent{Trust: true})
		if c.two {
			withAgent(eng, "b", sub, config.Agent{Trust: true})
		}
		runTurn(t, eng, "go")
		if len(sub.requests()) != 0 || !strings.Contains(bodies[len(bodies)-1], c.want) {
			t.Errorf("%s: sub requests %d, last body missing %q", name, len(sub.requests()), c.want)
		}
	}

	// A single agent is the default when none is named.
	var bodies []string
	local := localToolServer(t, "delegate", `{"task":"do it"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	sub := newScripted(t, say("done"))
	withAgent(eng, "only", sub, config.Agent{Trust: true})
	runTurn(t, eng, "go")
	if len(sub.requests()) != 1 {
		t.Fatal("a lone agent should be used without being named")
	}
}

func TestSubAgentFailureIsAToolError(t *testing.T) {
	defer func(n int) { delegateRetries = n }(delegateRetries)
	delegateRetries = 0
	var bodies []string
	local := localToolServer(t, "delegate", `{"task":"x"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	sub := newScripted(t, fail)
	withAgent(eng, "flaky", sub, config.Agent{Trust: true})
	runTurn(t, eng, "go")
	report, _ := eng.TakeReports()
	if !strings.Contains(report, "the flaky agent failed") || !strings.Contains(report, "[job1: flaky, failed]") {
		t.Fatalf("the model should learn it failed: %.300s", report)
	}
}
