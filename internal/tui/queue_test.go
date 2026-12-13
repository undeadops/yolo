package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// runningModel is a model in the middle of a turn.
func runningModel(t *testing.T) *Model {
	t.Helper()
	m, _ := newModel(t)
	m.send = func(tea.Msg) {}
	m.cancel = func() {}
	m.running = true
	return m
}

func submit(m *Model, text string) {
	m.input.SetValue(text)
	m.Update(press("enter"))
}

func TestEnterWhileWorkingQueuesTheMessage(t *testing.T) {
	m := runningModel(t)
	before := len(m.blocks)
	submit(m, "also check the tests")

	if m.input.Value() != "" {
		t.Fatalf("the box is cleared: %q", m.input.Value())
	}
	if len(m.steerQ) != 1 || m.steerQ[0].text != "also check the tests" {
		t.Fatalf("queue = %+v", m.steerQ)
	}
	if got := m.steer.Take(); len(got) != 1 || got[0] != "also check the tests" {
		t.Fatalf("the engine's queue = %v", got)
	}
	if len(m.blocks) != before {
		t.Fatal("a queued message is not in the transcript until the model has it")
	}
	if got := plain(m.View().Content); !strings.Contains(got, "queued also check the tests") {
		t.Fatalf("the queue is shown above the input:\n%s", got)
	}
	if len(m.history.entries) != 1 || m.history.entries[0].text != "also check the tests" {
		t.Fatalf("it is recallable with up: %v", m.history.entries)
	}
}

func TestQueuedMessagesMoveToTheTranscriptWhenTheModelGetsThem(t *testing.T) {
	m := runningModel(t)
	submit(m, "first correction")
	submit(m, "second correction")
	submit(m, "third")
	m.Update(steeredMsg(2))

	var users []string
	for _, b := range m.blocks {
		if b.kind == blockUser {
			users = append(users, b.text)
		}
	}
	if strings.Join(users, "|") != "first correction|second correction" {
		t.Fatalf("delivered: %v", users)
	}
	if len(m.steerQ) != 1 || m.steerQ[0].text != "third" {
		t.Fatalf("the rest keep waiting: %+v", m.steerQ)
	}
}

func TestLeftoverQueueIsSentTogetherWhenTheTurnEnds(t *testing.T) {
	m := runningModel(t)
	submit(m, "one more thing")
	submit(m, "and another")

	_, cmd := m.Update(doneMsg{sessionID: "s1"})
	if cmd == nil || !m.busy() || !m.running {
		t.Fatal("the leftovers start the next turn")
	}
	if len(m.steerQ) != 0 {
		t.Fatal("the queue is empty once they are sent")
	}
	last := m.blocks[len(m.blocks)-1]
	if last.kind != blockUser || last.text != "one more thing\n\nand another" {
		t.Fatalf("sent as one message: %+v", last)
	}
	if left := m.steer.Take(); len(left) != 0 {
		t.Fatalf("not left behind in the engine's queue: %v", left)
	}
}

func TestACancelledTurnGivesQueuedMessagesBackToTheBox(t *testing.T) {
	m := runningModel(t)
	submit(m, "please also do X")
	m.input.SetValue("half typed")

	_, cmd := m.Update(doneMsg{err: context.Canceled})
	if cmd != nil && m.busy() {
		t.Fatal("a cancelled turn must not start another")
	}
	if got := m.input.Value(); got != "please also do X\nhalf typed" {
		t.Fatalf("box = %q", got)
	}
	if len(m.steerQ) != 0 {
		t.Fatal("nothing is left queued")
	}
	var told bool
	for _, b := range m.blocks {
		told = told || strings.Contains(b.text, "1 queued message went back to the prompt box")
	}
	if !told {
		t.Fatal("say what happened to the message")
	}
}

func TestAFailedTurnAlsoReturnsQueuedMessages(t *testing.T) {
	m := runningModel(t)
	submit(m, "retry with a smaller model")
	m.Update(doneMsg{err: context.DeadlineExceeded})
	if m.input.Value() != "retry with a smaller model" || m.busy() {
		t.Fatalf("box = %q, busy = %v", m.input.Value(), m.busy())
	}
}

func TestCommandsAndOtherBusyWorkKeepTheOldBehaviour(t *testing.T) {
	m := runningModel(t)
	submit(m, "/model")
	if m.input.Value() != "/model" || len(m.steerQ) != 0 {
		t.Fatalf("a command waits in the box: %q", m.input.Value())
	}

	m2, _ := newModel(t)
	m2.cancel = func() {} // busy with a consult or compaction, not a model turn
	submit(m2, "hello")
	if m2.input.Value() != "hello" || len(m2.steerQ) != 0 {
		t.Fatalf("not queued while a consult runs: %q", m2.input.Value())
	}
}

func TestQueuedPastesSurviveTheRoundTrip(t *testing.T) {
	m := runningModel(t)
	big := strings.Repeat("a long log line\n", 30)
	m.Update(tea.PasteMsg{Content: big})
	submit(m, "see this: "+m.input.Value())

	if got := m.steer.Take(); len(got) != 1 || !strings.Contains(got[0], "a long log line\na long log line") || strings.Contains(got[0], "[Pasted") {
		t.Fatalf("the model gets the full paste: %.100q", got)
	}
	if !strings.Contains(m.steerQ[0].text, "[Pasted text #1 +30 lines]") {
		t.Fatalf("the queue shows the placeholder: %q", m.steerQ[0].text)
	}
	m.Update(doneMsg{err: context.Canceled})
	if got := m.pastes.expand(m.input.Value()); !strings.Contains(got, "a long log line\na long log line") {
		t.Fatalf("returned to the box with its paste intact: %.100q", got)
	}
}

func TestLongQueuesAreSummarisedAndTheTranscriptShrinksToFit(t *testing.T) {
	m := runningModel(t)
	base := m.vp.Height()
	for _, s := range []string{"a", "b", "c", "d", "e"} {
		submit(m, s)
	}
	if got := plain(m.View().Content); !strings.Contains(got, "+2 more queued") || strings.Count(got, "queued ") < 3 {
		t.Fatalf("view:\n%s", got)
	}
	if m.vp.Height() != base-(maxQueueShown+1) {
		t.Fatalf("transcript height %d, was %d", m.vp.Height(), base)
	}
	m.Update(steeredMsg(5))
	if m.vp.Height() != base {
		t.Fatalf("the space comes back once they are delivered: %d vs %d", m.vp.Height(), base)
	}
}

func TestScrollKeysMoveTheTranscript(t *testing.T) {
	m, _ := newModel(t)
	for i := 0; i < 60; i++ {
		m.blocks = append(m.blocks, block{kind: blockNotice, text: "line"})
	}
	m.refresh()
	if !m.vp.AtBottom() {
		t.Fatal("starts following the latest")
	}
	if strings.Contains(plain(m.statusLine(100)), "scrolled up") {
		t.Fatal("no hint while at the bottom")
	}

	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp, Mod: tea.ModShift}))
	if m.vp.AtBottom() || m.vp.YOffset() == 0 {
		t.Fatal("shift+up scrolls back")
	}
	if got := plain(m.statusLine(100)); !strings.Contains(got, "scrolled up") || !strings.Contains(got, "ctrl+end latest") {
		t.Fatalf("status = %q", got)
	}
	y := m.vp.YOffset()
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown, Mod: tea.ModShift}))
	if m.vp.YOffset() <= y-scrollLines+1 {
		t.Fatalf("shift+down scrolls forward: %d -> %d", y, m.vp.YOffset())
	}

	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyHome, Mod: tea.ModCtrl}))
	if m.vp.YOffset() != 0 {
		t.Fatalf("ctrl+home goes to the top: %d", m.vp.YOffset())
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnd, Mod: tea.ModCtrl}))
	if !m.vp.AtBottom() || strings.Contains(plain(m.statusLine(100)), "scrolled up") {
		t.Fatal("ctrl+end returns to the latest")
	}

	// Scrolling does not disturb history recall or the input.
	m.history.add(histEntry{text: "earlier"})
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp, Mod: tea.ModShift}))
	if m.input.Value() != "" {
		t.Fatalf("shift+up must not recall history: %q", m.input.Value())
	}
}

func TestNewOutputKeepsFollowingOnlyWhenAtTheBottom(t *testing.T) {
	m, _ := newModel(t)
	for i := 0; i < 60; i++ {
		m.blocks = append(m.blocks, block{kind: blockNotice, text: "line"})
	}
	m.refresh()
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp, Mod: tea.ModShift}))
	y := m.vp.YOffset()
	m.blocks = append(m.blocks, block{kind: blockNotice, text: "new output"})
	m.refresh()
	if m.vp.YOffset() != y || m.vp.AtBottom() {
		t.Fatal("reading older output must not be yanked down by new output")
	}
}
