// Package tui is the interactive terminal UI.
package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/fantasy"
	"charm.land/lipgloss/v2"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/engine"
	"github.com/undeadops/yolo/internal/instructions"
	"github.com/undeadops/yolo/internal/provider"
)

// Messages produced by background work.
type (
	textMsg   string
	toolMsg   struct{ name, input string }
	noticeMsg string
	switchMsg struct{ from, to string }
	doneMsg   struct {
		sessionID string
		err       error
	}
	modelsMsg struct {
		models, problems []string
	}
)

type Model struct {
	eng  *engine.Engine
	send func(tea.Msg)

	sessionID string
	modelRef  string

	blocks  []block
	vp      viewport.Model
	input   textarea.Model
	width   int
	height  int
	ready   bool
	cancel  context.CancelFunc
	pending *approvalMsg
	picker  *picker
}

// Run starts the TUI and blocks until it exits.
func Run(eng *engine.Engine, a *Approver, sessionID, modelRef string) error {
	m := New(eng, sessionID, modelRef)
	p := tea.NewProgram(m)
	a.Bind(p.Send)
	m.send = p.Send
	_, err := p.Run()
	return err
}

// New builds the model. Tests use it directly; Run wires it to a Program.
func New(eng *engine.Engine, sessionID, modelRef string) *Model {
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.Prompt = "> "
	ta.SetHeight(3)
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"))
	ta.Focus()

	m := &Model{
		eng:       eng,
		send:      func(tea.Msg) {},
		sessionID: sessionID,
		modelRef:  modelRef,
		vp:        viewport.New(),
		input:     ta,
	}
	if sessionID != "" {
		if msgs, err := eng.Store.Messages(sessionID); err == nil {
			m.blocks = fromMessages(msgs)
		}
	}
	if files := eng.Instructions(); len(files) > 0 {
		m.blocks = append(m.blocks, block{kind: blockNotice, text: "instructions: " + strings.Join(instructions.Paths(files), ", ")})
	}
	return m
}

func (m *Model) Init() tea.Cmd { return textarea.Blink }

func (m *Model) busy() bool { return m.cancel != nil }

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(msg.Width, msg.Height)
	case tea.KeyPressMsg:
		return m.handleKey(msg)
	case textMsg:
		m.blocks = appendAssistant(m.blocks, string(msg))
		m.refresh()
	case toolMsg:
		m.blocks = append(m.blocks, block{kind: blockTool, text: toolLine(msg.name, msg.input)})
		m.refresh()
	case noticeMsg:
		m.notice(string(msg))
	case switchMsg:
		m.notice(fmt.Sprintf("model %s -> %s", msg.from, msg.to))
	case approvalMsg:
		m.pending = &msg
	case modelsMsg:
		if m.picker != nil {
			m.picker.load(msg.models, msg.problems)
		}
	case doneMsg:
		m.cancel = nil
		m.pending = nil
		if msg.sessionID != "" {
			m.sessionID = msg.sessionID
		}
		if msg.err != nil && msg.err != context.Canceled {
			m.blocks = append(m.blocks, block{kind: blockError, text: msg.err.Error()})
		} else if msg.err != nil {
			m.notice("cancelled (nothing from this turn was saved)")
		}
		m.refresh()
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m *Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.picker != nil {
		m.handlePickerKey(msg)
		return m, nil
	}
	if m.pending != nil {
		return m, m.answerApproval(msg.String())
	}
	switch msg.String() {
	case "ctrl+c":
		if m.busy() {
			m.cancel()
			return m, nil
		}
		return m, tea.Quit
	case "esc":
		if m.busy() {
			m.cancel()
		}
		return m, nil
	case "pgup", "pgdown":
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		return m, cmd
	case "enter":
		return m, m.submit()
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m *Model) handlePickerKey(msg tea.KeyPressMsg) {
	switch k := msg.String(); k {
	case "esc", "ctrl+c":
		m.picker = nil
	case "enter":
		if ref, ok := m.picker.selected(); ok {
			m.modelRef = ref
			m.notice("model set to " + ref)
			m.picker = nil
		}
	case "up", "ctrl+p", "shift+tab":
		m.picker.move(-1)
	case "down", "ctrl+n", "tab":
		m.picker.move(1)
	case "backspace":
		m.picker.backspace()
	default:
		if text := tea.Key(msg).Text; text != "" {
			m.picker.typeText(text)
		}
	}
}

func (m *Model) answerApproval(k string) tea.Cmd {
	var ans approvalAnswer
	switch k {
	case "y":
		ans = answerYes
	case "a":
		ans = answerAlways
	case "n", "esc":
		ans = answerNo
	default:
		return nil
	}
	m.pending.reply <- ans
	m.pending = nil
	return nil
}

func (m *Model) submit() tea.Cmd {
	text := strings.TrimSpace(m.input.Value())
	if text == "" || m.busy() {
		return nil
	}
	if strings.HasPrefix(text, "/") {
		m.input.Reset()
		return m.command(text)
	}
	if m.modelRef == "" {
		m.notice("no model selected: type /model to list them, then /model provider/model (or set \"model\" in the config). Your message is still in the box.")
		return nil
	}
	m.input.Reset()
	m.blocks = append(m.blocks, block{kind: blockUser, text: text})
	m.refresh()
	return m.startTurn(text)
}

func (m *Model) startTurn(prompt string) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	turn := engine.Turn{SessionID: m.sessionID, ModelRef: m.modelRef, Prompt: prompt}
	send := m.send
	return func() tea.Msg {
		res, err := m.eng.Run(ctx, turn, engine.Events{
			Notice:      func(t string) { send(noticeMsg(t)) },
			Text:        func(d string) { send(textMsg(d)) },
			ToolCall:    func(n, in string) { send(toolMsg{n, in}) },
			ModelSwitch: func(f, t string) { send(switchMsg{f, t}) },
		})
		return doneMsg{sessionID: res.SessionID, err: err}
	}
}

func (m *Model) notice(text string) {
	m.blocks = append(m.blocks, block{kind: blockNotice, text: text})
	m.refresh()
}

func (m *Model) command(line string) tea.Cmd {
	name, arg, _ := strings.Cut(line, " ")
	arg = strings.TrimSpace(arg)
	switch name {
	case "/quit", "/exit":
		return tea.Quit
	case "/new":
		m.sessionID, m.blocks = "", nil
		m.notice("new session")
	case "/model":
		return m.modelCommand(arg)
	case "/sessions":
		m.listSessions()
	case "/resume":
		m.resume(arg)
	default:
		m.notice("commands: /model [provider[/model]]  /sessions  /resume <id>  /new  /quit\n" +
			"enter sends, alt+enter adds a line, esc cancels a running turn, pgup/pgdn scroll")
	}
	return nil
}

func (m *Model) modelCommand(arg string) tea.Cmd {
	if _, isProvider := m.eng.Config.Provider[arg]; arg == "" || isProvider {
		m.picker = newPicker(m.modelRef)
		return listModels(m.eng.Config, arg)
	}
	providerID, _, err := config.ParseModelRef(arg)
	if err == nil {
		_, known := m.eng.Config.Provider[providerID]
		if !known {
			err = fmt.Errorf("unknown provider %q", providerID)
		}
	}
	if err != nil {
		m.blocks = append(m.blocks, block{kind: blockError, text: err.Error()})
		m.refresh()
		return nil
	}
	m.modelRef = arg
	m.notice("model set to " + arg)
	return nil
}

// listModels asks each provider what it offers (or just only, when set).
func listModels(cfg *config.Config, only string) tea.Cmd {
	return func() tea.Msg {
		models, problems := modelLines(context.Background(), cfg, only)
		return modelsMsg{models: models, problems: problems}
	}
}

// modelLines returns provider/model references in sorted order, plus one line
// per provider that could not be queried. Anthropic entries come from config.
func modelLines(ctx context.Context, cfg *config.Config, only string) (models, problems []string) {
	ids := make([]string, 0, len(cfg.Provider))
	for id := range cfg.Provider {
		if only == "" || id == only {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	for _, id := range ids {
		p := cfg.Provider[id]
		if p.Type != config.TypeOpenAICompat {
			names := make([]string, 0, len(p.Models))
			for name := range p.Models {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				models = append(models, id+"/"+name)
			}
			if len(names) == 0 {
				problems = append(problems, id+": no models listed in config; use /model "+id+"/<model id>")
			}
			continue
		}
		found, err := provider.DiscoverModels(ctx, p)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", id, err))
			continue
		}
		for _, name := range found {
			models = append(models, id+"/"+name)
		}
	}
	return models, problems
}

func (m *Model) listSessions() {
	infos, err := m.eng.Store.List(15)
	if err != nil {
		m.blocks = append(m.blocks, block{kind: blockError, text: err.Error()})
		m.refresh()
		return
	}
	lines := make([]string, 0, len(infos))
	for _, s := range infos {
		lines = append(lines, fmt.Sprintf("%s  %s  %s", s.ID, s.UpdatedAt.Format("01-02 15:04"), s.Title))
	}
	if len(lines) == 0 {
		lines = append(lines, "no sessions yet")
	}
	m.notice(strings.Join(lines, "\n"))
}

func (m *Model) resume(id string) {
	if id == "" {
		m.listSessions()
		return
	}
	info, err := m.eng.Store.Get(id)
	var history []fantasy.Message
	if err == nil {
		history, err = m.eng.Store.Messages(id)
	}
	if err != nil {
		m.blocks = append(m.blocks, block{kind: blockError, text: err.Error()})
		m.refresh()
		return
	}
	m.sessionID, m.modelRef = info.ID, info.Model
	m.blocks = fromMessages(history)
	m.notice(fmt.Sprintf("resumed %s on %s", info.ID, info.Model))
}

func (m *Model) resize(w, h int) {
	m.width, m.height, m.ready = w, h, true
	m.input.SetWidth(w)
	m.vp.SetWidth(w)
	m.vp.SetHeight(max(h-m.input.Height()-3, 3))
	m.refresh()
}

func (m *Model) refresh() {
	if !m.ready {
		return
	}
	atBottom := m.vp.AtBottom()
	m.vp.SetContent(render(m.blocks, m.width))
	if atBottom {
		m.vp.GotoBottom()
	}
}

var headerStyle = lipgloss.NewStyle().Bold(true)

func (m *Model) View() tea.View {
	if !m.ready {
		return tea.NewView("starting…")
	}
	session := m.sessionID
	if session == "" {
		session = "new"
	}
	model := m.modelRef
	if model == "" {
		model = "no model (/model)"
	}
	header := headerStyle.Render("yolo") + "  " + model + "  [" + session + "]"
	body := m.vp.View()
	if m.picker != nil {
		body = m.picker.view(m.width, m.vp.Height())
	}
	var v tea.View
	v.AltScreen = true
	v.SetContent(strings.Join([]string{header, body, m.statusLine(), m.input.View()}, "\n"))
	return v
}

func (m *Model) statusLine() string {
	switch {
	case m.picker != nil:
		return toolStyle.Render("choosing a model")
	case m.pending != nil:
		return noticeStyle.Render(fmt.Sprintf("allow %s? %s   [y]es [n]o [a]lways", m.pending.action, oneLine(m.pending.detail)))
	case m.busy():
		return toolStyle.Render("working… (esc to cancel)")
	}
	return toolStyle.Render("/help for commands")
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return s
}
