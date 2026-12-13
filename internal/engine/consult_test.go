package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
)

// oracle is a fake consultant: it records requests and answers with JSON.
type oracle struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
	fail   bool
}

func newOracle(t *testing.T, answer string) *oracle {
	t.Helper()
	o := &oracle{}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet { // the engine's model-info lookup is not a question
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		o.mu.Lock()
		o.bodies = append(o.bodies, string(b))
		fail := o.fail
		o.mu.Unlock()
		if fail {
			http.Error(w, "oracle down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"o","object":"chat.completion","model":"oracle","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%q}}]}`, answer)
	}))
	t.Cleanup(o.Close)
	return o
}

func (o *oracle) requests() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.bodies...)
}

// localServer streams a consult tool call on the first request, then a final
// answer once the consultant's reply is in the request.
func localServer(t *testing.T, toolArgs string, bodies *[]string) *httptest.Server {
	t.Helper()
	return localToolServer(t, "consult", toolArgs, bodies)
}

// localToolServer streams a call to toolName on the first request and a final
// answer once a tool result is in the request.
func localToolServer(t *testing.T, toolName, toolArgs string, bodies *[]string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex // a background sub-agent may use this server too
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		*bodies = append(*bodies, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(string(b), `"role":"tool"`) {
			chunk(w, `{"id":"2","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"thanks"},"finish_reason":"stop"}]}`)
		} else {
			chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":`+fmt.Sprintf("%q", toolName)+`,"arguments":`+fmt.Sprintf("%q", toolArgs)+`}}]}}]}`)
			chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
		}
		chunk(w, "[DONE]")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func withConsultant(eng *Engine, o *oracle, agent config.Agent) {
	eng.Config.Provider["big"] = config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: o.URL}}
	agent.Model = firstNonEmpty(agent.Model, "big/oracle")
	eng.Config.Agents = map[string]config.Agent{config.ConsultAgent: agent}
}

func runTurn(t *testing.T, eng *Engine, prompt string) {
	t.Helper()
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: prompt}, Events{}); err != nil {
		t.Fatal(err)
	}
	settle(t, eng)
}

// settle waits for background sub-agents, so a test can look at what they did.
func settle(t *testing.T, eng *Engine) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := eng.WaitAgents(ctx); err != nil {
		t.Fatalf("background agents did not finish: %v", err)
	}
}

func TestConsultToolIsOfferedOnlyWhenConfigured(t *testing.T) {
	var bodies []string
	local := localServer(t, `{"question":"q"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &allowAll{}
	runTurn(t, eng, "hello")
	if strings.Contains(bodies[0], `"name":"consult"`) || strings.Contains(bodies[0], "consult tool") {
		t.Fatal("no consultant configured: no tool, no hint")
	}

	bodies = nil
	withConsultant(eng, newOracle(t, "x"), config.Agent{})
	runTurn(t, eng, "hello")
	if !strings.Contains(bodies[0], `"name":"consult"`) || !strings.Contains(bodies[0], "consult tool") {
		t.Fatalf("the tool and its guidance should be offered: %.300s", bodies[0])
	}
}

func TestConsultRoundTripWithApprovalAndHistory(t *testing.T) {
	var bodies []string
	local := localServer(t, `{"question":"Why does it deadlock?","context":"mu.Lock() twice in handler","include_history":true}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	appr := &allowAll{}
	eng.Workspace.Approver = appr
	o := newOracle(t, "Lock ordering: take b before a.")
	withConsultant(eng, o, config.Agent{})

	id := seed(t, eng, 1, 1, 200, "")
	if _, err := eng.Run(context.Background(), Turn{SessionID: id, ModelRef: "fake/m", Prompt: "fix the deadlock"}, Events{}); err != nil {
		t.Fatal(err)
	}

	if len(appr.asked) != 1 || appr.asked[0] != "consult:big/oracle" {
		t.Fatalf("approval asked = %v", appr.asked)
	}
	reqs := o.requests()
	if len(reqs) != 1 {
		t.Fatalf("consultant requests = %d", len(reqs))
	}
	for _, want := range []string{"being consulted by an AI coding assistant", "Why does it deadlock?", "mu.Lock() twice in handler", "turn-1-prompt", "fix the deadlock"} {
		if !strings.Contains(reqs[0], want) {
			t.Errorf("consultant request missing %q", want)
		}
	}
	if strings.Contains(reqs[0], `"tools"`) {
		t.Fatal("a consultant must not be given tools")
	}
	last := bodies[len(bodies)-1]
	if !strings.Contains(last, "Consultant (big/oracle) says") || !strings.Contains(last, "take b before a") {
		t.Fatalf("the answer must go back to the model: %.400s", last)
	}
}

func TestConsultWithoutHistoryKeepsTheConversationPrivate(t *testing.T) {
	var bodies []string
	local := localServer(t, `{"question":"What is a monad?"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &allowAll{}
	o := newOracle(t, "A monoid in the category of endofunctors.")
	withConsultant(eng, o, config.Agent{})
	id := seed(t, eng, 1, 1, 200, "")
	if _, err := eng.Run(context.Background(), Turn{SessionID: id, ModelRef: "fake/m", Prompt: "secret-prompt"}, Events{}); err != nil {
		t.Fatal(err)
	}
	reqs := o.requests()
	if strings.Contains(reqs[0], "turn-1-prompt") || strings.Contains(reqs[0], "secret-prompt") {
		t.Fatal("without include_history the conversation must not be sent")
	}
}

func TestConsultDeniedSendsNothing(t *testing.T) {
	var bodies []string
	local := localServer(t, `{"question":"q"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = nil // nil denies
	o := newOracle(t, "never")
	withConsultant(eng, o, config.Agent{})
	runTurn(t, eng, "hello")
	if len(o.requests()) != 0 {
		t.Fatal("a denied consult must not reach the consultant")
	}
	if !strings.Contains(bodies[len(bodies)-1], "permission denied") {
		t.Fatal("the model should be told it was denied")
	}
}

func TestConsultApprovalRule(t *testing.T) {
	for name, c := range map[string]struct {
		agent config.Agent
		asked bool
	}{
		"different provider asks":  {config.Agent{}, true},
		"trusted skips":            {config.Agent{Trust: true}, false},
		"same provider skips":      {config.Agent{Model: "fake/stronger"}, false},
		"same provider, untrusted": {config.Agent{Model: "fake/stronger", Trust: false}, false},
	} {
		var bodies []string
		local := localServer(t, `{"question":"q"}`, &bodies)
		eng := newEngine(t, local.URL, config.Model{})
		appr := &allowAll{}
		eng.Workspace.Approver = appr
		o := newOracle(t, "ok")
		withConsultant(eng, o, c.agent)
		if c.agent.Model == "fake/stronger" {
			// the same provider: the "consultant" is another model on the local server
			eng.Config.Agents[config.ConsultAgent] = c.agent
		}
		runTurn(t, eng, "hello")
		if got := len(appr.asked) > 0; got != c.asked {
			t.Errorf("%s: asked = %v, want %v", name, got, c.asked)
		}
	}
}

func TestConsultFailureIsAToolErrorNotATurnFailure(t *testing.T) {
	defer func(n int) { consultRetries = n }(consultRetries)
	consultRetries = 0
	var bodies []string
	local := localServer(t, `{"question":"q"}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &allowAll{}
	o := newOracle(t, "x")
	o.fail = true
	withConsultant(eng, o, config.Agent{})
	runTurn(t, eng, "hello")
	last := bodies[len(bodies)-1]
	if !strings.Contains(last, "could not answer") || !strings.Contains(last, "big/oracle") {
		t.Fatalf("the model should learn the consultant failed: %.300s", last)
	}
}

func TestConsultEmptyQuestionIsRejected(t *testing.T) {
	var bodies []string
	local := localServer(t, `{"question":"   "}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	eng.Workspace.Approver = &allowAll{}
	o := newOracle(t, "x")
	withConsultant(eng, o, config.Agent{})
	runTurn(t, eng, "hello")
	if len(o.requests()) != 0 || !strings.Contains(bodies[len(bodies)-1], "question must not be empty") {
		t.Fatal("an empty question must not be sent")
	}
}

func TestConsultCommandRecordsTheExchange(t *testing.T) {
	var bodies []string
	local := localServer(t, `{}`, &bodies)
	eng := newEngine(t, local.URL, config.Model{})
	o := newOracle(t, "Use a channel.")
	withConsultant(eng, o, config.Agent{})

	// A new session is created when there is none.
	res, err := eng.Consult(context.Background(), "", "fake/m", "big/oracle", "How should workers report back?")
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID == "" || res.Answer != "Use a channel." || res.Model != "big/oracle" || res.ContextTokens <= 0 {
		t.Fatalf("res = %+v", res)
	}
	if reqs := o.requests(); strings.Contains(reqs[0], "conversation so far") {
		t.Fatal("an empty session has no conversation to send")
	}
	msgs, _ := eng.Store.Messages(res.SessionID)
	if len(msgs) != 2 || msgs[0].Role != fantasy.MessageRoleUser || msgs[1].Role != fantasy.MessageRoleAssistant {
		t.Fatalf("stored = %+v", msgs)
	}
	if text := msgs[0].Content[0].(fantasy.TextPart).Text; !strings.Contains(text, "I consulted big/oracle") || !strings.Contains(text, "Use a channel.") {
		t.Fatalf("note = %q", text)
	}

	// The next consult in the same session sends the conversation so far.
	if _, err := eng.Consult(context.Background(), res.SessionID, "fake/m", "big/oracle", "And errors?"); err != nil {
		t.Fatal(err)
	}
	if reqs := o.requests(); !strings.Contains(reqs[1], "Use a channel.") || !strings.Contains(reqs[1], "conversation so far") {
		t.Fatal("the earlier exchange should be part of the conversation sent")
	}

	// The model in use sees the answer on its next turn.
	if _, err := eng.Run(context.Background(), Turn{SessionID: res.SessionID, ModelRef: "fake/m", Prompt: "go on"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bodies[len(bodies)-1], "Use a channel.") {
		t.Fatal("the consultation must be in the next request")
	}
}

func TestConsultCommandErrors(t *testing.T) {
	defer func(n int) { consultRetries = n }(consultRetries)
	consultRetries = 0
	eng := newEngine(t, "http://127.0.0.1:1", config.Model{})
	o := newOracle(t, "x")
	withConsultant(eng, o, config.Agent{})
	if _, err := eng.Consult(context.Background(), "", "fake/m", "big/oracle", "  "); err == nil {
		t.Fatal("empty question")
	}
	o.fail = true
	if _, err := eng.Consult(context.Background(), "", "fake/m", "big/oracle", "q"); err == nil {
		t.Fatal("a failing consultant is an error")
	}
	if infos, _ := eng.Store.List(5); len(infos) != 0 {
		t.Fatal("a failed consult must not create a session")
	}
}
