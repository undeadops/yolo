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

// The dumpster fire: smoke and flames above a dumpster with yolo on its side.
var (
	smokeRows = []string{
		`      (  .      )`,
		`  )           (              )`,
		`        .  '   .   '  .  '  .`,
		`(    , )       (.   )  (   ',    )`,
		` . ' ( ) . ' ) ( )  ' . ( ) ' .`,
	}
	dumpsterTop = []string{
		`   _________________________`,
		`  /                         \`,
		` |  _______________________  |`,
	}
	dumpsterBottom = []string{
		` | |_______________________| |`,
		` |___________________________|`,
		`   |_|                   |_|`,
	}
	wordmark = []string{
		"█  █ █▀▀█ █    █▀▀█",
		"█▄▄█ █  █ █    █  █",
		"▄▄▄█ ▀▀▀▀ ▀▀▀▀ ▀▀▀▀",
	}
	windowBlank = " | |                       | |"
)

// Farewell renders the banner printed when the UI closes: a small dumpster fire
// with the name on it, a tagline, and how to get the session back.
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
	for i, row := range smokeRows {
		colour := hot
		if i%2 == 1 {
			colour = flame
		}
		b.WriteString(farewellMargin + colour(row) + "\n")
	}
	for _, row := range dumpsterTop {
		b.WriteString(farewellMargin + grey(row) + "\n")
	}
	b.WriteString(farewellMargin + grey(windowBlank) + "\n")
	for _, row := range wordmark {
		b.WriteString(farewellMargin + grey(" | |  ") + text(row) + grey("  | |") + "\n")
	}
	b.WriteString(farewellMargin + grey(windowBlank) + "\n")
	for _, row := range dumpsterBottom {
		b.WriteString(farewellMargin + grey(row) + "\n")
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
