package tui

import (
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/undeadops/yolo/internal/engine"
	"github.com/undeadops/yolo/internal/skills"
)

// commandRow is a registered slash command with its description and whether it
// takes arguments (when the user types nothing after /NAME).
type commandRow struct {
	name      string // bare name, without leading slash
	takesArgs bool   // false means: enter runs it directly; true: insert and wait for args
	desc      string // short description shown next to the name in popup
}

// slashCommands lists all built-in slash commands with their descriptions.
var slashCommands = []commandRow{
	{"exit", true, "exits yolo"},
	{"model", true, "select or change model (opens picker if no argument)"},
	{"sessions", false, "list recent sessions"},
	{"resume", true, "open a previous session by id (lists if no argument)"},
	{"new", false, "start a fresh session"},
	{"compact", false, "summarise older turns to reduce context size"},
	{"undo", true, "remove a turn (optional number of turns)"},
	{"redo", true, "re-add an undone turn"},
	{"tools", false, "show or hide tool details in the transcript"},
	{"consult", true, "ask another model (configured or explicit)"},
	{"agents", false, "list configured consultant and sub-agents"},
	{"trust", true, "manage which servers/tools are allowed without asking"},
	{"image", true, "send an image file"},
	{"mcp", true, "manage MCP servers (reload/restart/list)"},
	{"skills", false, "list available skills"},
	{"quit", true, "alias for exit"},
}

// slashState tracks an open popup listing available slash commands.
type slashState struct {
	filter    string // what the user typed after /, used for filtering
	cursor    int    // cursor position into filtered list (index 0 = top)
	available []displayRow
	showHelp  string // non-empty = render help text instead of command list
}

type displayRow struct {
	commandRow
	noArgsHint string // "(no args)" or empty for commands that take arguments
}

// newSlashState creates a popup state showing all commands (no filter).
func newSlashState() *slashState {
	return &slashState{filter: "", cursor: 0}
}

func (m *Model) showSlashPopup() {
	m.slashCmd = newSlashState()
	m.slashCmd.rebuild(m.modelRef, m.eng)
}

func (m *Model) hideSlashPopup() {
	m.slashCmd = nil
}

func (s *slashState) rebuild(modelRef string, eng *engine.Engine) {
	// Build a list of all available command names: built-ins + skills.
	builtInNames := make(map[string]bool)
	for _, c := range slashCommands {
		builtInNames[c.name] = true
	}

	all := make([]string, 0, len(slashCommands)+20)
	for _, c := range slashCommands {
		all = append(all, c.name)
	}

	// Pull dynamic skill names.
	if eng != nil {
		for _, sk := range eng.Skills() {
			name := strings.ToLower(sk.Name)
			if !builtInNames[name] && name != "help" {
				all = append(all, name)
			}
		}
	}

	// Always include a virtual help entry (not subject to filtering).
	all = append(all, "help")

	sort.Strings(all)

	s.available = nil
	for _, name := range all {
		prefix := strings.ToLower(s.filter)
		if prefix == "" || strings.Contains(name, prefix) {
			row := displayRow{}
			// find built-in description by name.
			for _, c := range slashCommands {
				if c.name == name {
					row.commandRow = c
					break
				}
			}
			if row.name == "" {
				// it's a skill, give a generic description.
				if eng != nil {
					for _, sk := range eng.Skills() {
						skName := strings.ToLower(sk.Name)
						if skName == name {
							desc := sk.Description
							if len(desc) > 80 {
								desc = desc[:80] + "…"
							}
							row.desc = desc
							break
						}
					}
				}
			}
			if row.takesArgs {
				row.noArgsHint = ""
			} else {
				row.noArgsHint = " (no args)"
			}
			s.available = append(s.available, row)
		}
	}

	// Clamp cursor.
	s.cursor = 0
	if len(s.available) > 0 {
		s.cursor = min(len(s.available)-1, s.cursor)
	}
}

func (s *slashState) move(delta int) {
	if len(s.available) == 0 {
		return
	}
	s.cursor = (s.cursor + delta + len(s.available)) % len(s.available)
}

// selected returns the bare name of the currently selected command, or "" if
// no popup items exist.
func (s *slashState) selected() string {
	if s.cursor < 0 || s.cursor >= len(s.available) {
		return ""
	}
	return "/" + s.available[s.cursor].name
}

// selectedTakesArgs reports whether the currently selected command expects
// user-typed arguments after its name.
func (s *slashState) selectedTakesArgs() bool {
	row := s.selected()
	for _, c := range slashCommands {
		if "/"+c.name == row {
			return c.takesArgs
		}
	}
	return true // skills take arguments (text to feed them)
}

// popDown renders the popup as a block of lines.
func (s *slashState) view(width int, maxLines int) string {
	if s.showHelp != "" {
		return bar(s.showHelp, width, colPopoutBar)
	}

	onPopout := func(c interface{ RGBA() (r, g, b, a uint32) }) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(c).Background(colPopout)
	}

	lines := []string{
		onPopout(colText).Bold(true).Render("Slash commands"),
	}

	for _, c := range s.available {
		line := "  /" + c.name
		if c.noArgsHint != "" {
			line += onPopout(colDim).Render(c.noArgsHint)
		} else if c.desc != "" {
			line += " · " + onPopout(colDim).Render(c.desc)
		}
		lines = append(lines, line)
	}

	if len(s.available) == 0 {
		lines = append(lines, "  no slash commands match")
	}

	maxLines = max(0, min(maxLines-1, len(lines))) // leave 1 line for the gap
	out := make([]string, 0, maxLines)
	for i := 0; i < maxLines; i++ {
		out = append(out, lines[i])
	}

	return bar(strings.Join(out, "\n"), width, colPopoutBar)
}

// slashKeyDown handles keypresses when the slash popup is open.
func (m *Model) slashKeyDown(msg tea.KeyPressMsg) tea.Cmd {
	sl := m.slashCmd
	if sl == nil {
		return nil
	}

	key := msg.String()

	switch key {
	case "esc", "ctrl+c":
		m.hideSlashPopup()
		return nil
	case "up", "k", "shift+tab":
		sl.move(-1)
		return nil
	case "down", "j", "tab":
		sl.move(1)
		return nil
	case "enter":
		if len(sl.available) == 0 {
			m.hideSlashPopup()
			return nil
		}
		cmdName := sl.selected() // "/name"

		// Special case: show the full help panel.
		if cmdName == "/help" {
			sl.showHelp = m.slashHelpView(m.width, 25)
			return nil
		}

		m.hideSlashPopup()

		takesArgs := sl.selectedTakesArgs()
		if takesArgs {
			// Insert the command name into input, leave ready for arguments.
			m.input.SetValue(cmdName)
			return nil
		}

		// No arguments: submit directly.
		m.history.add(histEntry{text: cmdName})
		return m.command(cmdName)
	case "backspace":
		if sl.filter == "" {
			m.hideSlashPopup()
			return nil
		}
		r := []rune(sl.filter)
		sl.filter = string(r[:len(r)-1])
		sl.cursor = 0
		sl.rebuild(m.modelRef, m.eng)
		return nil
	default:
		if len(key) == 1 {
			sl.filter += key
			sl.cursor = 0
			sl.rebuild(m.modelRef, m.eng)
		}
	}
	return nil
}

// slashHelpView renders the full help panel.
func (m *Model) slashHelpView(width int, maxLines int) string {
	onPopout := func(c interface{ RGBA() (r, g, b, a uint32) }) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(c).Background(colPopout)
	}

	lines := []string{
		onPopout(colText).Bold(true).Render("Slash commands"),
		onPopout(colDim).Render("(type /<name> to start one)"),
	}

	// Category headings.
	type cat struct {
		name  string
		items []commandRow
	}

	cats := []cat{
		{"Exit", []commandRow{slashCommands[0]}},                                         // exit
		{"Models", slashCommands[1:2]},                                                   // model, tools
		{"Sessions", []commandRow{slashCommands[2], slashCommands[3], slashCommands[4]}}, // sessions, resume, new
		{"Turns", []commandRow{slashCommands[5], slashCommands[6], slashCommands[7]}},    // compact, undo, redo
		{"Transcript", []commandRow{slashCommands[8]}},                                   // tools
		{"Consult", []commandRow{slashCommands[9]}},                                      // consult
		{"Agents & Trust", []commandRow{slashCommands[10], slashCommands[11]}},           // agents, trust
		{"Extras", slashCommands[12:16]},                                                 // image, mcp, skills, quit
	}

	for _, cat := range cats {
		lines = append(lines, onPopout(colText).Bold(true).Render(cat.name))
		for _, item := range cat.items {
			var line string
			switch item.name {
			case "exit":
				line = "  /" + item.name + " <code> — exits yolo with a tagline and continue command (see README)"
			case "model":
				line = "  /" + item.name + " [<provider/model>] — select or change model (opens a picker if no argument)"
			case "sessions":
				line = "  /" + item.name + " — list recent sessions (id, date, title)"
			case "resume":
				line = "  /" + item.name + " <id> — resume a specific session (lists recent if no id)"
			case "new":
				line = "  /" + item.name + " — start a fresh session (history, blocks cleared)"
			case "compact":
				line = "  /" + item.name + " — summarise older turns to reduce context size (uses the same model)"
			case "undo":
				line = "  /" + item.name + " [<N>] — remove a turn from the session (optional undo count)"
			case "redo":
				line = "  /" + item.name + " [<N>] — re-add an undone turn"
			case "tools":
				line = "  /" + item.name + " — toggle showing/hiding tool call details in the transcript (ctrl+t)"
			case "consult":
				line = "  /" + item.name + " [provider/model] QUESTION — ask another model (configured or explicit)"
			case "agents":
				line = "  /" + item.name + " — list configured consultant and sub-agents (see README for setup)"
			case "trust":
				line = "  /" + item.name + " [SERVER|N|clear] — manage which servers/tools are allowed without asking"
			case "image":
				line = "  /" + item.name + " <path> — send an image file (png, jpg, gif, webp)"
			case "mcp":
				line = "  /" + item.name + " [reload|restart NAME] — manage MCP server connections (see README)"
			case "skills":
				line = "  /" + item.name + " — list available skills (type /<skillname> to start one)"
			case "quit":
				line = "  /" + item.name + " <code> — alias for exit (see README)"
			default:
				line = "  /" + item.name + " — skill (see /skills)"
			}
			lines = append(lines, line)
		}
		lines = append(lines, "")
	}

	// Dynamic skills.
	skillList := m.eng.Skills()
	var skillNames []string
	for _, sk := range skillList {
		skillNames = append(skillNames, strings.ToLower(sk.Name))
	}
	sort.Strings(skillNames)

	if len(skillNames) > 0 {
		lines = append(lines, onPopout(colText).Bold(true).Render("Skills"))
		for _, sn := range skillNames {
			line := "  /" + sn
			if len(sn) <= 40 {
				line += " — "
			} else {
				sk, ok := skills.Find(skillList, sn)
				if ok {
					d := sk.Description
					if len(d) > 40 {
						d = d[:40] + "…"
					}
					line += d
				} else {
					line += " (see /skills)"
				}
			}
			lines = append(lines, line)
		}
		lines = append(lines, "")
	}

	lines = append(lines, dimStyle.Render("↑/↓ select · enter inserts or runs — esc dismiss"))

	// Trim to maxLines.
	if len(lines) > maxLines-2 { // leave room for status/padding
		lines = lines[:maxLines-2]
	}

	return strings.Join(lines, "\n")
}
