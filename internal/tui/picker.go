package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

var (
	pickerTitle    = lipgloss.NewStyle().Bold(true)
	pickerSelected = lipgloss.NewStyle().Bold(true).Reverse(true)
	pickerDim      = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
)

// picker is a filterable list of provider/model references.
type picker struct {
	loading  bool
	all      []string
	problems []string
	filter   string
	cursor   int
	current  string
}

func newPicker(current string) *picker {
	return &picker{loading: true, current: current}
}

func (p *picker) load(models, problems []string) {
	p.loading = false
	p.all, p.problems = models, problems
	for i, ref := range p.visible() {
		if ref == p.current {
			p.cursor = i
		}
	}
}

// visible returns the models containing every word of the filter.
func (p *picker) visible() []string {
	words := strings.Fields(strings.ToLower(p.filter))
	var out []string
next:
	for _, ref := range p.all {
		low := strings.ToLower(ref)
		for _, w := range words {
			if !strings.Contains(low, w) {
				continue next
			}
		}
		out = append(out, ref)
	}
	return out
}

func (p *picker) move(delta int) {
	n := len(p.visible())
	if n == 0 {
		return
	}
	p.cursor = (p.cursor + delta + n) % n
}

func (p *picker) typeText(s string) {
	p.filter += s
	p.cursor = 0
}

func (p *picker) backspace() {
	if r := []rune(p.filter); len(r) > 0 {
		p.filter = string(r[:len(r)-1])
		p.cursor = 0
	}
}

func (p *picker) selected() (string, bool) {
	items := p.visible()
	if p.cursor < 0 || p.cursor >= len(items) {
		return "", false
	}
	return items[p.cursor], true
}

// view renders the picker into exactly height lines.
func (p *picker) view(width, height int) string {
	lines := []string{
		pickerTitle.Render("Select a model") + pickerDim.Render("   type to filter · ↑/↓ move · enter select · esc cancel"),
		"> " + p.filter + "▏",
		"",
	}
	room := max(height-len(lines)-len(p.problems), 1)
	switch items := p.visible(); {
	case p.loading:
		lines = append(lines, pickerDim.Render("loading models…"))
	case len(items) == 0:
		lines = append(lines, pickerDim.Render("no models match"))
	default:
		start := min(max(p.cursor-room/2, 0), max(len(items)-room, 0))
		for i := start; i < min(start+room, len(items)); i++ {
			lines = append(lines, p.row(items[i], i == p.cursor, width))
		}
	}
	for _, problem := range p.problems {
		lines = append(lines, errorStyle.Render(truncateRunes(problem, width)))
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return strings.Join(lines[:height], "\n")
}

func (p *picker) row(ref string, selected bool, width int) string {
	marker := "  "
	if ref == p.current {
		marker = "● "
	}
	text := truncateRunes(marker+ref, width)
	if selected {
		return pickerSelected.Render(text)
	}
	return text
}

func truncateRunes(s string, width int) string {
	if r := []rune(s); width > 1 && len(r) > width {
		return string(r[:width-1]) + "…"
	}
	return s
}
