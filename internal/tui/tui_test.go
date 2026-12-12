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
	t.Setenv("HOME", t.TempDir()) // keep the real ~/.claude and ~/.config out of tests
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			fmt.Fprint(w, `{"data":[{"id":"b-model"},{"id":"a-model"}]}`)
			return
		}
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

func TestSubmitWithoutModelKeepsInputAndExplains(t *testing.T) {
	m, _ := newModel(t)
	m.modelRef = ""
	m.input.SetValue("hello")
	if _, cmd := m.Update(press("enter")); cmd != nil || m.busy() {
		t.Fatal("must not start a turn without a model")
	}
	last := m.blocks[len(m.blocks)-1]
	if last.kind != blockNotice || !strings.Contains(last.text, "/model") {
		t.Fatalf("expected guidance, got %+v", last)
	}
	if m.input.Value() != "hello" {
		t.Fatalf("input should be kept, got %q", m.input.Value())
	}
	if !strings.Contains(m.View().Content, "no model") {
		t.Fatal("header should say no model is selected")
	}
}

func TestModelLinesSortedAndFilterable(t *testing.T) {
	m, _ := newModel(t)
	cfg := m.eng.Config
	cfg.Provider["claude"] = config.Provider{Type: config.TypeAnthropic,
		Models: map[string]config.Model{"zeta": {}, "alpha": {}}}
	cfg.Provider["empty"] = config.Provider{Type: config.TypeAnthropic}

	all, problems := modelLines(context.Background(), cfg, "")
	if strings.Join(all, ",") != "claude/alpha,claude/zeta,fake/b-model,fake/a-model" {
		t.Fatalf("all = %v", all)
	}
	if len(problems) != 1 || !strings.HasPrefix(problems[0], "empty:") {
		t.Fatalf("problems = %v", problems)
	}
	only, _ := modelLines(context.Background(), cfg, "claude")
	if strings.Join(only, ",") != "claude/alpha,claude/zeta" {
		t.Fatalf("only = %v", only)
	}
}

// openPicker runs /model and delivers the model list the way Bubble Tea would.
func openPicker(t *testing.T, m *Model, arg string) {
	t.Helper()
	cmd := m.command("/model " + arg)
	if cmd == nil || m.picker == nil {
		t.Fatal("/model should open the picker and load models")
	}
	m.Update(cmd())
}

func typeText(m *Model, s string) {
	for _, r := range s {
		m.Update(tea.KeyPressMsg(tea.Key{Code: r, Text: string(r)}))
	}
}

func TestPickerSelectsWithKeys(t *testing.T) {
	m, _ := newModel(t)
	openPicker(t, m, "")
	if m.picker.loading || len(m.picker.visible()) != 2 {
		t.Fatalf("picker = %+v", m.picker)
	}
	if view := m.View().Content; !strings.Contains(view, "Select a model") || !strings.Contains(view, "fake/b-model") {
		t.Fatalf("view should show the picker:\n%s", view)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	m.Update(press("enter"))
	if m.picker != nil || m.modelRef != "fake/a-model" {
		t.Fatalf("picker=%v modelRef=%q", m.picker, m.modelRef)
	}
	if strings.Contains(m.View().Content, "Select a model") {
		t.Fatal("picker should be closed")
	}
}

func TestPickerFiltersAndMarksCurrent(t *testing.T) {
	m, _ := newModel(t)
	m.modelRef = "fake/a-model"
	openPicker(t, m, "")
	if m.picker.cursor != 1 {
		t.Fatalf("cursor should start on the current model, got %d", m.picker.cursor)
	}
	if !strings.Contains(m.picker.view(80, 10), "● fake/a-model") {
		t.Fatal("current model should be marked")
	}
	typeText(m, "b-mo")
	if got := m.picker.visible(); len(got) != 1 || got[0] != "fake/b-model" {
		t.Fatalf("filter result = %v", got)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	if len(m.picker.visible()) != 2 {
		t.Fatalf("backspace should widen the filter, got %v", m.picker.visible())
	}
}

func TestPickerEscCancelsAndEmptyEnterIsIgnored(t *testing.T) {
	m, _ := newModel(t)
	openPicker(t, m, "")
	typeText(m, "nothing-matches")
	m.Update(press("enter"))
	if m.picker == nil || m.modelRef != "fake/m" {
		t.Fatal("enter with no match must keep the picker open and the model unchanged")
	}
	if !strings.Contains(m.View().Content, "no models match") {
		t.Fatal("should say nothing matches")
	}
	m.Update(press("esc"))
	if m.picker != nil || m.modelRef != "fake/m" {
		t.Fatal("esc should close without changing the model")
	}
}

func TestPickerForBareProviderAndKeysDontReachInput(t *testing.T) {
	m, _ := newModel(t)
	openPicker(t, m, "fake")
	typeText(m, "zz")
	if m.input.Value() != "" {
		t.Fatalf("typing in the picker leaked into the input: %q", m.input.Value())
	}
	m.Update(press("esc"))
	m.command("/model fake/other")
	if m.picker != nil || m.modelRef != "fake/other" {
		t.Fatal("a full provider/model still sets directly")
	}
}

func TestPickerShowsProviderProblems(t *testing.T) {
	m, _ := newModel(t)
	m.eng.Config.Provider["broken"] = config.Provider{Type: config.TypeOpenAICompat,
		Options: config.Options{BaseURL: "http://127.0.0.1:1"}}
	openPicker(t, m, "")
	if len(m.picker.problems) != 1 || !strings.Contains(m.View().Content, "broken:") {
		t.Fatalf("problems = %v", m.picker.problems)
	}
	if len(m.picker.visible()) != 2 {
		t.Fatal("a broken provider must not hide the working ones")
	}
}
