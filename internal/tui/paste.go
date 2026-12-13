package tui

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	pasteMinLines = 4   // a paste with at least this many lines is collapsed
	pasteMinChars = 400 // so is one this long, however few lines
	longUserLines = 10  // user messages longer than this show shortened in the transcript
)

var (
	placeholderRE    = regexp.MustCompile(`\[Pasted text #(\d+) \+\d+ lines?\]`)
	placeholderEndRE = regexp.MustCompile(`\[(Pasted text #\d+ \+\d+ lines?|Image #\d+)\]$`)
)

// pastes holds the text behind each "[Pasted text #N +M lines]" placeholder in
// the prompt box until the message is sent.
type pastes struct {
	next  int
	items map[int]string
}

// normalizePaste turns CRLF and CR line endings into LF.
func normalizePaste(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func shouldCollapse(text string) bool {
	return countLines(text) >= pasteMinLines || len([]rune(text)) >= pasteMinChars
}

func countLines(text string) int {
	return strings.Count(strings.TrimRight(text, "\n"), "\n") + 1
}

// add stores a paste and returns the placeholder to show in the prompt box.
func (p *pastes) add(text string) string {
	if p.items == nil {
		p.items = map[int]string{}
	}
	p.next++
	p.items[p.next] = text
	n := countLines(text)
	noun := "lines"
	if n == 1 {
		noun = "line"
	}
	return fmt.Sprintf("[Pasted text #%d +%d %s]", p.next, n, noun)
}

// expand puts each placeholder's text back. A placeholder whose paste is
// unknown (for instance one typed by hand) is left as written.
func (p *pastes) expand(s string) string {
	return placeholderRE.ReplaceAllStringFunc(s, func(m string) string {
		id, _ := strconv.Atoi(placeholderRE.FindStringSubmatch(m)[1])
		if text, ok := p.items[id]; ok {
			return strings.TrimRight(text, "\n")
		}
		return m
	})
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// forget clears stored pastes once their message is sent.
func (p *pastes) forget() { p.items = nil }

// collapseLong shortens a long message for the transcript: the first few
// lines and a count of the rest.
func collapseLong(text string, maxLines int) string {
	lines := strings.Split(text, "\n")
	if len(lines) <= maxLines {
		return text
	}
	keep := maxLines / 2
	return strings.Join(lines[:keep], "\n") + fmt.Sprintf("\n… +%d more lines", len(lines)-keep)
}

// cursorAtEnd reports whether the prompt box cursor sits after the last character.
func (m *Model) cursorAtEnd() bool {
	lines := strings.Split(m.input.Value(), "\n")
	return m.input.Line() == len(lines)-1 && m.input.Column() >= len([]rune(lines[len(lines)-1]))
}

// deletePlaceholderBeforeCursor removes a whole placeholder when backspace is
// pressed right after one, so a paste behaves as a single unit. It reports
// whether it did.
func (m *Model) deletePlaceholderBeforeCursor() bool {
	value := m.input.Value()
	loc := placeholderEndRE.FindStringIndex(value)
	if loc == nil || !m.cursorAtEnd() {
		return false
	}
	m.input.SetValue(value[:loc[0]])
	return true
}

// handlePaste collapses a large paste into a placeholder. It returns false for
// pastes that should go into the box as they are.
func (m *Model) handlePaste(content string) bool {
	content = normalizePaste(content)
	if !shouldCollapse(content) {
		m.input.InsertString(content)
		return true
	}
	m.input.InsertString(m.pastes.add(content))
	return true
}
