package tui

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/provider"
)

func lines(n int) string {
	var out []string
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf("log line %d", i))
	}
	return strings.Join(out, "\n")
}

func paste(m *Model, text string) { m.Update(tea.PasteMsg{Content: text}) }

func TestSmallPasteGoesInAsIs(t *testing.T) {
	m, _ := newModel(t)
	paste(m, "just two\nlines")
	if got := m.input.Value(); got != "just two\nlines" {
		t.Fatalf("value = %q", got)
	}
	if len(m.pastes.items) != 0 {
		t.Fatal("nothing should be stored for a small paste")
	}
}

func TestLargePasteCollapsesToPlaceholder(t *testing.T) {
	m, _ := newModel(t)
	paste(m, lines(12))
	if got := m.input.Value(); got != "[Pasted text #1 +12 lines]" {
		t.Fatalf("value = %q", got)
	}
	if m.pastes.items[1] != lines(12) {
		t.Fatal("the full text must be kept aside")
	}
	paste(m, strings.Repeat("x", 450)) // one very long line also collapses
	if got := m.input.Value(); got != "[Pasted text #1 +12 lines][Pasted text #2 +1 line]" {
		t.Fatalf("value = %q", got)
	}
}

func TestPasteNormalizesLineEndings(t *testing.T) {
	m, _ := newModel(t)
	paste(m, strings.ReplaceAll(lines(5), "\n", "\r\n"))
	if got := m.pastes.items[1]; strings.Contains(got, "\r") || got != lines(5) {
		t.Fatalf("stored %q", got)
	}
}

func TestSendExpandsPlaceholdersButTranscriptStaysCompact(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	m, _ := newModel(t)
	m.eng.Config.Provider["fake"] = config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL}}
	m.eng.Models = provider.NewCatalog()
	var got []tea.Msg
	m.send = func(msg tea.Msg) { got = append(got, msg) }

	typeText(m, "why does this fail? ")
	paste(m, lines(30))
	_, cmd := m.Update(press("enter"))
	for _, msg := range append(got, runCmd(cmd)...) {
		m.Update(msg)
	}

	if !strings.Contains(body, "log line 1\\nlog line 2") || !strings.Contains(body, "log line 30") || strings.Contains(body, "Pasted text") {
		t.Fatalf("the model must receive the real text, not the placeholder: %.300s", body)
	}
	if m.blocks[0].kind != blockUser || m.blocks[0].text != "why does this fail? [Pasted text #1 +30 lines]" {
		t.Fatalf("transcript block = %+v", m.blocks[0])
	}
	if len(m.pastes.items) != 0 {
		t.Fatal("stored pastes are cleared after sending")
	}
	if strings.Contains(plain(m.vp.View()), "log line 7") {
		t.Fatal("the transcript should show the placeholder, not the paste")
	}
}

func TestBackspaceRemovesWholePlaceholder(t *testing.T) {
	m, _ := newModel(t)
	typeText(m, "see: ")
	paste(m, lines(8))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	if got := m.input.Value(); got != "see: " {
		t.Fatalf("value = %q", got)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	if got := m.input.Value(); got != "see:" {
		t.Fatalf("ordinary backspace still works: %q", got)
	}
}

func TestExpandLeavesUnknownPlaceholders(t *testing.T) {
	var p pastes
	p.add("real")
	if got := p.expand("a [Pasted text #1 +1 line] b [Pasted text #9 +3 lines]"); got != "a real b [Pasted text #9 +3 lines]" {
		t.Fatalf("got %q", got)
	}
}

func TestPasteIgnoredWhileAPickerOrApprovalIsOpen(t *testing.T) {
	m, _ := newModel(t)
	openPicker(t, m, "")
	paste(m, lines(10))
	if m.input.Value() != "" || len(m.pastes.items) != 0 {
		t.Fatal("a paste must not leak into the prompt behind the picker")
	}
	m.Update(press("esc"))
	m.pending = &approvalMsg{action: "bash"}
	paste(m, "rm -rf")
	if m.input.Value() != "" {
		t.Fatal("a paste must not answer or fill an approval")
	}
}

func TestPasteIntoAQuestionAnswer(t *testing.T) {
	m, _ := newModel(t)
	_, answers := ask(t, m, "What is the error?")
	paste(m, lines(9))
	m.Update(press("enter"))
	got := wait(t, answers)
	if got.Text != lines(9) {
		t.Fatalf("the model must get the full paste, got %q", got.Text)
	}
	if last := m.blocks[len(m.blocks)-1]; last.kind != blockQuestion || strings.Count(last.text, "\n") > longUserLines {
		t.Fatalf("the recorded answer should be shortened: %q", last.text)
	}
}

func TestLongUserMessagesAreShortenedInTheTranscript(t *testing.T) {
	var md mdCache
	out := plain(render([]block{{kind: blockUser, text: lines(40)}}, renderOpts{width: 60, md: &md}))
	if !strings.Contains(out, "log line 1") || strings.Contains(out, "log line 20") || !strings.Contains(out, "+35 more lines") {
		t.Fatalf("out = %s", out)
	}
	short := plain(render([]block{{kind: blockUser, text: lines(5)}}, renderOpts{width: 60, md: &md}))
	if !strings.Contains(short, "log line 5") || strings.Contains(short, "more lines") {
		t.Fatalf("short messages stay whole: %s", short)
	}
}
