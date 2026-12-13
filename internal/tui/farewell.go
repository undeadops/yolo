package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// Taglines are shown under the logo on exit. yolo knows what it is.
var Taglines = []string{
	"you only live once. your code, less so.",
	"it compiled. ship it.",
	"everything is fine.",
	"tests? we hardly knew her.",
	"vibes were immaculate.",
	"i have no idea what i just did either.",
	"this is fine.",
	"git blame: not me.",
	"works on my local model.",
	"no tests were harmed. none were written.",
	"i'd say it was a learning experience, but i don't.",
	"rm -rf regrets",
}

// FarewellInfo is what the exit banner shows.
type FarewellInfo struct {
	Title         string // the session's title; empty when nothing was said
	ResumeCommand string // how to pick the session back up
	Tagline       int    // which tagline; wraps around
	Styled        bool   // colour the output
}

const farewellMargin = "  "

// dumpster fire on the left, wordmark on the right. Each row is flames, then
// the dumpster, then the letters.
var (
	flameRows = []string{
		"      )   (   )  ",
		"    (   ) ) (  (  ",
	}
	dumpsterRows = []struct{ lid, fill string }{
		{"▄▄▄▄▄▄▄▄▄▄▄▄▄", ""},
		{"█", "░▒░▒░▒░▒░▒░"},
		{"▀▀▀▀▀▀▀▀▀▀▀▀▀", ""},
	}
	wordmark = []string{
		"█  █ █▀▀█ █    █▀▀█",
		"█▄▄█ █  █ █    █  █",
		"▄▄▄█ ▀▀▀▀ ▀▀▀▀ ▀▀▀▀",
	}
)

// Farewell renders the banner printed when the UI closes: a small dumpster fire
// beside the name, a tagline, and how to get the session back.
func Farewell(in FarewellInfo) string {
	style := func(c interface{ RGBA() (r, g, b, a uint32) }) func(string) string {
		if !in.Styled {
			return func(s string) string { return s }
		}
		st := lipgloss.NewStyle().Foreground(c)
		return func(s string) string { return st.Render(s) }
	}
	hot, flame, grey, text, dim := style(colWarn), style(colError), style(colDim), style(colText), style(colDim)

	var b strings.Builder
	b.WriteString("\n")
	b.WriteString(farewellMargin + hot(flameRows[0]) + "\n")
	b.WriteString(farewellMargin + flame(flameRows[1]) + "\n")
	const gap = "   "
	for i, row := range dumpsterRows {
		var cart string
		if row.fill == "" {
			cart = grey(row.lid)
		} else {
			cart = grey(row.lid) + flame(row.fill) + grey("█")
		}
		b.WriteString(farewellMargin + cart + gap + text(wordmark[i]) + "\n")
	}

	tagline := Taglines[((in.Tagline%len(Taglines))+len(Taglines))%len(Taglines)]
	b.WriteString("\n" + farewellMargin + dim(tagline) + "\n")

	if in.Title != "" {
		b.WriteString("\n")
		fmt.Fprintf(&b, "%s%s  %s\n", farewellMargin, dim("Session "), text(truncateRunes(in.Title, 70)))
		if in.ResumeCommand != "" {
			fmt.Fprintf(&b, "%s%s  %s\n", farewellMargin, dim("Continue"), text(in.ResumeCommand))
		}
	}
	b.WriteString("\n")
	return b.String()
}

// Exit says where the UI left off, so the caller can show how to resume.
type Exit struct {
	SessionID string
	ModelRef  string
}
