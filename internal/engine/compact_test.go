package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/session"
)

// chatServer tells summarization requests (they carry the summarizer's system
// prompt) apart from chat turns and records both.
type chatServer struct {
	*httptest.Server
	mu          sync.Mutex
	chats       []string
	summaries   []string
	failSummary bool
}

func newChatServer(t *testing.T) *chatServer {
	t.Helper()
	cs := &chatServer{}
	cs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		cs.mu.Lock()
		isSummary := strings.Contains(body, "You compress a conversation")
		if isSummary {
			cs.summaries = append(cs.summaries, body)
		} else {
			cs.chats = append(cs.chats, body)
		}
		fail := cs.failSummary
		cs.mu.Unlock()

		if isSummary {
			if fail {
				http.Error(w, "model unavailable", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"s","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"SUMMARY-TEXT goal: ship the feature"}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}))
	t.Cleanup(cs.Close)
	return cs
}

func (cs *chatServer) counts() (chats, summaries int) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return len(cs.chats), len(cs.summaries)
}

// seed fills a session with n turns, each about replyBytes/4 tokens.
func seed(t *testing.T, eng *Engine, from, to, replyBytes int, id string) string {
	t.Helper()
	if id == "" {
		var err error
		if id, err = eng.Store.Create("fake/m", eng.Workspace.Root, "turn-1-prompt"); err != nil {
			t.Fatal(err)
		}
	}
	for i := from; i <= to; i++ {
		msgs := []fantasy.Message{
			fantasy.NewUserMessage(fmt.Sprintf("turn-%d-prompt", i)),
			{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: strings.Repeat("a", replyBytes)}}},
		}
		if err := eng.Store.Append(id, "fake/m", msgs); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func engineWithWindow(t *testing.T, cs *chatServer, window int) *Engine {
	t.Helper()
	return newEngine(t, cs.URL, config.Model{ContextTokens: window})
}

func TestAutoCompactionSummarizesOldTurnsAndKeepsTheNewest(t *testing.T) {
	cs := newChatServer(t)
	eng := engineWithWindow(t, cs, 20000) // compacts above 16000; keeps 5000
	id := seed(t, eng, 1, 6, 12000, "")   // six turns of about 3000 tokens

	var notices []string
	ev := Events{Notice: func(s string) { notices = append(notices, s) }}
	if _, err := eng.Run(context.Background(), Turn{SessionID: id, ModelRef: "fake/m", Prompt: "turn-7-prompt"}, ev); err != nil {
		t.Fatal(err)
	}
	chats, summaries := cs.counts()
	if summaries != 1 || chats != 1 {
		t.Fatalf("summaries=%d chats=%d", summaries, chats)
	}
	chat := cs.chats[0]
	if !strings.Contains(chat, "SUMMARY-TEXT") || !strings.Contains(chat, "Earlier in this conversation") {
		t.Fatal("the chat request should start from the summary")
	}
	if strings.Contains(chat, "turn-1-prompt") || strings.Contains(chat, "turn-5-prompt") {
		t.Fatal("summarized turns must not be sent")
	}
	if !strings.Contains(chat, "turn-6-prompt") || !strings.Contains(chat, "turn-7-prompt") {
		t.Fatal("the newest turn and the new prompt must be sent as they are")
	}
	if len(notices) != 2 || !strings.Contains(notices[0], "summarizing earlier messages") || !strings.Contains(notices[1], "summarized 10 earlier messages") {
		t.Fatalf("notices = %v", notices)
	}
	if !strings.Contains(cs.summaries[0], "turn-1-prompt") || strings.Contains(cs.summaries[0], "turn-6-prompt") {
		t.Fatal("the summarizer sees the old turns, not the kept one")
	}

	// The full transcript is still there, with a summary recorded over it.
	rows, _ := eng.Store.Rows(id)
	sum, ok, _ := eng.Store.LatestSummary(id)
	if !ok || len(rows) != 12+2 || sum.ThroughID != rows[9].ID {
		t.Fatalf("rows=%d summary=%+v", len(rows), sum)
	}

	// The next turn reuses the summary and does not summarize again.
	if _, err := eng.Run(context.Background(), Turn{SessionID: id, ModelRef: "fake/m", Prompt: "turn-8-prompt"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if chats, summaries := cs.counts(); summaries != 1 || chats != 2 {
		t.Fatalf("after the second turn: summaries=%d chats=%d", summaries, chats)
	}
	if !strings.Contains(cs.chats[1], "SUMMARY-TEXT") || strings.Contains(cs.chats[1], "turn-1-prompt") {
		t.Fatal("the stored summary should carry over")
	}
}

func TestCompactingAgainFoldsInThePreviousSummary(t *testing.T) {
	cs := newChatServer(t)
	eng := engineWithWindow(t, cs, 20000)
	id := seed(t, eng, 1, 6, 12000, "")
	if _, err := eng.Run(context.Background(), Turn{SessionID: id, ModelRef: "fake/m", Prompt: "turn-7-prompt"}, Events{}); err != nil {
		t.Fatal(err)
	}
	seed(t, eng, 8, 12, 12000, id) // grow it past the threshold again
	if _, err := eng.Run(context.Background(), Turn{SessionID: id, ModelRef: "fake/m", Prompt: "turn-13-prompt"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if _, summaries := cs.counts(); summaries != 2 {
		t.Fatalf("summaries = %d", summaries)
	}
	if !strings.Contains(cs.summaries[1], "Summary of the conversation before this part") || !strings.Contains(cs.summaries[1], "SUMMARY-TEXT") {
		t.Fatal("the second summary must build on the first")
	}
}

func TestSummaryFailureFallsBackToTrimming(t *testing.T) {
	defer func(n int) { summaryRetries = n }(summaryRetries)
	summaryRetries = 0 // no backoff waits in a test
	cs := newChatServer(t)
	cs.failSummary = true
	eng := engineWithWindow(t, cs, 20000)
	id := seed(t, eng, 1, 6, 12000, "")

	var notices []string
	if _, err := eng.Run(context.Background(), Turn{SessionID: id, ModelRef: "fake/m", Prompt: "turn-7-prompt"},
		Events{Notice: func(s string) { notices = append(notices, s) }}); err != nil {
		t.Fatalf("a failed summary must not fail the turn: %v", err)
	}
	if chats, _ := cs.counts(); chats != 1 {
		t.Fatal("the turn should still run")
	}
	if strings.Contains(cs.chats[0], "turn-1-prompt") {
		t.Fatal("old turns should have been trimmed out instead")
	}
	joined := strings.Join(notices, "|")
	if !strings.Contains(joined, "could not summarize") || !strings.Contains(joined, "oldest") {
		t.Fatalf("notices = %v", notices)
	}
	if _, ok, _ := eng.Store.LatestSummary(id); ok {
		t.Fatal("nothing should be stored after a failure")
	}
}

func TestNoCompactionWhenOffUnknownOrNotFull(t *testing.T) {
	// Not full: well under the threshold.
	cs := newChatServer(t)
	eng := engineWithWindow(t, cs, 200000)
	id := seed(t, eng, 1, 6, 12000, "")
	eng.Run(context.Background(), Turn{SessionID: id, ModelRef: "fake/m", Prompt: "next"}, Events{})
	if _, summaries := cs.counts(); summaries != 0 {
		t.Fatal("a half-empty window needs no summary")
	}

	// Disabled in the config.
	cs2 := newChatServer(t)
	eng2 := engineWithWindow(t, cs2, 20000)
	eng2.Config.Compact.Disabled = true
	id2 := seed(t, eng2, 1, 6, 12000, "")
	eng2.Run(context.Background(), Turn{SessionID: id2, ModelRef: "fake/m", Prompt: "next"}, Events{})
	if _, summaries := cs2.counts(); summaries != 0 {
		t.Fatal("disabled compaction must not summarize")
	}

	// Window unknown.
	cs3 := newChatServer(t)
	eng3 := newEngine(t, cs3.URL, config.Model{})
	id3 := seed(t, eng3, 1, 6, 12000, "")
	eng3.Run(context.Background(), Turn{SessionID: id3, ModelRef: "fake/m", Prompt: "next"}, Events{})
	if _, summaries := cs3.counts(); summaries != 0 {
		t.Fatal("without a known window there is nothing to measure against")
	}
}

func TestProviderTokenCountTriggersCompaction(t *testing.T) {
	cs := newChatServer(t)
	eng := engineWithWindow(t, cs, 20000)
	id := seed(t, eng, 1, 3, 400, "") // tiny by our estimate
	if err := eng.Store.SetContextTokens(id, 18500); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Run(context.Background(), Turn{SessionID: id, ModelRef: "fake/m", Prompt: "next"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if _, summaries := cs.counts(); summaries != 1 {
		t.Fatal("the provider's own count of 18500 of 20000 should trigger a summary")
	}
}

func TestManualCompact(t *testing.T) {
	cs := newChatServer(t)
	eng := engineWithWindow(t, cs, 200000) // far from full: only the command compacts
	id := seed(t, eng, 1, 4, 4000, "")

	var notices []string
	res, err := eng.Compact(context.Background(), id, "fake/m", Events{Notice: func(s string) { notices = append(notices, s) }})
	if err != nil {
		t.Fatal(err)
	}
	if res.Summarized != 6 || res.ContextTokens <= 0 {
		t.Fatalf("res = %+v", res)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "summarized 6 earlier messages") {
		t.Fatalf("notices = %v", notices)
	}
	live, _ := eng.loadLive(id)
	if len(live.rows) != 2 || live.summary == "" {
		t.Fatalf("only the newest turn should stay live: %d rows", len(live.rows))
	}
	if info, _ := eng.Store.Get(id); info.ContextTokens != res.ContextTokens {
		t.Fatal("the stored size should follow the compaction")
	}

	single := seed(t, eng, 1, 1, 100, "")
	if _, err := eng.Compact(context.Background(), single, "fake/m", Events{}); err == nil {
		t.Fatal("a single turn cannot be compacted")
	}
}

func TestSplitPointNeverCutsInsideATurn(t *testing.T) {
	user := func(text string) session.Row {
		return session.Row{Message: fantasy.NewUserMessage(text)}
	}
	call := session.Row{Message: fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.ToolCallPart{ToolCallID: "c", ToolName: "bash"}}}}
	result := session.Row{Message: fantasy.Message{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
		fantasy.ToolResultPart{ToolCallID: "c", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("r", 4000)}}}}}
	rows := []session.Row{user("a"), call, result, user("b"), call, result, user("c")}

	if got := splitPoint(rows[:3], 1000000); got != 0 {
		t.Fatalf("one turn: %d", got)
	}
	if got := splitPoint(rows, 1000000); got != 3 {
		t.Fatalf("keeping everything that fits still leaves the oldest turn to summarize, got %d", got)
	}
	if got := splitPoint(rows, 10); got != 6 {
		t.Fatalf("nothing fits: keep only the newest turn, got %d", got)
	}
	if rows[splitPoint(rows, 1100)].Message.Role != fantasy.MessageRoleUser {
		t.Fatal("must cut at a user message")
	}
}

func TestRenderForSummary(t *testing.T) {
	rows := []session.Row{
		{Message: fantasy.NewUserMessage("fix the bug")},
		{Message: fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.TextPart{Text: "looking"},
			fantasy.ToolCallPart{ToolCallID: "c", ToolName: "read_file", Input: `{"path": "a.go"}`}}}},
		{Message: fantasy.Message{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: "c", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("z", 5000)}}}}},
	}
	out := renderForSummary("PRIOR SUMMARY", rows, 100000)
	for _, want := range []string{"PRIOR SUMMARY", "User: fix the bug", "Assistant: looking", `Assistant called read_file {"path": "a.go"}`, "Tool result: zzz"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if strings.Count(out, "z") > toolResultInSummed+100 {
		t.Fatal("tool output must be shortened")
	}
	for i := 0; i < 6; i++ {
		rows = append(rows, session.Row{Message: fantasy.NewUserMessage(strings.Repeat("m", 400))})
	}
	tight := renderForSummary("", rows, 50)
	if !strings.Contains(tight, "[earlier messages omitted]") || strings.Contains(tight, "fix the bug") {
		t.Fatal("an over-long input should drop the oldest part and say so")
	}
}

func TestRenderForSummaryNotesImages(t *testing.T) {
	rows := []session.Row{{Message: fantasy.NewUserMessage("see", fantasy.FilePart{MediaType: "image/png", Data: []byte("x")})}}
	if out := renderForSummary("", rows, 10000); !strings.Contains(out, "User attached an image") || strings.Contains(out, "base64") {
		t.Fatalf("out = %q", out)
	}
}

func TestEstimateSessionTokensCountsOverheadAndProviderCount(t *testing.T) {
	cs := newChatServer(t)
	eng := engineWithWindow(t, cs, 200000)
	id := seed(t, eng, 1, 3, 400, "")
	small := eng.EstimateSessionTokens(id)
	if small < requestOverhead {
		t.Fatalf("estimate %d leaves out the system prompt and tool schemas (%d)", small, requestOverhead)
	}
	if err := eng.Store.SetContextTokens(id, 113000); err != nil {
		t.Fatal(err)
	}
	if got := eng.EstimateSessionTokens(id); got != 113000 {
		t.Fatalf("a resumed session should show the provider's own count: got %d", got)
	}
}
