package engine

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/undeadops/yolo/internal/config"
)

// activityLog records what the engine reports about itself.
type activityLog struct {
	mu     sync.Mutex
	events []string
}

func (a *activityLog) add(s string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, s)
}

func (a *activityLog) Working() { a.add("working") }
func (a *activityLog) Idle()    { a.add("idle") }
func (a *activityLog) Session(id, modelRef string) {
	a.add("session:" + modelRef + ":" + map[bool]string{true: "id", false: "empty"}[id != ""])
}

func (a *activityLog) got() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.events, ",")
}

func TestActivityAroundATurn(t *testing.T) {
	srv := newScripted(t, say("hello"))
	eng := newEngine(t, srv.URL, config.Model{})
	log := &activityLog{}
	eng.Activity = log

	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "hi"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if got := log.got(); got != "working,session:fake/m:id,idle" {
		t.Fatalf("events = %s", got)
	}
}

func TestActivityStillEndsWhenATurnFails(t *testing.T) {
	eng := newEngine(t, "http://127.0.0.1:1", config.Model{})
	log := &activityLog{}
	eng.Activity = log
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "nosuch/m", Prompt: "hi"}, Events{}); err == nil {
		t.Fatal("expected an error")
	}
	if got := log.got(); got != "working,idle" {
		t.Fatalf("a failed turn must not leave the pane working: %s", got)
	}
}

func TestActivityAroundCompactAndConsult(t *testing.T) {
	srv := newScripted(t, say("unused"))
	eng := newEngine(t, srv.URL, config.Model{})
	eng.Config.Provider["big"] = config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: newOracle(t, "advice").URL}}
	eng.Config.Agents = map[string]config.Agent{config.ConsultAgent: {Model: "big/oracle"}}
	log := &activityLog{}
	eng.Activity = log

	if _, err := eng.Consult(context.Background(), "", "fake/m", "big/oracle", "what now?"); err != nil {
		t.Fatal(err)
	}
	if got := log.got(); got != "working,session:fake/m:id,idle" {
		t.Fatalf("consult events = %s", got)
	}

	cs := newChatServer(t) // answers summarization requests
	eng2 := engineWithWindow(t, cs, 200000)
	log2 := &activityLog{}
	eng2.Activity = log2
	id := seed(t, eng2, 1, 3, 400, "")
	if _, err := eng2.Compact(context.Background(), id, "fake/m", Events{}); err != nil {
		t.Fatal(err)
	}
	if got := log2.got(); got != "working,idle" {
		t.Fatalf("compact events = %s", got)
	}
}
