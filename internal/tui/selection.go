package tui

import (
	"context"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/undeadops/yolo/internal/clipboard"
)

const doubleClick = 400 * time.Millisecond

// point is a place in the transcript: a line of the content and a column.
type point struct{ line, col int }

func (a point) before(b point) bool { return a.line < b.line || (a.line == b.line && a.col < b.col) }

// selection is the text picked with the mouse. Dragging selects a range, a
// double click a word and a triple click a line. Letting go copies it.
type selection struct {
	anchor, end point
	active      bool // there is something selected
	dragging    bool // the button is down
	clicks      int
	lastClick   time.Time
	lastAt      point
}

func (s *selection) bounds() (from, to point) {
	if s.end.before(s.anchor) {
		return s.end, s.anchor
	}
	return s.anchor, s.end
}

// inTranscript says whether a screen row is one of the transcript's rows, as
// opposed to the prompt, the status line or something drawn over it.
func (m *Model) inTranscript(x, y int) bool {
	return m.picker == nil && m.question == nil && m.pending == nil && x < m.mainWidth() && y >= 0 && y < m.vp.Height()
}

func (m *Model) mouseClick(msg tea.MouseClickMsg) tea.Cmd {
	if msg.Button == tea.MouseLeft && m.paneVisible() && msg.X >= m.mainWidth() {
		m.paneClick(msg.Y)
		return nil
	}
	if msg.Button != tea.MouseLeft || !m.inTranscript(msg.X, msg.Y) {
		return nil
	}
	p := point{m.vp.YOffset() + msg.Y, msg.X}
	s := &m.sel
	if p == s.lastAt && m.clock().Sub(s.lastClick) < doubleClick {
		s.clicks++
	} else {
		s.clicks = 1
	}
	s.lastClick, s.lastAt = m.clock(), p
	s.anchor, s.end, s.dragging, s.active = p, p, true, false
	line := m.contentLine(p.line)
	switch s.clicks {
	case 2:
		s.anchor.col, s.end.col = wordBounds(line, p.col)
		s.active = s.anchor.col != s.end.col
	case 3:
		s.anchor.col, s.end.col = 0, ansi.StringWidth(line)
		s.active = s.end.col > 0
	}
	return nil
}

func (m *Model) mouseMotion(msg tea.MouseMotionMsg) {
	s := &m.sel
	if !s.dragging || msg.Button != tea.MouseLeft {
		return
	}
	y := min(max(msg.Y, 0), m.vp.Height()-1)
	if msg.Y < 0 {
		m.vp.ScrollUp(1)
	} else if msg.Y >= m.vp.Height() {
		m.vp.ScrollDown(1)
	}
	s.end = point{m.vp.YOffset() + y, max(msg.X, 0)}
	s.active = s.end != s.anchor || s.clicks > 1
}

// mouseRelease finishes a selection and copies it, or, when the button went
// down and up in one place on a link, opens the link.
func (m *Model) mouseRelease(msg tea.MouseReleaseMsg) tea.Cmd {
	s := &m.sel
	if !s.dragging {
		return nil
	}
	s.dragging = false
	if !s.active {
		if s.clicks == 1 {
			if url := urlAt(m.contentLine(s.anchor.line), s.anchor.col); url != "" {
				return openURL(url)
			}
		}
		return nil
	}
	text := m.selectedText()
	if strings.TrimSpace(text) == "" {
		s.active = false
		return nil
	}
	m.flash = "copied " + strconv.Itoa(len([]rune(text))) + " characters"
	return tea.Batch(tea.SetClipboard(text), writeClipboard(text))
}

func writeClipboard(text string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = clipboard.WriteText(ctx, text) // OSC 52 above may already have done it
		return nil
	}
}

func openURL(url string) tea.Cmd {
	return func() tea.Msg {
		name := "xdg-open"
		if runtime.GOOS == "darwin" {
			name = "open"
		}
		_ = exec.Command(name, url).Start()
		return nil
	}
}

// contentLine returns a line of the transcript as plain text.
func (m *Model) contentLine(i int) string {
	if i < 0 || i >= len(m.plain) {
		return ""
	}
	return m.plain[i]
}

// selectedText is the selection without colors, trailing spaces trimmed.
func (m *Model) selectedText() string {
	from, to := m.sel.bounds()
	var out []string
	for i := from.line; i <= to.line && i < len(m.plain); i++ {
		line := m.plain[i]
		w := ansi.StringWidth(line)
		a, b := 0, w
		if i == from.line {
			a = from.col
		}
		if i == to.line {
			b = to.col + 1
		}
		if m.sel.clicks > 1 {
			b = min(b, to.col)
			if i == to.line && m.sel.clicks == 3 {
				b = w
			}
		}
		out = append(out, strings.TrimRight(ansi.Cut(line, min(a, w), min(max(b, a), w)), " "))
	}
	return strings.Join(out, "\n")
}

// highlight draws the selection over the visible rows by reversing it.
func (m *Model) highlight(view string) string {
	s := &m.sel
	if !s.active {
		return view
	}
	from, to := s.bounds()
	rows := strings.Split(view, "\n")
	for i := range rows {
		n := m.vp.YOffset() + i
		if n < from.line || n > to.line {
			continue
		}
		w := ansi.StringWidth(rows[i])
		a, b := 0, w
		if n == from.line {
			a = from.col
		}
		if n == to.line {
			b = to.col + 1
			if s.clicks > 1 {
				b = to.col
			}
		}
		a, b = min(a, w), min(max(b, a), w)
		if a == b {
			continue
		}
		rows[i] = ansi.Cut(rows[i], 0, a) + "\x1b[7m" + ansi.Strip(ansi.Cut(rows[i], a, b)) + "\x1b[27m" + ansi.Cut(rows[i], b, w)
	}
	return strings.Join(rows, "\n")
}

// wordBounds finds the word around a column: letters, digits and the
// characters that appear in paths and links.
func wordBounds(line string, col int) (int, int) {
	cells := cellsOf(line)
	if col >= len(cells) || !isWord(cells[col]) {
		return col, col
	}
	a, b := col, col
	for a > 0 && isWord(cells[a-1]) {
		a--
	}
	for b < len(cells) && isWord(cells[b]) {
		b++
	}
	return a, b
}

func isWord(r rune) bool {
	return r > ' ' && !strings.ContainsRune("()[]{}<>\"'`,;|", r)
}

// cellsOf lays a plain line out one rune per column (wide runes take two).
func cellsOf(line string) []rune {
	var out []rune
	for _, r := range line {
		out = append(out, r)
		for w := ansi.StringWidth(string(r)); w > 1; w-- {
			out = append(out, r)
		}
	}
	return out
}

var urlRe = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `\])]+`)

// urlAt returns the link under a column of a plain line, if any.
func urlAt(line string, col int) string {
	for _, loc := range urlRe.FindAllStringIndex(line, -1) {
		url := strings.TrimRight(line[loc[0]:loc[1]], ".,;:!?")
		start := ansi.StringWidth(line[:loc[0]])
		if col >= start && col < start+ansi.StringWidth(url) {
			return url
		}
	}
	return ""
}
