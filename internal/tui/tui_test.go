package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/engine"
	"github.com/undeadops/yolo/internal/session"
	"github.com/undeadops/yolo/internal/tools"
)

func press(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})
	case "esc":
		return tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape})
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg(tea.Key{Code: r, Text: s})
}

func newModel(t *testing.T) (*Model, *session.Store) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi there"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)

	store, err := session.Open(filepath.Join(t.TempDir(), "yolo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	cfg := &config.Config{Provider: map[string]config.Provider{
		"fake": {Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL}},
	}}
	eng := &engine.Engine{Config: cfg, Workspace: &tools.Workspace{Root: t.TempDir()}, Store: store}
	m := New(eng, "", "fake/m")
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	return m, store
}

func TestSubmitStreamsAndSaves(t *testing.T) {
	m, store := newModel(t)
	var got []tea.Msg
	m.send = func(msg tea.Msg) { got = append(got, msg) }
	m.input.SetValue("hello")

	_, cmd := m.Update(press("enter"))
	if cmd == nil || !m.busy() {
		t.Fatal("enter should start a turn")
	}
	done := cmd()
	for _, msg := range append(got, done) {
		m.Update(msg)
	}

	if m.busy() || m.sessionID == "" {
		t.Fatalf("busy=%v session=%q", m.busy(), m.sessionID)
	}
	if len(m.blocks) != 2 || m.blocks[0].text != "hello" || m.blocks[1].text != "hi there" {
		t.Fatalf("blocks = %+v", m.blocks)
	}
	if infos, _ := store.List(5); len(infos) != 1 {
		t.Fatalf("session not saved: %+v", infos)
	}
	if !strings.Contains(m.View().Content, "hi there") {
		t.Fatal("view should show the answer")
	}
}

func TestEmptyAndBusySubmitIgnored(t *testing.T) {
	m, _ := newModel(t)
	if _, cmd := m.Update(press("enter")); cmd != nil {
		t.Fatal("empty input must not start a turn")
	}
	m.cancel = func() {}
	m.input.SetValue("x")
	if _, cmd := m.Update(press("enter")); cmd != nil {
		t.Fatal("busy model must not start a second turn")
	}
}

func TestApprovalRoundTrip(t *testing.T) {
	m, _ := newModel(t)
	a := NewApprover()
	a.Bind(func(msg tea.Msg) { m.Update(msg) })

	result := make(chan bool, 1)
	go func() {
		ok, _ := a.Approve(context.Background(), "bash", "ls")
		result <- ok
	}()
	deadline := time.After(2 * time.Second)
	for m.pending == nil {
		select {
		case <-deadline:
			t.Fatal("approval prompt never appeared")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	if !strings.Contains(m.statusLine(), "allow bash?") {
		t.Fatalf("status = %q", m.statusLine())
	}
	m.Update(press("a"))
	if ok := <-result; !ok {
		t.Fatal("expected approval")
	}
	// "always" sticks: no prompt the second time.
	if ok, _ := a.Approve(context.Background(), "bash", "ls"); !ok {
		t.Fatal("always should auto-approve")
	}
}

func TestApprovalDenyAndCancel(t *testing.T) {
	m, _ := newModel(t)
	a := NewApprover()
	a.Bind(func(msg tea.Msg) { m.Update(msg) })

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := a.Approve(ctx, "bash", "rm -rf x")
		result <- err
	}()
	for m.pending == nil {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-result; err == nil {
		t.Fatal("cancelled approval must return an error")
	}
}

func TestModelCommand(t *testing.T) {
	m, _ := newModel(t)
	m.command("/model fake/other")
	if m.modelRef != "fake/other" {
		t.Fatalf("modelRef = %q", m.modelRef)
	}
	m.command("/model nope/x")
	if m.modelRef != "fake/other" || m.blocks[len(m.blocks)-1].kind != blockError {
		t.Fatalf("unknown provider should error: %+v", m.blocks)
	}
	m.command("/model bad")
	if m.modelRef != "fake/other" {
		t.Fatal("malformed ref must not change the model")
	}
}

func TestResumeRendersHistory(t *testing.T) {
	m, store := newModel(t)
	var got []tea.Msg
	m.send = func(msg tea.Msg) { got = append(got, msg) }
	m.input.SetValue("first question")
	_, cmd := m.Update(press("enter"))
	for _, msg := range append(got, cmd()) {
		m.Update(msg)
	}
	id := m.sessionID

	fresh := New(m.eng, "", "fake/m")
	fresh.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fresh.command("/resume " + id)
	out := fresh.vp.View()
	if !strings.Contains(out, "first question") || !strings.Contains(out, "hi there") {
		t.Fatalf("history not rendered: %q", out)
	}
	if _, err := store.Get(id); err != nil {
		t.Fatal(err)
	}
	fresh.command("/new")
	if fresh.sessionID != "" || len(fresh.blocks) != 1 {
		t.Fatalf("/new should reset: %q %+v", fresh.sessionID, fresh.blocks)
	}
}
