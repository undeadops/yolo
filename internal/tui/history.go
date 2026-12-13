package tui

import (
	"regexp"
	"strings"

	"charm.land/fantasy"
)

// defaultHistorySize is how many past inputs the up arrow can recall.
const defaultHistorySize = 25

// followUpPrefix starts the messages yolo sends on its own (background agent
// reports). They are not something the user typed, so they are not recalled.
const followUpPrefix = "Background agents finished"

var imagePlaceholderRE = regexp.MustCompile(`\s*\[Image #\d+\]`)

// histEntry is one past input as it was in the prompt box: the text, with a
// placeholder for each large paste, and the pastes those placeholders stand for.
type histEntry struct {
	text   string
	pastes map[int]string
}

// inputHistory holds the last few inputs of the current session and a place in
// them while the user steps back with the up arrow.
type inputHistory struct {
	limit   int // 0 turns history off
	entries []histEntry
	pos     int       // the entry being shown; len(entries) when not browsing
	draft   histEntry // what was in the box when browsing began
}

// historyLimit is the size from the config: 0 means the default, negative off.
func historyLimit(configured int) int {
	switch {
	case configured < 0:
		return 0
	case configured == 0:
		return defaultHistorySize
	}
	return configured
}

func (h *inputHistory) reset() { h.entries, h.pos = nil, 0 }

// add records a submitted input. An input identical to the latest is skipped.
func (h *inputHistory) add(e histEntry) {
	e.text = strings.TrimSpace(imagePlaceholderRE.ReplaceAllString(e.text, ""))
	h.pos = len(h.entries)
	if h.limit == 0 || e.text == "" {
		return
	}
	if n := len(h.entries); n > 0 && h.entries[n-1].text == e.text {
		h.pos = len(h.entries)
		return
	}
	h.entries = append(h.entries, e)
	if extra := len(h.entries) - h.limit; extra > 0 {
		h.entries = h.entries[extra:]
	}
	h.pos = len(h.entries)
}

// seed replaces the history with earlier inputs, oldest first, keeping the
// newest few.
func (h *inputHistory) seed(texts []string) {
	h.reset()
	for _, t := range texts {
		if !strings.HasPrefix(t, followUpPrefix) {
			h.add(histEntry{text: t})
		}
	}
}

// back steps to the previous input. current is what is in the box now, kept so
// forward can bring it back.
func (h *inputHistory) back(current histEntry) (histEntry, bool) {
	if h.limit == 0 || h.pos == 0 || len(h.entries) == 0 {
		return histEntry{}, false
	}
	if h.pos == len(h.entries) {
		h.draft = current
	}
	h.pos--
	return h.entries[h.pos], true
}

// forward steps to the next input, ending with the draft that was in the box.
func (h *inputHistory) forward() (histEntry, bool) {
	if h.pos >= len(h.entries) {
		return histEntry{}, false
	}
	h.pos++
	if h.pos == len(h.entries) {
		return h.draft, true
	}
	return h.entries[h.pos], true
}

// userPrompts are the texts the user sent in a stored conversation, oldest first.
func userPrompts(msgs []fantasy.Message) []string {
	var out []string
	for _, m := range msgs {
		if m.Role != fantasy.MessageRoleUser {
			continue
		}
		for _, part := range m.Content {
			if p, ok := part.(fantasy.TextPart); ok && strings.TrimSpace(p.Text) != "" {
				out = append(out, stripSkillExpansion(stripUndoNote(p.Text)))
				break
			}
		}
	}
	return out
}

// entryFor captures the prompt box text and the pastes its placeholders use.
func (p *pastes) entryFor(text string) histEntry {
	e := histEntry{text: text}
	for _, m := range placeholderRE.FindAllStringSubmatch(text, -1) {
		id := atoi(m[1])
		if body, ok := p.items[id]; ok {
			if e.pastes == nil {
				e.pastes = map[int]string{}
			}
			e.pastes[id] = body
		}
	}
	return e
}

// restore puts an entry's pastes back so its placeholders expand again. A long
// input from an earlier session, which was stored in full, comes back collapsed
// like a fresh paste.
func (p *pastes) restore(e histEntry) string {
	if e.pastes == nil && shouldCollapse(e.text) {
		return p.add(e.text)
	}
	if p.items == nil && len(e.pastes) > 0 {
		p.items = map[int]string{}
	}
	for id, body := range e.pastes {
		p.items[id] = body
	}
	return e.text
}
