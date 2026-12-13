package tui

import (
	"strings"
	"testing"
)

func TestFarewellShowsLogoSessionAndHowToResume(t *testing.T) {
	out := Farewell(FarewellInfo{Title: "Cleveland RTZ wedge search", ResumeCommand: "yolo --resume ab12cd34", Tagline: 0})
	for _, want := range []string{
		"█  █ █▀▀█ █    █▀▀█", "█▄▄█ █  █ █    █  █", "▄▄▄█ ▀▀▀▀ ▀▀▀▀ ▀▀▀▀", // the name
		"▄▄▄▄▄▄▄▄▄▄▄▄▄", "░▒░▒░▒░▒░▒░", // the dumpster and what is burning in it
		")", "(", // flames
		Taglines[0],
		"Session  ", "Cleveland RTZ wedge search",
		"Continue", "yolo --resume ab12cd34",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("banner missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatal("unstyled output must have no escape codes")
	}
	if !strings.HasPrefix(out, "\n") || !strings.HasSuffix(out, "\n\n") {
		t.Fatal("the banner is set off with a blank line above and below")
	}
}

func TestFarewellWithoutASessionIsJustTheArt(t *testing.T) {
	out := Farewell(FarewellInfo{Tagline: 2})
	if strings.Contains(out, "Session") || strings.Contains(out, "Continue") {
		t.Fatalf("nothing to resume, nothing to say:\n%s", out)
	}
	if !strings.Contains(out, "▄▄▄█ ▀▀▀▀ ▀▀▀▀ ▀▀▀▀") || !strings.Contains(out, Taglines[2]) {
		t.Fatalf("the art and a tagline remain:\n%s", out)
	}
	// A title without a resume command shows the session only.
	if out := Farewell(FarewellInfo{Title: "x"}); !strings.Contains(out, "Session") || strings.Contains(out, "Continue") {
		t.Fatalf("out = %s", out)
	}
}

func TestFarewellArtLinesLineUp(t *testing.T) {
	out := Farewell(FarewellInfo{})
	var art []string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "█") || strings.Contains(line, "▄▄▄▄") || strings.Contains(line, "▀▀▀▀") {
			art = append(art, line)
		}
	}
	if len(art) != 3 {
		t.Fatalf("expected the three logo rows, got %d:\n%s", len(art), out)
	}
	// The wordmark starts in the same column on every row.
	col := func(line string) int { return strings.Index(line, "   ") + 3 } // the gap after the dumpster
	for _, line := range art[1:] {
		if len([]rune(line[:col(line)])) != len([]rune(art[0][:col(art[0])])) {
			t.Fatalf("wordmark columns differ:\n%s", strings.Join(art, "\n"))
		}
	}
}

func TestFarewellTaglineWrapsAndNeverPanics(t *testing.T) {
	for _, n := range []int{0, 1, len(Taglines), len(Taglines) + 3, -1, -len(Taglines) - 2, 1 << 40} {
		out := Farewell(FarewellInfo{Tagline: n})
		found := false
		for _, tg := range Taglines {
			found = found || strings.Contains(out, tg)
		}
		if !found {
			t.Errorf("tagline %d: none of the taglines is shown", n)
		}
	}
	if len(Taglines) < 8 {
		t.Fatal("variety is the point")
	}
}

func TestFarewellStyledAddsColourAndLongTitlesAreCut(t *testing.T) {
	styled := Farewell(FarewellInfo{Title: "t", Styled: true})
	if !strings.Contains(styled, "\x1b[") {
		t.Fatal("styled output should be coloured")
	}
	long := Farewell(FarewellInfo{Title: strings.Repeat("word ", 40), ResumeCommand: "yolo --resume x"})
	for _, line := range strings.Split(long, "\n") {
		if strings.Contains(line, "Session") && len([]rune(line)) > 100 {
			t.Fatalf("a long title must be cut: %d columns", len([]rune(line)))
		}
	}
}

func TestExitReportsTheSessionTheUIEndedOn(t *testing.T) {
	m, _ := newModel(t)
	m.sessionID = "abc12345"
	m.selectModel("fake/other")
	if got := m.exit(); got.SessionID != "abc12345" || got.ModelRef != "fake/other" {
		t.Fatalf("exit = %+v", got)
	}
}
