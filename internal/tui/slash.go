package tui

import (
	"sort"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/undeadops/yolo/internal/skills"
)

// command is one built-in slash command. The table below feeds the popup, /help
// and the unknown-command message, so they cannot disagree.
type command struct {
	name     string
	usage    string // arguments, as shown after the name
	desc     string
	needsArg bool // enter inserts the name for typing instead of running it bare
	group    string
}

var slashCommands = []command{
	{"model", "[provider/model]", "pick or switch the model (opens a picker with no argument)", false, "Models"},
	{"consult", "[provider/model] QUESTION", "ask another model, sending the conversation so far", true, "Models"},
	{"sessions", "", "list recent sessions", false, "Sessions"},
	{"resume", "<id>", "resume a session (lists recent ones with no id)", false, "Sessions"},
	{"new", "", "start a fresh session", false, "Sessions"},
	{"compact", "", "summarize older turns to free context", false, "Sessions"},
	{"context", "", "show what fills the context window and how the cache is doing", false, "Sessions"},
	{"undo", "[force]", "revert the last turn's file changes", false, "Files"},
	{"redo", "[force]", "re-apply the turn you undid", false, "Files"},
	{"image", "PATH", "attach an image file to your next message", true, "Files"},
	{"tools", "", "show or hide tool details (ctrl+t)", false, "Interface"},
	{"pane", "", "show or hide the side pane (ctrl+o)", false, "Interface"},
	{"diff", "[N|path]", "show what the tools changed (click a file in the pane too)", false, "Files"},
	{"agents", "", "list the consultant and sub-agents", false, "Interface"},
	{"skills", "", "list available skills", false, "Interface"},
	{"trust", "[SERVER|clear]", "choose which MCP servers run without asking", false, "Interface"},
	{"mcp", "[on|off|reload|restart|NAME]", "show, switch on or off, reload or restart MCP servers", false, "Interface"},
	{"help", "", "show every command", false, "Interface"},
	{"exit", "", "quit yolo (/quit works too)", false, "Interface"},
}

// popupRows is how many commands the popup shows at once.
const popupRows = 8

// slashRow is one line of the popup.
type slashRow struct {
	name, usage, desc string
	needsArg          bool
}

// slashFilter returns what the user has typed after the slash, and whether the
// popup applies: the input is a single word starting with "/", nothing is
// running or being asked, and the user has not pressed esc on this text.
func (m *Model) slashFilter() (string, bool) {
	v := m.input.Value()
	closed := !strings.HasPrefix(v, "/") || strings.ContainsAny(v, " \n\t") ||
		m.busy() || m.picker != nil || m.question != nil || m.pending != nil || v == m.slashDismissed
	if closed {
		m.slashRowsCache = nil // the next time it opens, look at the skills again
		return "", false
	}
	return v[1:], true
}

// slashMatches lists the commands and user skills that match filter, exact name
// first, then names that start with it, then names that contain it. Built-in
// names win over skills with the same name.
func (m *Model) slashMatches(filter string) []slashRow {
	all := make([]slashRow, 0, len(slashCommands)+8)
	taken := map[string]bool{}
	for _, c := range slashCommands {
		all = append(all, slashRow{c.name, c.usage, c.desc, c.needsArg})
		taken[c.name] = true
	}
	for _, s := range skills.ForUser(m.eng.Skills()) {
		if taken[s.Name] {
			continue
		}
		desc := s.Description
		if len(desc) > 90 {
			desc = desc[:90] + "…"
		}
		all = append(all, slashRow{s.Name, "", desc + " (skill)", false})
	}
	f := strings.ToLower(filter)
	rank := func(name string) int {
		n := strings.ToLower(name)
		switch {
		case n == f:
			return 0
		case strings.HasPrefix(n, f):
			return 1
		case strings.Contains(n, f):
			return 2
		}
		return -1
	}
	var out []slashRow
	for _, r := range all {
		if rank(r.name) >= 0 {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i].name) < rank(out[j].name) })
	return out
}

// slashOpen returns the rows to show, with the cursor kept in range and moved
// back to the top whenever the typed text changes.
func (m *Model) slashOpen() ([]slashRow, bool) {
	filter, ok := m.slashFilter()
	if !ok {
		return nil, false
	}
	if m.slashSeen != filter || m.slashRowsCache == nil {
		m.slashSeen, m.slashCursor = filter, 0
		m.slashRowsCache = m.slashMatches(filter)
		if m.slashRowsCache == nil {
			m.slashRowsCache = []slashRow{}
		}
	}
	return m.slashRowsCache, true
}

// slashKey handles a key while the popup is open. It reports whether it used
// the key; anything else goes to the input as usual, so typing, backspace and
// paste keep working.
func (m *Model) slashKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	rows, ok := m.slashOpen()
	if !ok {
		return nil, false
	}
	n := len(rows)
	switch msg.String() {
	case "up", "shift+tab":
		if n > 0 {
			m.slashCursor = (m.slashCursor - 1 + n) % n
		}
		return nil, true
	case "down":
		if n > 0 {
			m.slashCursor = (m.slashCursor + 1) % n
		}
		return nil, true
	case "tab": // fill in the name and keep typing arguments
		if n > 0 {
			m.input.SetValue("/" + rows[m.slashCursor].name + " ")
		}
		return nil, true
	case "esc":
		m.slashDismissed = m.input.Value()
		return nil, true
	case "enter":
		if n == 0 {
			return nil, false // not a known name: let submit handle it
		}
		r := rows[m.slashCursor]
		if r.needsArg {
			m.input.SetValue("/" + r.name + " ")
			return nil, true
		}
		line := "/" + r.name
		m.input.Reset()
		m.history.add(histEntry{text: line})
		return m.command(line), true
	}
	return nil, false
}

// slashPanel renders the popup, to sit just above the input.
func (m *Model) slashPanel(width int) string {
	rows, ok := m.slashOpen()
	if !ok {
		return ""
	}
	onPop := func(c interface{ RGBA() (r, g, b, a uint32) }) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(c).Background(colPopout)
	}
	if len(rows) == 0 {
		return bar(onPop(colDim).Render("no command matches; enter sends it as it is"), width, colPopoutBar)
	}
	start := 0
	if m.slashCursor >= popupRows {
		start = m.slashCursor - popupRows + 1
	}
	end := min(start+popupRows, len(rows))
	nameWidth := 0
	for _, r := range rows[start:end] {
		nameWidth = max(nameWidth, len(r.name+" "+r.usage))
	}
	var lines []string
	for i := start; i < end; i++ {
		r := rows[i]
		label := strings.TrimSpace(r.name + " " + r.usage)
		label += strings.Repeat(" ", max(nameWidth-len(label), 0))
		marker, style := "  ", onPop(colText)
		if i == m.slashCursor {
			marker, style = "› ", onPop(colAccent).Bold(true)
		}
		room := width - 4 - lipgloss.Width(marker+"/"+label) - 2 // bar, padding, gap
		desc := ansi.Truncate(r.desc, max(room, 0), "…")
		lines = append(lines, style.Render(marker+"/"+label)+onPop(colDim).Render("  "+desc))
	}
	hint := "↑/↓ choose · enter run · tab complete · esc close"
	if len(rows) > popupRows {
		hint = strings.Replace(hint, "·", "· "+strconv.Itoa(m.slashCursor+1)+"/"+strconv.Itoa(len(rows))+" ·", 1)
	}
	lines = append(lines, onPop(colDim).Render(hint))
	return bar(strings.Join(lines, "\n"), width, colPopoutBar)
}

// helpText lists every command, grouped, plus the user's skills.
func (m *Model) helpText() string {
	var b strings.Builder
	group := ""
	for _, c := range slashCommands {
		if c.group != group {
			group = c.group
			b.WriteString("\n" + group + ":")
		}
		b.WriteString("\n  /" + strings.TrimSpace(c.name+" "+c.usage) + "  " + c.desc)
	}
	if list := skills.ForUser(m.eng.Skills()); len(list) > 0 {
		b.WriteString("\nSkills (type /name to start one):")
		for _, s := range list {
			b.WriteString("\n  /" + s.Name)
		}
	}
	b.WriteString("\n\nenter sends, alt+enter adds a line, esc cancels a running turn, shift+up/down scroll, ctrl+t shows tool details, ctrl+o the side pane, ctrl+v pastes an image")
	return "commands:" + b.String()
}
