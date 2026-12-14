package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func rowNames(m *Model) string {
	rows, _ := m.slashOpen()
	var out []string
	for _, r := range rows {
		out = append(out, r.name)
	}
	return strings.Join(out, ",")
}

func TestSlashOpensOnTheFirstSlashAndFiltersWhileYouType(t *testing.T) {
	m, _ := newModel(t)
	typeText(m, "/")
	if _, open := m.slashOpen(); !open {
		t.Fatal("a slash in an empty box opens the popup")
	}
	typeText(m, "res")
	if got := rowNames(m); got != "resume" {
		t.Fatalf("got %s", got)
	}
	if m.input.Value() != "/res" {
		t.Fatalf("the text stays in the input box: %q", m.input.Value())
	}
}

func TestLettersJAndKFilterInsteadOfMovingTheCursor(t *testing.T) {
	m, _ := newModel(t)
	addSkill(t, "jumpstart", "")
	typeText(m, "/jum")
	if got := rowNames(m); got != "jumpstart" {
		t.Fatalf("typing j must filter: %s", got)
	}
	m.input.Reset()
	typeText(m, "/skil")
	if got := rowNames(m); got != "skills" {
		t.Fatalf("typing k must filter: %s", got)
	}
}

func TestPopupSitsAboveTheInputAndKeepsTheLayoutHeight(t *testing.T) {
	m, _ := newModel(t)
	before := m.View().Content
	typeText(m, "/s")
	after := m.View().Content
	if strings.Count(before, "\n") != strings.Count(after, "\n") {
		t.Fatalf("the popup must not change the screen height: %d vs %d lines", strings.Count(before, "\n"), strings.Count(after, "\n"))
	}
	text := plain(after)
	popup, input := strings.Index(text, "sessions"), strings.LastIndex(text, "/s")
	if popup < 0 || input < 0 || popup > input {
		t.Fatalf("the list is above the input, which shows what was typed:\n%s", text)
	}
	if strings.Contains(text, "pick or switch the model") {
		t.Fatalf("a row that no longer matches must be gone from the screen:\n%s", text)
	}
	if !strings.Contains(text, "yolo ·") {
		t.Fatalf("the input box's model line is still there:\n%s", text)
	}
}

func TestPopupRowsNeverWrap(t *testing.T) {
	m, _ := newModel(t) // 80 columns wide
	typeText(m, "/")
	rows, _ := m.slashOpen()
	panel := plain(m.slashPanel(m.width))
	want := min(len(rows), popupRows) + 1 // the rows and the key hint
	if got := strings.Count(panel, "\n") + 1; got != want {
		t.Fatalf("panel is %d lines for %d rows; long descriptions must be cut, not wrapped:\n%s", got, want, panel)
	}
	for _, line := range strings.Split(panel, "\n") {
		if w := len([]rune(line)); w > m.width {
			t.Fatalf("line is %d wide on a %d column screen: %q", w, m.width, line)
		}
	}
}

func TestEnterRunsABareCommandAndClearsTheBox(t *testing.T) {
	m, _ := newModel(t)
	m.sessionID = "s1"
	typeText(m, "/new")
	m.Update(press("enter"))
	if m.sessionID != "" || m.input.Value() != "" {
		t.Fatalf("/new ran: session=%q input=%q", m.sessionID, m.input.Value())
	}
	if _, open := m.slashOpen(); open {
		t.Fatal("the popup closes")
	}
}

func TestEnterOnACommandThatNeedsAnArgumentInsertsIt(t *testing.T) {
	m, _ := newModel(t)
	typeText(m, "/ima")
	m.Update(press("enter"))
	if m.input.Value() != "/image " {
		t.Fatalf("input = %q", m.input.Value())
	}
	if _, open := m.slashOpen(); open {
		t.Fatal("once arguments start, the popup closes")
	}
}

func TestTabCompletesAndArrowsMove(t *testing.T) {
	m, _ := newModel(t)
	typeText(m, "/s")
	first := rowNames(m)
	m.Update(arrow(tea.KeyDown))
	if m.slashCursor != 1 {
		t.Fatalf("cursor = %d", m.slashCursor)
	}
	m.Update(arrow(tea.KeyUp))
	m.Update(arrow(tea.KeyUp)) // wraps to the last row
	if m.slashCursor != len(strings.Split(first, ","))-1 {
		t.Fatalf("cursor = %d of %s", m.slashCursor, first)
	}
	m.slashCursor = 0
	m.Update(arrow(tea.KeyTab))
	if !strings.HasPrefix(m.input.Value(), "/") || !strings.HasSuffix(m.input.Value(), " ") {
		t.Fatalf("tab inserts the name: %q", m.input.Value())
	}
}

func TestEscClosesThePopupButKeepsWhatWasTyped(t *testing.T) {
	m, _ := newModel(t)
	typeText(m, "/mo")
	m.Update(press("esc"))
	if _, open := m.slashOpen(); open || m.input.Value() != "/mo" {
		t.Fatalf("open=%v input=%q", open, m.input.Value())
	}
	typeText(m, "d")
	if _, open := m.slashOpen(); !open {
		t.Fatal("typing again reopens it")
	}
}

func TestUnknownNamesFallThroughToNormalSending(t *testing.T) {
	m, _ := newModel(t)
	typeText(m, "/zzzz")
	if rows, open := m.slashOpen(); !open || len(rows) != 0 {
		t.Fatalf("open=%v rows=%v", open, rows)
	}
	if got := plain(m.View().Content); !strings.Contains(got, "no command matches") {
		t.Fatalf("the popup says so:\n%s", got)
	}
	m.Update(press("enter"))
	if got := lastNotice(t, m); !strings.Contains(got, "unknown command /zzzz") || !strings.Contains(got, "/undo") {
		t.Fatalf("notice: %s", got)
	}
}

func TestPopupListsOnlySkillsTheUserCanStartWithTheirOwnCase(t *testing.T) {
	m, _ := newModel(t)
	addSkill(t, "Review", "")
	addSkill(t, "hidden", "user-invocable: false\n")
	addSkill(t, "new", "") // a built-in wins over a skill with its name
	typeText(m, "/")
	got := rowNames(m)
	if !strings.Contains(got, "Review") || strings.Contains(got, "hidden") || strings.Count(","+got+",", ",new,") != 1 {
		t.Fatalf("rows: %s", got)
	}
	m.input.Reset()
	typeText(m, "/revi")
	m.send = func(tea.Msg) {}
	if cmd := func() tea.Cmd { c, _ := m.slashKey(press("enter")); return c }(); cmd == nil || !m.running {
		t.Fatal("enter starts the skill under its real name")
	}
}

func TestMatchesRankExactThenPrefixThenContains(t *testing.T) {
	m, _ := newModel(t)
	rows := m.slashMatches("e")
	if rows[0].name != "exit" && !strings.HasPrefix(rows[0].name, "e") {
		t.Fatalf("prefix matches come first: %+v", rows)
	}
	if got := m.slashMatches("model")[0].name; got != "model" {
		t.Fatalf("exact first: %s", got)
	}
}

func TestPopupStaysClosedWhileWorkingAndUpArrowStillRecalls(t *testing.T) {
	m := runningModel(t)
	m.input.SetValue("/mo")
	if _, open := m.slashOpen(); open {
		t.Fatal("a running turn queues text; commands are not offered")
	}
	idle, _ := newModel(t)
	idle.history.add(histEntry{text: "earlier"})
	idle.Update(arrow(tea.KeyUp))
	if idle.input.Value() != "earlier" {
		t.Fatalf("with no popup, up recalls history: %q", idle.input.Value())
	}
}

func TestHelpListsEveryCommandFromTheTable(t *testing.T) {
	m, _ := newModel(t)
	help := m.helpText()
	for _, c := range slashCommands {
		if !strings.Contains(help, "/"+c.name) {
			t.Fatalf("help is missing /%s", c.name)
		}
	}
	if !strings.Contains(help, "revert the last turn's file changes") || strings.Contains(help, "remove a turn") {
		t.Fatalf("descriptions are the real ones:\n%s", help)
	}
}

func TestEveryTableCommandIsHandled(t *testing.T) {
	m, _ := newModel(t)
	for _, c := range slashCommands {
		if c.name == "exit" || c.name == "model" || c.name == "image" || c.name == "consult" || c.name == "compact" || c.name == "mcp" {
			continue // these start work or open pickers; checked elsewhere
		}
		m.command("/" + c.name)
		if strings.Contains(lastNotice(t, m), "unknown command") {
			t.Fatalf("/%s is in the popup but not handled", c.name)
		}
	}
}

func TestMouseWheelScrollsTranscriptNotHistory(t *testing.T) {
	m, _ := newModel(t)
	if m.View().MouseMode != tea.MouseModeCellMotion {
		t.Fatal("mouse reporting is off, so the terminal turns the wheel into arrow keys")
	}
	m.vp.SetContent(strings.Repeat("line\n", 200))
	m.vp.GotoBottom()
	at := m.vp.YOffset()
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if m.vp.YOffset() >= at {
		t.Fatalf("wheel up did not scroll: %d -> %d", at, m.vp.YOffset())
	}
}
