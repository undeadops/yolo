package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/fantasy"
)

func arrow(code rune) tea.KeyPressMsg { return tea.KeyPressMsg(tea.Key{Code: code}) }

func up(m *Model)   { m.Update(arrow(tea.KeyUp)) }
func down(m *Model) { m.Update(arrow(tea.KeyDown)) }

func withHistory(m *Model, texts ...string) {
	for _, t := range texts {
		m.history.add(histEntry{text: t})
	}
}

func TestUpArrowStepsBackThroughInputsAndDownComesForward(t *testing.T) {
	m, _ := newModel(t)
	withHistory(m, "first", "second", "third")

	up(m)
	if m.input.Value() != "third" {
		t.Fatalf("up from an empty box shows the latest: %q", m.input.Value())
	}
	up(m)
	up(m)
	if m.input.Value() != "first" {
		t.Fatalf("%q", m.input.Value())
	}
	up(m)
	if m.input.Value() != "first" {
		t.Fatalf("at the oldest, up stays: %q", m.input.Value())
	}
	down(m)
	if m.input.Value() != "second" {
		t.Fatalf("%q", m.input.Value())
	}
	down(m)
	down(m)
	if m.input.Value() != "" {
		t.Fatalf("past the newest the box is empty again: %q", m.input.Value())
	}
	down(m)
	if m.input.Value() != "" {
		t.Fatal("down with nothing to go to does nothing")
	}
}

func TestWhatYouWereTypingComesBackAfterBrowsing(t *testing.T) {
	m, _ := newModel(t)
	withHistory(m, "old one", "old two")
	m.input.SetValue("half a thought")
	up(m)
	if m.input.Value() != "old two" {
		t.Fatalf("%q", m.input.Value())
	}
	up(m)
	down(m)
	down(m)
	if m.input.Value() != "half a thought" {
		t.Fatalf("the draft should return: %q", m.input.Value())
	}
}

func TestArrowsMoveTheCursorInsideAMultiLineInput(t *testing.T) {
	m, _ := newModel(t)
	withHistory(m, "earlier")
	m.input.SetValue("line one\nline two\nline three") // the cursor ends on the last line

	up(m)
	if m.input.Value() != "line one\nline two\nline three" || m.input.Line() != 1 {
		t.Fatalf("up inside text moves the cursor (line %d, %q)", m.input.Line(), m.input.Value())
	}
	up(m)
	if m.input.Line() != 0 || m.input.Value() == "earlier" {
		t.Fatalf("still moving the cursor (line %d)", m.input.Line())
	}
	up(m)
	if m.input.Value() != "earlier" {
		t.Fatalf("at the top row, up recalls: %q", m.input.Value())
	}

	// A recalled multi-line input starts with the cursor at the top, so up keeps going back.
	withHistory(m, "multi\nline\nentry")
	m.history.pos = len(m.history.entries)
	m.input.Reset()
	up(m)
	if m.input.Value() != "multi\nline\nentry" || m.input.Line() != 0 {
		t.Fatalf("recalled with the cursor at the top: line %d %q", m.input.Line(), m.input.Value())
	}
	up(m)
	if m.input.Value() != "earlier" {
		t.Fatalf("a second up goes further back: %q", m.input.Value())
	}
}

func TestHistoryLimitDuplicatesAndOff(t *testing.T) {
	m, _ := newModel(t)
	for i := 0; i < 40; i++ {
		withHistory(m, fmt.Sprintf("input %d", i))
	}
	if len(m.history.entries) != 25 {
		t.Fatalf("default size is 25, got %d", len(m.history.entries))
	}
	if m.history.entries[0].text != "input 15" || m.history.entries[24].text != "input 39" {
		t.Fatalf("the newest are kept: %q … %q", m.history.entries[0].text, m.history.entries[24].text)
	}
	withHistory(m, "input 39", "input 39")
	if len(m.history.entries) != 25 {
		t.Fatal("a repeat of the latest is not added again")
	}
	withHistory(m, "   ", "")
	if len(m.history.entries) != 25 {
		t.Fatal("blank input is not recorded")
	}

	for configured, want := range map[int]int{0: 25, 5: 5, 100: 100, -1: 0, -9: 0} {
		if got := historyLimit(configured); got != want {
			t.Errorf("historySize %d -> %d, want %d", configured, got, want)
		}
	}
	off := inputHistory{limit: 0}
	off.add(histEntry{text: "x"})
	if _, ok := off.back(histEntry{}); ok || len(off.entries) != 0 {
		t.Fatal("with history off nothing is kept or recalled")
	}
}

func TestSubmittingRecordsInputsIncludingCommands(t *testing.T) {
	m, _ := newModel(t)
	m.send = func(tea.Msg) {}
	m.input.SetValue("hello there")
	m.Update(press("enter"))
	m.cancel = nil // pretend the turn ended
	m.input.SetValue("/help")
	m.Update(press("enter"))
	got := []string{}
	for _, e := range m.history.entries {
		got = append(got, e.text)
	}
	if strings.Join(got, "|") != "hello there|/help" {
		t.Fatalf("history = %v", got)
	}
	if m.history.pos != len(m.history.entries) {
		t.Fatal("after sending, the next up starts from the newest")
	}
	up(m)
	if m.input.Value() != "/help" {
		t.Fatalf("%q", m.input.Value())
	}
}

func TestARefusedSubmitIsNotRecorded(t *testing.T) {
	m, _ := newModel(t)
	m.modelRef = "" // nothing to send to
	m.input.SetValue("hello")
	m.Update(press("enter"))
	if len(m.history.entries) != 0 {
		t.Fatalf("a message that was not sent stays in the box and out of history: %v", m.history.entries)
	}
}

func TestRecalledPastesExpandAgain(t *testing.T) {
	m, _ := newModel(t)
	m.send = func(tea.Msg) {}
	big := strings.Repeat("line of a log file\n", 30)
	m.Update(tea.PasteMsg{Content: big})
	m.input.SetValue("why does this fail? " + m.input.Value())
	typed := m.input.Value()
	if !strings.Contains(typed, "[Pasted text #1 +30 lines]") {
		t.Fatalf("the paste should be a placeholder: %q", typed)
	}
	m.Update(press("enter")) // sent; the stored pastes are forgotten
	m.cancel = nil
	if len(m.pastes.items) != 0 {
		t.Fatal("sending forgets the pastes")
	}

	up(m)
	if m.input.Value() != typed {
		t.Fatalf("recalled as typed, placeholder and all: %q", m.input.Value())
	}
	if got := m.pastes.expand(m.input.Value()); !strings.Contains(got, "line of a log file\nline of a log file") || strings.Contains(got, "[Pasted") {
		t.Fatalf("the paste is back behind its placeholder: %.120q", got)
	}
}

func TestImagePlaceholdersAreLeftOutOfRecalledInput(t *testing.T) {
	var h inputHistory = inputHistory{limit: 5}
	h.add(histEntry{text: "what is this? [Image #1]"})
	h.add(histEntry{text: "[Image #2]"})
	if len(h.entries) != 1 || h.entries[0].text != "what is this?" {
		t.Fatalf("the image is not recallable, and an input of only an image is dropped: %+v", h.entries)
	}
}

func TestResumedSessionsBringTheirEarlierInputs(t *testing.T) {
	msgs := []fantasy.Message{
		fantasy.NewUserMessage("find the config"),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: "here it is"}}},
		fantasy.NewUserMessage("Background agents finished while you were working:\n\n[job1: scout]\nreport"),
		fantasy.NewUserMessage("now fix it"),
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: "c", Output: fantasy.ToolResultOutputContentText{Text: "result"}}}},
	}
	got := userPrompts(msgs)
	if strings.Join(got, "|") != "find the config|Background agents finished while you were working:\n\n[job1: scout]\nreport|now fix it" {
		t.Fatalf("user prompts = %q", got)
	}
	var h inputHistory = inputHistory{limit: 25}
	h.seed(got)
	var texts []string
	for _, e := range h.entries {
		texts = append(texts, e.text)
	}
	if strings.Join(texts, "|") != "find the config|now fix it" {
		t.Fatalf("the messages yolo sent itself are not recalled: %q", texts)
	}
}

func TestALongEarlierInputComesBackCollapsed(t *testing.T) {
	m, _ := newModel(t)
	long := strings.Repeat("a stored line\n", 40)
	m.history.seed([]string{"short one", long})
	up(m)
	if v := m.input.Value(); !strings.HasPrefix(v, "[Pasted text #") || strings.Count(v, "\n") != 0 {
		t.Fatalf("a long stored prompt should not flood the box: %.80q", v)
	}
	if got := m.pastes.expand(m.input.Value()); got != strings.TrimRight(long, "\n") {
		t.Fatal("but it still sends in full")
	}
	up(m)
	if m.input.Value() != "short one" {
		t.Fatalf("%q", m.input.Value())
	}
}

func TestNewSessionClearsHistory(t *testing.T) {
	m, _ := newModel(t)
	withHistory(m, "from before")
	m.input.SetValue("/new")
	m.Update(press("enter"))
	if len(m.history.entries) != 0 {
		t.Fatalf("history belongs to the session: %v", m.history.entries)
	}
	up(m)
	if m.input.Value() != "" {
		t.Fatal("nothing to recall in a new session")
	}
}

func TestHistorySizeFromConfig(t *testing.T) {
	m, _ := newModel(t)
	if m.history.limit != 25 {
		t.Fatalf("default limit = %d", m.history.limit)
	}
	m.eng.Config.HistorySize = 3
	m2 := New(m.eng, "", "fake/m")
	if m2.history.limit != 3 {
		t.Fatalf("configured limit = %d", m2.history.limit)
	}
	m.eng.Config.HistorySize = -1
	if New(m.eng, "", "fake/m").history.limit != 0 {
		t.Fatal("negative turns it off")
	}
}
