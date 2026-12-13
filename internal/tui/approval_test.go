package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/mcp"
)

// pending opens an approval prompt on the model the way the approver would.
func pending(m *Model, action, detail string) chan approvalAnswer {
	reply := make(chan approvalAnswer, 1)
	m.Update(approvalMsg{action: action, detail: detail, reply: reply})
	return reply
}

func lineOf(view, needle string) int {
	for i, l := range strings.Split(view, "\n") {
		if strings.Contains(l, needle) {
			return i
		}
	}
	return -1
}

func TestApprovalPromptSitsJustAboveTheInput(t *testing.T) {
	m, _ := newModel(t)
	before := plain(m.View().Content)
	pending(m, "bash", "ls -la")
	after := plain(m.View().Content)

	prompt, input := lineOf(after, "Allow bash?"), lineOf(after, "yolo ·")
	if prompt < 0 || input < 0 || prompt > input {
		t.Fatalf("the prompt (line %d) must be above the input box (line %d):\n%s", prompt, input, after)
	}
	keys := lineOf(after, "[y] yes")
	if keys < prompt || keys > input {
		t.Fatalf("the key hints (line %d) belong between the prompt and the input", keys)
	}
	footer := after[strings.LastIndex(after, "\n"):]
	if strings.Contains(footer, "Allow") || !strings.Contains(plain(m.statusLine(100)), "waiting for your answer above") {
		t.Fatal("the footer should only point up at the prompt, not hold it")
	}
	if strings.Count(before, "\n") != strings.Count(after, "\n") {
		t.Fatal("the screen must keep its height while the prompt is open")
	}
}

func TestApprovalPromptShowsMCPCallsReadably(t *testing.T) {
	m, _ := newModel(t)
	code := "// eBay - Cleveland RTZ 58 Tour Rack\nawait page.goto('https://www.ebay.com')\n" + strings.Repeat("await page.click('.item')\n", 30)
	pending(m, mcp.ApprovalAction("browse", "execute"), code)
	view := plain(m.View().Content)

	for _, want := range []string{"Allow browse › execute?", "// eBay - Cleveland RTZ 58 Tour Rack", "await page.goto('https://www.ebay.com')", "more lines", "[a] always execute", "[s] everything from browse"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q in:\n%s", want, view)
		}
	}
	if strings.Contains(view, `\n`) || strings.Contains(view, "mcp:") {
		t.Fatalf("details should read as text, not escaped JSON or internal names:\n%s", view)
	}
}

func TestApprovalPromptColoursEditDiffsAndOffersNoServerKeyForBuiltins(t *testing.T) {
	m, _ := newModel(t)
	pending(m, "edit_file", "main.go\n-old line\n+new line")
	raw := m.View().Content
	if !strings.Contains(raw, "old line") || !strings.Contains(raw, "new line") {
		t.Fatal("the diff should be shown")
	}
	if !strings.Contains(raw, "38;2;224;108;117") || !strings.Contains(raw, "38;2;152;195;121") {
		t.Fatal("removed lines should be red and added lines green")
	}
	if strings.Contains(plain(raw), "[s]") {
		t.Fatal("only MCP tools have a server to trust")
	}
}

func TestApprovalPromptStaysWithinASmallScreen(t *testing.T) {
	m, _ := newModel(t)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 14})
	pending(m, "bash", strings.Repeat("echo something long\n", 80))
	view := plain(m.View().Content)
	if n := strings.Count(view, "\n") + 1; n != 14 {
		t.Fatalf("the screen is %d lines, want 14", n)
	}
	if !strings.Contains(view, "[y] yes") || !strings.Contains(view, "yolo ·") {
		t.Fatalf("keys and input must stay visible:\n%s", view)
	}
}

func TestApprovalKeys(t *testing.T) {
	cases := []struct {
		action string
		key    tea.KeyPressMsg
		want   approvalAnswer
		ok     bool
	}{
		{"bash", press("y"), answerYes, true},
		{"bash", press("a"), answerAlways, true},
		{"bash", press("n"), answerNo, true},
		{"bash", press("esc"), answerNo, true},
		{"bash", press("s"), 0, false}, // not an MCP tool
		{"bash", press("x"), 0, false},
		{mcp.ApprovalAction("browse", "execute"), press("s"), answerServer, true},
	}
	for _, c := range cases {
		m, _ := newModel(t)
		reply := pending(m, c.action, "d")
		m.Update(c.key)
		select {
		case got := <-reply:
			if !c.ok || got != c.want {
				t.Errorf("%s %v: answered %d", c.action, c.key, got)
			}
			if m.pending != nil {
				t.Errorf("%s: the prompt should close", c.action)
			}
		default:
			if c.ok {
				t.Errorf("%s %v: expected an answer", c.action, c.key)
			}
			if m.pending == nil {
				t.Errorf("%s: an ignored key must leave the prompt open", c.action)
			}
		}
	}
}

func TestCtrlCCancelsTheTurnFromAPrompt(t *testing.T) {
	m, _ := newModel(t)
	cancelled := false
	m.cancel = func() { cancelled = true }
	pending(m, "bash", "ls")
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl}))
	if !cancelled {
		t.Fatal("ctrl+c should cancel the running turn")
	}
}

// bound builds a model whose approver really round-trips through the UI.
func bound(t *testing.T) (*Model, *Approver) {
	t.Helper()
	m, _ := newModel(t)
	a := NewApprover()
	m.appr = a
	return m, a
}

// ask runs Approve in the background and delivers its prompt to the model.
func approve(t *testing.T, m *Model, a *Approver, action string) (answered chan bool) {
	t.Helper()
	msgs := make(chan tea.Msg, 1)
	a.Bind(func(msg tea.Msg) { msgs <- msg })
	answered = make(chan bool, 1)
	go func() {
		ok, _ := a.Approve(context.Background(), action, "detail")
		answered <- ok
	}()
	select {
	case msg := <-msgs:
		m.Update(msg)
		return answered
	case ok := <-answered:
		answered <- ok // no prompt was needed
		return answered
	case <-time.After(2 * time.Second):
		t.Fatal("neither a prompt nor an answer")
	}
	return nil
}

func result(t *testing.T, ch chan bool) bool {
	t.Helper()
	select {
	case ok := <-ch:
		return ok
	case <-time.After(2 * time.Second):
		t.Fatal("no answer")
	}
	return false
}

func TestServerWideAllowSkipsLaterPromptsFromThatServerOnly(t *testing.T) {
	m, a := bound(t)
	ch := approve(t, m, a, mcp.ApprovalAction("browse", "execute"))
	m.Update(press("s"))
	if !result(t, ch) {
		t.Fatal("s allows this call")
	}
	if !result(t, approve(t, m, a, mcp.ApprovalAction("browse", "tabs"))) || m.pending != nil {
		t.Fatal("other tools of the same server should no longer ask")
	}
	ch = approve(t, m, a, mcp.ApprovalAction("cairn", "search"))
	if m.pending == nil {
		t.Fatal("another server must still ask")
	}
	m.Update(press("n"))
	if result(t, ch) {
		t.Fatal("denied")
	}
}

func TestAskExceptionsStillPromptOnATrustedServer(t *testing.T) {
	m, a := bound(t)
	a.SetAlwaysAsk(func(server, tool string) bool { return server == "browse" && tool == "execute" })
	a.TrustServer("browse")

	if !result(t, approve(t, m, a, mcp.ApprovalAction("browse", "tabs"))) {
		t.Fatal("tabs is covered by the server grant")
	}
	first := approve(t, m, a, mcp.ApprovalAction("browse", "execute"))
	if m.pending == nil {
		t.Fatal("execute is an exception and must still ask")
	}
	m.Update(press("a")) // an explicit "always" for that one tool overrides the exception
	if !result(t, first) {
		t.Fatal("always allows this call")
	}
	if !result(t, approve(t, m, a, mcp.ApprovalAction("browse", "execute"))) || m.pending != nil {
		t.Fatal("always on a tool beats the server's exception list")
	}
}

func TestTrustCommandListsGrantsAndRevokesIndividually(t *testing.T) {
	m, a := bound(t)
	m.eng.MCP = mcp.NewManager(map[string]config.MCPServer{
		"browse": {Type: config.MCPRemote, URL: "http://x/mcp", Ask: []string{"execute"}},
		"cairn":  {Type: config.MCPRemote, URL: "http://y/mcp", Trust: true},
	}, nil, mcp.Options{})
	defer m.eng.MCP.Close()
	m.eng.Config.MCP = map[string]config.MCPServer{
		"browse": {Type: config.MCPRemote, URL: "http://x/mcp", Ask: []string{"execute"}},
		"cairn":  {Type: config.MCPRemote, URL: "http://y/mcp", Trust: true},
	}

	m.command("/trust")
	if got := lastNotice(t, m); !strings.Contains(got, "nothing yet") || !strings.Contains(got, "cairn is trusted in the config") {
		t.Fatalf("empty listing = %q", got)
	}

	m.command("/trust browse")
	if got := lastNotice(t, m); !strings.Contains(got, "except execute, which still ask") {
		t.Fatalf("grant note = %q", got)
	}
	a.mu.Lock()
	a.allowed["bash"] = true
	a.allowed[mcp.ApprovalAction("cairn", "search")] = true
	a.mu.Unlock()
	m.command("/trust")
	got := lastNotice(t, m)
	for _, want := range []string{"1. everything from browse (except execute)", "2. bash", "3. cairn › search", "/trust off N"} {
		if !strings.Contains(got, want) {
			t.Errorf("listing missing %q:\n%s", want, got)
		}
	}

	m.command("/trust off 2")      // by number
	m.command("/trust off search") // by the tool part
	m.command("/trust")
	if got := lastNotice(t, m); !strings.Contains(got, "1. everything from browse") || strings.Contains(got, "bash") || strings.Contains(got, "cairn › search") {
		t.Fatalf("only the server grant should remain:\n%s", got)
	}
	m.command("/trust off browse") // by name
	if grants := a.Grants(); len(grants) != 0 {
		t.Fatalf("grants = %+v", grants)
	}

	m.command("/trust off nothing-like-this")
	if !strings.Contains(lastNotice(t, m), "nothing allowed matches") {
		t.Fatal("an unknown name should be explained")
	}
	m.command("/trust off 9")
	if !strings.Contains(lastNotice(t, m), "no grant number 9") {
		t.Fatal("an out-of-range number should be explained")
	}
	m.command("/trust off")
	if !strings.Contains(lastNotice(t, m), "usage: /trust off") {
		t.Fatal("usage hint expected")
	}
	m.command("/trust ghost")
	if !strings.Contains(lastNotice(t, m), `no MCP server named "ghost"`) {
		t.Fatal("an unknown server should be refused")
	}

	a.TrustServer("browse")
	a.mu.Lock()
	a.allowed["bash"] = true
	a.mu.Unlock()
	m.command("/trust clear")
	if len(a.Grants()) != 0 {
		t.Fatal("clear takes everything back")
	}
}

func TestPromptsReturnAfterRevokingAGrant(t *testing.T) {
	m, a := bound(t)
	a.TrustServer("browse")
	if !result(t, approve(t, m, a, mcp.ApprovalAction("browse", "tabs"))) {
		t.Fatal("granted")
	}
	if !a.Revoke(grant{server: "browse"}) || a.Revoke(grant{server: "browse"}) {
		t.Fatal("revoking reports whether there was a grant")
	}
	approve(t, m, a, mcp.ApprovalAction("browse", "tabs"))
	if m.pending == nil {
		t.Fatal("after revoking, the server asks again")
	}
}

func TestTrustCommandWithoutAnApprover(t *testing.T) {
	m, _ := newModel(t)
	m.command("/trust")
	if !strings.Contains(lastNotice(t, m), "cannot be changed here") {
		t.Fatalf("got %q", lastNotice(t, m))
	}
	_ = fmt.Sprint()
}

func TestPromptLeavesTheScreenOnceAnswered(t *testing.T) {
	m, _ := newModel(t)
	before := plain(m.View().Content)
	pending(m, "bash", "ls")
	if !strings.Contains(plain(m.View().Content), "Allow bash?") {
		t.Fatal("setup: the prompt should be showing")
	}
	m.Update(press("y"))
	after := plain(m.View().Content)
	if after != before {
		t.Fatalf("the screen must return exactly to how it was:\n--- before\n%s\n--- after\n%s", before, after)
	}
}
