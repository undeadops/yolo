package tui

import (
	"context"
	"encoding/json"
	"errors"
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
	"charm.land/fantasy"

	"github.com/charmbracelet/x/ansi"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/engine"
	"github.com/undeadops/yolo/internal/mcp"
	"github.com/undeadops/yolo/internal/provider"
	"github.com/undeadops/yolo/internal/session"
	"github.com/undeadops/yolo/internal/tools"
)

// plain strips colors so tests can look for text.
func plain(s string) string { return ansi.Strip(s) }

// runCmd runs a command (expanding batches) and returns what it produced,
// leaving out spinner ticks.
func runCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		var out []tea.Msg
		for _, c := range msg {
			out = append(out, runCmd(c)...)
		}
		return out
	case tickMsg:
		return nil
	default:
		return []tea.Msg{msg}
	}
}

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
	for _, msg := range append(got, runCmd(cmd)...) {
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
	if !strings.Contains(plain(m.View().Content), "hi there") {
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
	msgs := make(chan tea.Msg, 1)
	a.Bind(func(msg tea.Msg) { msgs <- msg }) // like Program.Send: the UI loop handles it

	result := make(chan bool, 1)
	go func() {
		ok, _ := a.Approve(context.Background(), "bash", "ls")
		result <- ok
	}()
	select {
	case msg := <-msgs:
		m.Update(msg)
	case <-time.After(2 * time.Second):
		t.Fatal("approval prompt never appeared")
	}
	if view := plain(m.View().Content); !strings.Contains(view, "Allow bash?") {
		t.Fatalf("the prompt should be on screen:\n%s", view)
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
	msgs := make(chan tea.Msg, 1)
	a.Bind(func(msg tea.Msg) { msgs <- msg })

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := a.Approve(ctx, "bash", "rm -rf x")
		result <- err
	}()
	select {
	case msg := <-msgs:
		m.Update(msg)
	case <-time.After(2 * time.Second):
		t.Fatal("approval prompt never appeared")
	}
	if m.pending == nil {
		t.Fatal("prompt should be showing")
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
	for _, msg := range append(got, runCmd(cmd)...) {
		m.Update(msg)
	}
	id := m.sessionID

	fresh := New(m.eng, "", "fake/m")
	fresh.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fresh.command("/resume " + id)
	out := plain(fresh.vp.View())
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
	if !strings.Contains(plain(m.View().Content), "no model") {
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
	if view := plain(m.View().Content); !strings.Contains(view, "Select a model") || !strings.Contains(view, "fake/b-model") {
		t.Fatalf("view should show the picker:\n%s", view)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	m.Update(press("enter"))
	if m.picker != nil || m.modelRef != "fake/a-model" {
		t.Fatalf("picker=%v modelRef=%q", m.picker, m.modelRef)
	}
	if strings.Contains(plain(m.View().Content), "Select a model") {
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
	if !strings.Contains(plain(m.picker.view(80, 10)), "● fake/a-model") {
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
	if !strings.Contains(plain(m.View().Content), "no models match") {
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
	if len(m.picker.problems) != 1 || !strings.Contains(plain(m.View().Content), "broken:") {
		t.Fatalf("problems = %v", m.picker.problems)
	}
	if len(m.picker.visible()) != 2 {
		t.Fatal("a broken provider must not hide the working ones")
	}
}

func TestToolCallsCollapse(t *testing.T) {
	blocks := []block{
		{kind: blockUser, text: "go"},
		{kind: blockTool, text: "read_file {}"},
		{kind: blockTool, text: "grep {}"},
		{kind: blockAssistant, text: "found it"},
		{kind: blockTool, text: "bash {}"},
	}
	var md mdCache
	collapsed := plain(render(blocks, renderOpts{width: 60, md: &md}))
	if !strings.Contains(collapsed, "+ 2 tools") || !strings.Contains(collapsed, "+ 1 tool") || strings.Contains(collapsed, "read_file") {
		t.Fatalf("collapsed view wrong:\n%s", collapsed)
	}
	running := plain(render(blocks, renderOpts{width: 60, busy: true, md: &md}))
	if !strings.Contains(running, "+ 2 tools") || !strings.Contains(running, "⋮ 1 tool") {
		t.Fatalf("only the last group should show as running:\n%s", running)
	}
	expanded := plain(render(blocks, renderOpts{width: 60, showTools: true, md: &md}))
	if !strings.Contains(expanded, "read_file {}") || !strings.Contains(expanded, "bash {}") {
		t.Fatalf("expanded view should list calls:\n%s", expanded)
	}
}

func TestMarkdownIsRendered(t *testing.T) {
	var md mdCache
	out := md.render("Use **bold** and `code`.\n\n- one\n- two", 60)
	if strings.Contains(plain(out), "**") || strings.Contains(plain(out), "`") {
		t.Fatalf("markdown markers should be gone: %q", plain(out))
	}
	if !strings.Contains(out, "\x1b[") {
		t.Fatal("expected styling")
	}
	if !strings.Contains(plain(out), "bold") || !strings.Contains(plain(out), "two") {
		t.Fatalf("content lost: %q", plain(out))
	}
	if strings.HasPrefix(out, "\n") || strings.HasSuffix(out, "\n") {
		t.Fatal("margins should be trimmed")
	}
	if again := md.render("Use **bold** and `code`.\n\n- one\n- two", 60); again != out {
		t.Fatal("cached render should be identical")
	}
}

func TestToggleToolsKey(t *testing.T) {
	m, _ := newModel(t)
	m.blocks = []block{{kind: blockTool, text: "read_file {}"}}
	m.refresh()
	if strings.Contains(plain(m.vp.View()), "read_file") {
		t.Fatal("tools start collapsed")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: 't', Mod: tea.ModCtrl}))
	if !strings.Contains(plain(m.vp.View()), "read_file {}") {
		t.Fatal("ctrl+t should show tool details")
	}
	m.command("/tools")
	if strings.Contains(plain(m.vp.View()), "read_file") {
		t.Fatal("/tools should toggle back")
	}
}

func TestFormatTokens(t *testing.T) {
	for n, want := range map[int]string{999: "999", 1000: "1.0K", 64265: "64.3K", 1_260_000: "1.3M"} {
		if got := formatTokens(n); got != want {
			t.Errorf("formatTokens(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestStatusLineShowsContextAndSpinner(t *testing.T) {
	m, _ := newModel(t)
	if strings.Contains(plain(m.statusLine(80)), "esc interrupt") {
		t.Fatal("idle status must not show interrupt")
	}
	m.eng.Config.Provider["fake"] = config.Provider{
		Type: config.TypeOpenAICompat, Options: m.eng.Config.Provider["fake"].Options,
		Models: map[string]config.Model{"m": {ContextTokens: 200000}},
	}
	m.ctxTokens = 64265
	if got := plain(m.statusLine(80)); !strings.Contains(got, "64.3K (32%)") {
		t.Fatalf("status = %q", got)
	}
	m.cancel = func() {}
	first := m.spinner()
	m.Update(tickMsg{})
	if m.spinner() == first {
		t.Fatal("tick should move the spinner")
	}
	if got := plain(m.statusLine(80)); !strings.Contains(got, "esc interrupt") {
		t.Fatalf("busy status = %q", got)
	}
	delete(m.eng.Config.Provider["fake"].Models, "m")
	if got := plain(m.statusLine(80)); !strings.Contains(got, "64.3K") || strings.Contains(got, "%") {
		t.Fatalf("without a known window only tokens show: %q", got)
	}
}

func TestContextTokensUpdateOnDone(t *testing.T) {
	m, _ := newModel(t)
	var got []tea.Msg
	m.send = func(msg tea.Msg) { got = append(got, msg) }
	m.input.SetValue("hello")
	_, cmd := m.Update(press("enter"))
	for _, msg := range append(got, runCmd(cmd)...) {
		m.Update(msg)
	}
	if m.ctxTokens <= 0 {
		t.Fatalf("context should be measured after a turn, got %d", m.ctxTokens)
	}
	id := m.sessionID
	m.command("/new")
	if m.ctxTokens != 0 {
		t.Fatal("/new resets the meter")
	}
	m.command("/resume " + id)
	if m.ctxTokens <= 0 {
		t.Fatal("resuming should estimate the session's size")
	}
}

func TestTickIgnoredWhenIdleAndRendersDirtyText(t *testing.T) {
	m, _ := newModel(t)
	if _, cmd := m.Update(tickMsg{}); cmd != nil {
		t.Fatal("idle model must stop ticking")
	}
	m.cancel = func() {}
	m.Update(textMsg("streamed words"))
	if strings.Contains(plain(m.vp.View()), "streamed words") {
		t.Fatal("text should wait for the next tick")
	}
	if _, cmd := m.Update(tickMsg{}); cmd == nil {
		t.Fatal("busy model keeps ticking")
	}
	if !strings.Contains(plain(m.vp.View()), "streamed words") {
		t.Fatal("tick should draw pending text")
	}
}

func TestAccentIsGreenAndErrorsStayRed(t *testing.T) {
	var md mdCache
	user := render([]block{{kind: blockUser, text: "hi"}}, renderOpts{width: 40, md: &md})
	failure := render([]block{{kind: blockError, text: "boom"}}, renderOpts{width: 40, md: &md})
	// 24-bit foreground codes for #6f9f82 and #e06c75.
	if !strings.Contains(user, "38;2;111;159;130") || strings.Contains(user, "38;2;224;108;117") {
		t.Fatalf("user bar should be green, not red: %q", user)
	}
	if !strings.Contains(failure, "38;2;224;108;117") {
		t.Fatalf("error bar should stay red: %q", failure)
	}
}

func ask(t *testing.T, m *Model, q string, options ...string) (*Approver, chan tools.Answer) {
	t.Helper()
	a := NewApprover()
	msgs := make(chan tea.Msg, 1)
	a.Bind(func(msg tea.Msg) { msgs <- msg })
	answers := make(chan tools.Answer, 1)
	go func() {
		ans, _ := a.Ask(context.Background(), q, options)
		answers <- ans
	}()
	select {
	case msg := <-msgs:
		m.Update(msg)
	case <-time.After(2 * time.Second):
		t.Fatal("question never reached the UI")
	}
	if m.question == nil {
		t.Fatal("question should be showing")
	}
	return a, answers
}

func wait(t *testing.T, answers chan tools.Answer) tools.Answer {
	t.Helper()
	select {
	case ans := <-answers:
		return ans
	case <-time.After(2 * time.Second):
		t.Fatal("no answer delivered")
	}
	return tools.Answer{}
}

func TestQuestionPickOptionWithArrowsAndEnter(t *testing.T) {
	m, _ := newModel(t)
	_, answers := ask(t, m, "Which wedge?", "Tour", "Forged")
	view := plain(m.View().Content)
	for _, want := range []string{"Question", "Which wedge?", "1. Tour", "2. Forged", "Type my own answer"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
	if !strings.Contains(plain(m.statusLine(100)), "asking you a question") {
		t.Fatal("status should say a question is open")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	m.Update(press("enter"))
	if got := wait(t, answers); got.Text != "Forged" || got.Dismissed {
		t.Fatalf("answer = %+v", got)
	}
	if m.question != nil {
		t.Fatal("question should be closed")
	}
	last := m.blocks[len(m.blocks)-1]
	if last.kind != blockQuestion || !strings.Contains(last.text, "Which wedge?") || !strings.HasSuffix(last.text, "Forged") {
		t.Fatalf("exchange not recorded: %+v", last)
	}
}

func TestQuestionNumberKeyPicksDirectly(t *testing.T) {
	m, _ := newModel(t)
	_, answers := ask(t, m, "Pick", "one", "two", "three")
	m.Update(press("9")) // out of range: ignored
	if m.question == nil {
		t.Fatal("an out-of-range number must not answer")
	}
	m.Update(press("3"))
	if got := wait(t, answers); got.Text != "three" {
		t.Fatalf("answer = %+v", got)
	}
}

func TestQuestionTypeOwnAnswer(t *testing.T) {
	m, _ := newModel(t)
	_, answers := ask(t, m, "Which?", "a", "b")
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp})) // wraps to "type my own"
	m.Update(press("enter"))
	if !m.question.typing {
		t.Fatal("selecting the last entry should switch to typing")
	}
	typeText(m, "something else")
	m.Update(press("enter"))
	if got := wait(t, answers); got.Text != "something else" {
		t.Fatalf("answer = %+v", got)
	}
	if m.input.Value() != "" {
		t.Fatal("the prompt box should be cleared")
	}
}

func TestQuestionWithoutOptionsGoesStraightToTyping(t *testing.T) {
	m, _ := newModel(t)
	_, answers := ask(t, m, "Name?")
	if !m.question.typing {
		t.Fatal("no options means free text")
	}
	m.Update(press("enter")) // empty answer is ignored
	if m.question == nil {
		t.Fatal("an empty answer must not close the question")
	}
	typeText(m, "Ada")
	m.Update(press("enter"))
	if got := wait(t, answers); got.Text != "Ada" {
		t.Fatalf("answer = %+v", got)
	}
}

func TestQuestionEscSkipsOrGoesBack(t *testing.T) {
	m, _ := newModel(t)
	_, answers := ask(t, m, "Pick", "a")
	m.Update(press("enter")) // selects "a"? cursor 0 is the option
	if got := wait(t, answers); got.Text != "a" {
		t.Fatalf("sanity: %+v", got)
	}

	// typing mode with choices: esc returns to the choices, a second esc skips.
	_, answers = ask(t, m, "Pick", "a")
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	m.Update(press("enter"))
	if !m.question.typing {
		t.Fatal("expected typing mode")
	}
	m.Update(press("esc"))
	if m.question == nil || m.question.typing {
		t.Fatal("esc in typing mode should go back to the choices")
	}
	m.Update(press("esc"))
	if got := wait(t, answers); !got.Dismissed {
		t.Fatalf("esc on the choices skips: %+v", got)
	}
	if last := m.blocks[len(m.blocks)-1]; !strings.Contains(last.text, "(skipped)") {
		t.Fatalf("skip not recorded: %+v", last)
	}

	// free-text question: esc skips right away.
	_, answers = ask(t, m, "Name?")
	m.Update(press("esc"))
	if got := wait(t, answers); !got.Dismissed {
		t.Fatalf("got %+v", got)
	}
}

func TestQuestionCancelledByTurnEnd(t *testing.T) {
	m, _ := newModel(t)
	a := NewApprover()
	msgs := make(chan tea.Msg, 1)
	a.Bind(func(msg tea.Msg) { msgs <- msg })
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { _, err := a.Ask(ctx, "q", []string{"a"}); errc <- err }()
	m.Update(<-msgs)
	cancel()
	if err := <-errc; err == nil {
		t.Fatal("cancelling the turn must release a waiting question")
	}
	m.Update(doneMsg{err: context.Canceled})
	if m.question != nil {
		t.Fatal("a finished turn closes its question")
	}
}

func TestQuestionBlockRenders(t *testing.T) {
	var md mdCache
	out := plain(render([]block{{kind: blockQuestion, text: "Which?\nTour"}}, renderOpts{width: 40, md: &md}))
	if !strings.Contains(out, "Which?") || !strings.Contains(out, "Tour") {
		t.Fatalf("out = %q", out)
	}
}

// mcpFixture builds a manager over in-process servers that fail on demand.
type mcpFixture struct {
	mu      sync.Mutex
	failing map[string]bool
	servers map[string]config.MCPServer
}

func (f *mcpFixture) manager(t *testing.T) *mcp.Manager {
	t.Helper()
	m := mcp.NewManager(f.servers, nil, mcp.Options{
		Transport: func(name string, _ config.MCPServer) (mcpsdk.Transport, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.failing[name] {
				return nil, errors.New(name + " is down")
			}
			client, server := mcpsdk.NewInMemoryTransports()
			srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "fake", Version: "1"}, nil)
			mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "ping", Description: "answers pong"},
				func(context.Context, *mcpsdk.CallToolRequest, struct{}) (*mcpsdk.CallToolResult, any, error) {
					return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "pong"}}}, nil, nil
				})
			_, err := srv.Connect(context.Background(), server, nil)
			return client, err
		},
		Source: func() (map[string]config.MCPServer, error) { return f.servers, nil },
	})
	t.Cleanup(m.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	m.Start(ctx)
	m.Wait(ctx)
	return m
}

func remoteServer() config.MCPServer {
	return config.MCPServer{Type: config.MCPRemote, URL: "http://x.example/mcp"}
}

func lastNotice(t *testing.T, m *Model) string {
	t.Helper()
	last := m.blocks[len(m.blocks)-1]
	if last.kind != blockNotice {
		t.Fatalf("expected a notice, got %+v", last)
	}
	return last.text
}

func TestMCPCommandListsAndShowsDetails(t *testing.T) {
	m, _ := newModel(t)
	m.eng.MCP = mcp.NewManager(nil, nil, mcp.Options{})
	m.command("/mcp")
	if got := lastNotice(t, m); !strings.Contains(got, "no MCP servers configured") || !strings.Contains(got, "/mcp reload") {
		t.Fatalf("empty hint = %q", got)
	}

	f := &mcpFixture{failing: map[string]bool{"down": true}, servers: map[string]config.MCPServer{"up": remoteServer(), "down": remoteServer()}}
	m.eng.MCP = f.manager(t)

	m.command("/mcp")
	got := lastNotice(t, m)
	if !strings.Contains(got, "up: connected, 1 tools") || !strings.Contains(got, "down: failed: down is down") {
		t.Fatalf("list = %q", got)
	}
	m.command("/mcp up")
	got = lastNotice(t, m)
	for _, want := range []string{"state:     connected", "up_ping: answers pong", "server:    fake 1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("detail missing %q:\n%s", want, got)
		}
	}
	m.command("/mcp nosuch")
	if got := lastNotice(t, m); !strings.Contains(got, `no MCP server named "nosuch"`) {
		t.Fatalf("got %q", got)
	}
}

func TestMCPReloadAndRestartCommands(t *testing.T) {
	m, _ := newModel(t)
	f := &mcpFixture{failing: map[string]bool{"flaky": true}, servers: map[string]config.MCPServer{"flaky": remoteServer()}}
	m.eng.MCP = f.manager(t)

	f.mu.Lock()
	f.failing["flaky"] = false
	f.servers["fresh"] = remoteServer() // as if added with `yolo mcp add` elsewhere
	f.mu.Unlock()

	cmd := m.command("/mcp reload")
	if !strings.Contains(lastNotice(t, m), "reloading") || cmd == nil {
		t.Fatal("reload should announce itself and return a command")
	}
	msgs := runCmd(cmd)
	if len(msgs) != 1 {
		t.Fatalf("msgs = %v", msgs)
	}
	m.Update(msgs[0])
	got := lastNotice(t, m)
	if !strings.Contains(got, "fresh: added, 1 tools") || !strings.Contains(got, "flaky: retried, tools 0 → 1") {
		t.Fatalf("reload report = %q", got)
	}

	cmd = m.command("/mcp restart fresh")
	m.Update(runCmd(cmd)[0])
	if got := lastNotice(t, m); !strings.Contains(got, "fresh: restarted, 1 tools") {
		t.Fatalf("restart report = %q", got)
	}
	if m.command("/mcp restart"); !strings.Contains(lastNotice(t, m), "usage: /mcp restart NAME") {
		t.Fatal("restart needs a name")
	}
	cmd = m.command("/mcp restart ghost")
	m.Update(runCmd(cmd)[0])
	if last := m.blocks[len(m.blocks)-1]; last.kind != blockError || !strings.Contains(last.text, "ghost") {
		t.Fatalf("unknown server should be an error: %+v", last)
	}
}

func TestStatusBarShowsMCPHealth(t *testing.T) {
	m, _ := newModel(t)
	if strings.Contains(plain(m.statusLine(100)), "MCP") {
		t.Fatal("no indicator without servers")
	}
	f := &mcpFixture{failing: map[string]bool{"b": true}, servers: map[string]config.MCPServer{"a": remoteServer(), "b": remoteServer()}}
	m.eng.MCP = f.manager(t)
	if got := plain(m.statusLine(100)); !strings.Contains(got, "MCP 1/2") {
		t.Fatalf("status = %q", got)
	}
	f.mu.Lock()
	f.failing["b"] = false
	f.mu.Unlock()
	m.eng.MCP.Reload(context.Background())
	if got := plain(m.statusLine(100)); !strings.Contains(got, "MCP 2/2") {
		t.Fatalf("status after reload = %q", got)
	}
}

func TestStatusBarUsesServerReportedWindow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"m","max_model_len":200000}]}`)
	}))
	defer srv.Close()
	m, _ := newModel(t)
	m.eng.Config.Provider["fake"] = config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL}}
	m.eng.Models = provider.NewCatalog()
	redraw := make(chan struct{}, 2)
	m.eng.Models.SetOnUpdate(func() { redraw <- struct{}{} })
	m.ctxTokens = 64265

	if got := plain(m.statusLine(80)); strings.Contains(got, "%") {
		t.Fatalf("no percentage before the window is known: %q", got)
	}
	select {
	case <-redraw:
	case <-time.After(5 * time.Second):
		t.Fatal("window lookup never finished")
	}
	if got := plain(m.statusLine(80)); !strings.Contains(got, "64.3K (32%)") {
		t.Fatalf("status = %q", got)
	}
}

func TestCompactCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "You compress a conversation") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"s","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"SUMMARY"}}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	m, _ := newModel(t)
	m.eng.Config.Provider["fake"] = config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL}}
	m.eng.Models = provider.NewCatalog()
	m.eng.Models.Seed("fake", nil)

	if m.command("/compact"); !strings.Contains(lastNotice(t, m), "nothing to compact yet") {
		t.Fatal("no session, nothing to do")
	}

	id, _ := m.eng.Store.Create("fake/m", m.eng.Workspace.Root, "first")
	m.sessionID = id
	one := []fantasy.Message{fantasy.NewUserMessage("only turn"), {Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: "reply"}}}}
	m.eng.Store.Append(id, "fake/m", one)
	cmd := m.command("/compact")
	m.Update(runCmd(cmd)[0])
	if last := m.blocks[len(m.blocks)-1]; last.kind != blockError || !strings.Contains(last.text, "nothing to compact") {
		t.Fatalf("a single turn cannot be compacted: %+v", last)
	}

	for i := 0; i < 3; i++ {
		m.eng.Store.Append(id, "fake/m", []fantasy.Message{
			fantasy.NewUserMessage(fmt.Sprintf("turn %d", i+2)),
			{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: strings.Repeat("x", 4000)}}},
		})
	}
	cmd = m.command("/compact")
	if !m.busy() || !strings.Contains(lastNotice(t, m), "summarizing") {
		t.Fatal("compaction should look busy and cancellable while it runs")
	}
	msgs := runCmd(cmd)
	if len(msgs) != 1 {
		t.Fatalf("msgs = %v", msgs)
	}
	m.Update(msgs[0])
	if m.busy() {
		t.Fatal("done")
	}
	if got := lastNotice(t, m); !strings.Contains(got, "summarized 6 earlier messages") {
		t.Fatalf("notice = %q", got)
	}
	if m.ctxTokens <= 0 || m.ctxTokens > 2000 {
		t.Fatalf("the meter should drop to the compacted size, got %d", m.ctxTokens)
	}

	m.modelRef = ""
	m.sessionID = id
	if m.command("/compact"); !strings.Contains(lastNotice(t, m), "no model selected") {
		t.Fatal("needs a model to summarize with")
	}
}

// oracleServer answers every chat request with a fixed reply and records the model asked.
func oracleServer(t *testing.T, answer string, models *[]string, fail *bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if fail != nil && *fail {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		var req struct {
			Model string `json:"model"`
		}
		json.Unmarshal(b, &req)
		*models = append(*models, req.Model)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"o","object":"chat.completion","model":"x","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%q}}]}`, answer)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestConsultCommandParsing(t *testing.T) {
	m, _ := newModel(t)
	m.eng.Config.Provider["big"] = config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: "http://127.0.0.1:1"}}

	if cmd := m.command("/consult"); cmd != nil || !strings.Contains(lastNotice(t, m), "usage: /consult") {
		t.Fatal("a bare /consult explains itself")
	}
	if cmd := m.command("/consult why is it slow?"); cmd != nil || !strings.Contains(lastNotice(t, m), "no consultant configured") {
		t.Fatalf("without a configured consultant a question alone cannot go anywhere: %q", lastNotice(t, m))
	}
	if cmd := m.command("/consult big/oracle"); cmd != nil || !strings.Contains(lastNotice(t, m), "usage: /consult") {
		t.Fatal("a model with no question is incomplete")
	}

	for in, want := range map[string][2]string{
		"big/oracle why is it slow?":    {"big/oracle", "why is it slow?"},
		"nosuch/model what about this?": {"", "nosuch/model what about this?"}, // not a known provider: part of the question
		"plain question":                {"", "plain question"},
	} {
		if model, q := m.splitConsultArgs(in); model != want[0] || q != want[1] {
			t.Errorf("%q -> %q, %q; want %q, %q", in, model, q, want[0], want[1])
		}
	}
	m.eng.Config.Agents = map[string]config.Agent{config.ConsultAgent: {Model: "big/default"}}
	if model, q := m.splitConsultArgs("plain question"); model != "big/default" || q != "plain question" {
		t.Fatalf("the configured consultant is the default: %q %q", model, q)
	}
	if model, _ := m.splitConsultArgs("big/other q"); model != "big/other" {
		t.Fatalf("an explicit model wins: %q", model)
	}
}

func TestConsultCommandRunsAndShowsTheAnswer(t *testing.T) {
	var asked []string
	srv := oracleServer(t, "Use a **buffered** channel.", &asked, nil)
	m, _ := newModel(t)
	m.eng.Config.Provider["big"] = config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL}}
	m.eng.Config.Agents = map[string]config.Agent{config.ConsultAgent: {Model: "big/oracle"}}
	m.eng.Models = provider.NewCatalog()
	m.eng.Models.Seed("big", nil)

	cmd := m.command("/consult how should workers report back?")
	if !m.busy() || !strings.Contains(lastNotice(t, m), "asking big/oracle") {
		t.Fatal("the consultation should look busy and cancellable")
	}
	for _, msg := range runCmd(cmd) {
		m.Update(msg)
	}
	if m.busy() {
		t.Fatal("done")
	}
	if len(asked) != 1 || asked[0] != "oracle" {
		t.Fatalf("the consultant was asked as %v", asked)
	}
	last := m.blocks[len(m.blocks)-1]
	if last.kind != blockConsult || !strings.HasPrefix(last.text, "big/oracle\nhow should workers report back?\n") {
		t.Fatalf("block = %+v", last)
	}
	if m.sessionID == "" || m.ctxTokens <= 0 {
		t.Fatalf("the exchange should be in the session: %q %d", m.sessionID, m.ctxTokens)
	}
	view := plain(m.vp.View())
	if !strings.Contains(view, "consulted big/oracle") || !strings.Contains(view, "buffered") || strings.Contains(view, "**") {
		t.Fatalf("view = %s", view)
	}
	if msgs, _ := m.eng.Store.Messages(m.sessionID); len(msgs) != 2 {
		t.Fatalf("stored = %d messages", len(msgs))
	}

	// An explicit model overrides the configured one.
	for _, msg := range runCmd(m.command("/consult big/bigger one more thing")) {
		m.Update(msg)
	}
	if len(asked) != 2 || asked[1] != "bigger" {
		t.Fatalf("asked = %v", asked)
	}
}

func TestConsultCommandFailureAndCancel(t *testing.T) {
	var asked []string
	failing := true
	srv := oracleServer(t, "x", &asked, &failing)
	m, _ := newModel(t)
	m.eng.Config.Provider["big"] = config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL}}
	m.eng.Config.Agents = map[string]config.Agent{config.ConsultAgent: {Model: "big/oracle"}}
	m.eng.Models = provider.NewCatalog()
	m.eng.Models.Seed("big", nil)

	m.Update(consultDone{err: fmt.Errorf("oracle down")})
	if last := m.blocks[len(m.blocks)-1]; last.kind != blockError || !strings.Contains(last.text, "consult: oracle down") {
		t.Fatalf("last = %+v", last)
	}
	m.Update(consultDone{err: context.Canceled})
	if !strings.Contains(lastNotice(t, m), "consultation cancelled") {
		t.Fatal("cancel should be acknowledged")
	}
}

func TestAgentsCommand(t *testing.T) {
	m, _ := newModel(t)
	m.command("/agents")
	if got := lastNotice(t, m); !strings.Contains(got, "no agents configured") || !strings.Contains(got, `"consult"`) {
		t.Fatalf("empty hint = %q", got)
	}

	m.eng.Config.Provider["big"] = config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: "http://x"}}
	m.eng.Config.Agents = map[string]config.Agent{
		"consult":  {Model: "big/oracle"},
		"explorer": {Model: "fake/small", Description: "finds code"},
		"builder":  {Model: "big/maker", Tools: config.ToolsAll, Trust: true},
	}
	m.command("/agents")
	got := lastNotice(t, m)
	for _, want := range []string{
		"builder → big/maker · read/write/shell · trusted",
		"consult → big/oracle · asks first",
		"explorer → fake/small · read-only · same provider, no prompt · finds code",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Index(got, "builder") > strings.Index(got, "consult") || strings.Index(got, "consult") > strings.Index(got, "explorer") {
		t.Fatalf("agents should be sorted by name:\n%s", got)
	}
}

func TestStatusLineSaysWhenTheModelIsSlowToAnswer(t *testing.T) {
	m, _ := newModel(t)
	now := time.Now()
	m.now = func() time.Time { return now }
	m.cancel = func() {}

	m.Update(waitMsg(true))
	if got := plain(m.statusLine(100)); strings.Contains(got, "waiting") || !strings.Contains(got, "esc interrupt") {
		t.Fatalf("right after asking, just the usual status: %q", got)
	}
	now = now.Add(5 * time.Second)
	if got := plain(m.statusLine(100)); !strings.Contains(got, "waiting for the model 5s") || strings.Contains(got, "loading") || !strings.Contains(got, "esc interrupt") {
		t.Fatalf("after a few seconds it counts: %q", got)
	}
	now = now.Add(20 * time.Second)
	if got := plain(m.statusLine(100)); !strings.Contains(got, "waiting for the model 25s") || !strings.Contains(got, "may still be loading") {
		t.Fatalf("after a while it says why: %q", got)
	}

	m.Update(waitMsg(false))
	if got := plain(m.statusLine(100)); strings.Contains(got, "waiting") {
		t.Fatalf("the first reply clears it: %q", got)
	}

	m.Update(waitMsg(true))
	now = now.Add(time.Minute)
	m.Update(doneMsg{})
	m.cancel = func() {}
	if got := plain(m.statusLine(100)); strings.Contains(got, "waiting") {
		t.Fatalf("a finished turn clears it: %q", got)
	}
}

func TestStatusLineShowsTheServersExplanationForASlowWait(t *testing.T) {
	m, _ := newModel(t)
	now := time.Now()
	m.now = func() time.Time { return now }
	m.cancel = func() {}

	m.Update(waitMsg(true))
	now = now.Add(4 * time.Second)
	m.Update(waitHintMsg("the server is loading big (21.6 GB, load takes about 7s)"))
	if got := plain(m.statusLine(140)); !strings.Contains(got, "waiting for the model 4s · the server is loading big (21.6 GB, load takes about 7s)") || strings.Contains(got, "may still be loading") {
		t.Fatalf("the server's own words replace the guess: %q", got)
	}

	m.Update(waitMsg(false))
	m.Update(waitHintMsg("late")) // arrives after the answer
	m.Update(waitMsg(true))
	now = now.Add(12 * time.Second)
	if got := plain(m.statusLine(140)); strings.Contains(got, "late") || !strings.Contains(got, "may still be loading") {
		t.Fatalf("a hint for an old wait is dropped, and with none the generic guess shows: %q", got)
	}
	m.Update(waitHintMsg("")) // the server had nothing to add
	if got := plain(m.statusLine(140)); !strings.Contains(got, "may still be loading") {
		t.Fatalf("an empty hint keeps the guess: %q", got)
	}
}

func TestFormatContextReport(t *testing.T) {
	out := formatContextReport(engine.ContextReport{
		Window: 100000, Overhead: 3000, Messages: 47000, MessageCount: 20, ToolResults: 30000, PrunedResults: 4,
		PruneAtPercent: 60, CompactAtPct: 80, HasUsage: true, CacheRead: 40000, CacheCold: true, SinceLastTurn: 2 * time.Hour,
	})
	for _, want := range []string{"50.0K of 100.0K (50%)", "4 pruned", "40.0K cache read", "likely expired (idle 2h0m0s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
