package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/session"
)

func asst(text string) fantasy.Message {
	return fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: text}}}
}

func toolMsg(size int) fantasy.Message {
	return fantasy.Message{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
		fantasy.ToolResultPart{ToolCallID: "c", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("x", size)}},
	}}
}

func newTestMidTurn(sum func(string, []session.Row) (string, error)) (*midTurn, *[]string) {
	var notices []string
	return &midTurn{
		window: 10000, atPercent: 80, keepTokens: 1500, historyLen: 1,
		summarize: func(_ context.Context, prior string, old []session.Row) (string, error) { return sum(prior, old) },
		notice:    func(s string) { notices = append(notices, s) },
	}, &notices
}

// system, one history message, the prompt, then n rounds of call and result.
func turnMessages(rounds, resultBytes int) []fantasy.Message {
	msgs := []fantasy.Message{fantasy.NewSystemMessage("sys"), asst("earlier"), fantasy.NewUserMessage("do the thing")}
	for i := 0; i < rounds; i++ {
		msgs = append(msgs, asst("call"), toolMsg(resultBytes))
	}
	return msgs
}

func stepFor(m *midTurn, msgs []fantasy.Message, steps int) []fantasy.Message {
	res, _ := run(m, msgs, steps)
	return res
}

func run(m *midTurn, msgs []fantasy.Message, steps int) ([]fantasy.Message, error) {
	_, r, err := m.prepare(context.Background(), fantasy.PrepareStepFunctionOptions{
		Messages: msgs, Steps: make([]fantasy.StepResult, steps),
	})
	return r.Messages, err
}

func TestMidTurnLeavesSmallTurnsAlone(t *testing.T) {
	m, notices := newTestMidTurn(func(string, []session.Row) (string, error) { t.Fatal("summarized"); return "", nil })
	msgs := turnMessages(2, 100)
	if got := stepFor(m, msgs, 2); len(got) != len(msgs) || len(*notices) != 0 {
		t.Errorf("changed a small turn: %d msgs, notices %v", len(got), *notices)
	}
}

func TestMidTurnFoldsOldWorkAndKeepsPrompt(t *testing.T) {
	m, notices := newTestMidTurn(func(prior string, old []session.Row) (string, error) { return "SUM", nil })
	msgs := turnMessages(6, 6000) // about 9000 tokens of results against an 8000 limit
	got := stepFor(m, msgs, 6)
	if len(*notices) != 1 || m.folds != 1 {
		t.Fatalf("folds = %d, notices = %v", m.folds, *notices)
	}
	if got[0].Role != fantasy.MessageRoleSystem {
		t.Error("system message was dropped")
	}
	if !strings.Contains(got[1].Content[0].(fantasy.TextPart).Text, "SUM") {
		t.Errorf("summary not second: %+v", got[1])
	}
	if got[3].Content[0].(fantasy.TextPart).Text != "do the thing" {
		t.Error("the turn's prompt must stay verbatim after the summary")
	}
	if got[4].Role != fantasy.MessageRoleAssistant {
		t.Errorf("tail must begin at an assistant message, got %s", got[4].Role)
	}
	if len(got) >= len(msgs) {
		t.Errorf("did not shrink: %d >= %d", len(got), len(msgs))
	}
}

func TestMidTurnFoldIsStableOnLaterSteps(t *testing.T) {
	calls := 0
	m, _ := newTestMidTurn(func(string, []session.Row) (string, error) { calls++; return "SUM", nil })
	msgs := turnMessages(6, 6000)
	first := stepFor(m, msgs, 6)
	grown := append(append([]fantasy.Message(nil), msgs...), asst("call"), toolMsg(50))
	second := stepFor(m, grown, 7)
	if calls != 1 {
		t.Errorf("summarized %d times", calls)
	}
	for i := range first {
		if i >= len(second) || first[i].Role != second[i].Role {
			t.Fatalf("message %d changed between steps", i)
		}
	}
	if len(second) != len(first)+2 {
		t.Errorf("second step has %d messages, want %d", len(second), len(first)+2)
	}
}

func TestMidTurnFailureIsNotRetried(t *testing.T) {
	calls := 0
	m, notices := newTestMidTurn(func(string, []session.Row) (string, error) { calls++; return "", errors.New("down") })
	msgs := turnMessages(6, 6000)
	for i := 0; i < 3; i++ {
		if got := stepFor(m, msgs, 6+i); len(got) != len(msgs) {
			t.Fatal("messages changed after a failed summary")
		}
	}
	if calls != 1 || len(*notices) != 1 {
		t.Errorf("calls %d, notices %v", calls, *notices)
	}
}

func TestMidTurnFoldsAgainWithPriorSummary(t *testing.T) {
	var priors []string
	m, _ := newTestMidTurn(func(prior string, _ []session.Row) (string, error) {
		priors = append(priors, prior)
		return "S" + string(rune('A'+len(priors))), nil
	})
	stepFor(m, turnMessages(6, 6000), 6)
	stepFor(m, turnMessages(14, 6000), 14)
	if len(priors) != 2 || priors[0] != "" || priors[1] != "SB" {
		t.Errorf("priors = %q", priors)
	}
}

func summaryReply(text string) step {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"s","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%q}}]}`, text)
	}
}

// Two big file reads push the request past 80% of a 10000-token window inside
// one turn; the third request is the summary, and the fourth carries it.
func TestTurnSummarizesMidTurnThroughTheAgentLoop(t *testing.T) {
	srv := newScripted(t,
		toolCall("read_file", `{"path":"big.txt"}`),
		toolCall("read_file", `{"path":"big.txt"}`),
		summaryReply("MID-SUMMARY"),
		say("all done"),
	)
	eng := newEngine(t, srv.URL, config.Model{ContextTokens: 10000})
	eng.Workspace.Approver = &decider{allow: true}
	if err := os.WriteFile(filepath.Join(eng.Workspace.Root, "big.txt"), []byte(strings.Repeat("line of text\n", 1000)), 0o644); err != nil {
		t.Fatal(err)
	}
	var notices []string
	res, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "read big.txt twice"}, Events{Notice: func(s string) { notices = append(notices, s) }})
	if err != nil {
		t.Fatal(err)
	}
	bodies := srv.requests()
	if len(bodies) != 4 {
		t.Fatalf("%d requests, want 4", len(bodies))
	}
	if !strings.Contains(bodies[2], "You compress a conversation") {
		t.Error("third request should be the summary")
	}
	if !strings.Contains(bodies[3], "MID-SUMMARY") || !strings.Contains(bodies[3], "read big.txt twice") {
		t.Error("final request should carry the summary and the original prompt")
	}
	if len(bodies[3]) >= len(bodies[1])+len(bodies[2]) {
		t.Error("final request did not shrink")
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "mid-turn") {
		t.Errorf("notices = %v", notices)
	}
	rows, _ := eng.Store.Rows(res.SessionID)
	if len(rows) != 6 {
		t.Errorf("stored %d messages, want the full 6 (prompt, 2 calls, 2 results, answer)", len(rows))
	}
}

func TestMidTurnPrunesBeforeSummarizing(t *testing.T) {
	m, notices := newTestMidTurn(func(string, []session.Row) (string, error) {
		t.Fatal("summarized though pruning was enough")
		return "", nil
	})
	m.pruneAt, m.keepWhole = 60, 2
	msgs := turnMessages(6, 4000) // about 6000 tokens of results; two whole results leave about 5000 in all
	got := stepFor(m, msgs, 6)
	if len(got) != len(msgs) {
		t.Fatalf("pruning must not drop messages: %d != %d", len(got), len(msgs))
	}
	stubs, whole := 0, 0
	for _, msg := range got {
		for _, part := range msg.Content {
			if p, ok := part.(fantasy.ToolResultPart); ok {
				if strings.HasPrefix(toolOutputText(p), prunedStubPrefix) {
					stubs++
				} else {
					whole++
				}
			}
		}
	}
	if stubs != 4 || whole != 2 {
		t.Errorf("stubs %d, whole %d; want 4 and 2", stubs, whole)
	}
	if len(*notices) != 1 || !strings.Contains((*notices)[0], "pruned") {
		t.Errorf("notices = %v", *notices)
	}
}

func TestMidTurnPruneIsStableOnLaterSteps(t *testing.T) {
	m, _ := newTestMidTurn(func(string, []session.Row) (string, error) { return "SUM", nil })
	m.pruneAt, m.keepWhole = 60, 2
	msgs := turnMessages(6, 4000)
	first := stepFor(m, msgs, 6)
	second := stepFor(m, append(append([]fantasy.Message(nil), msgs...), asst("call"), toolMsg(100)), 7)
	for i := range first {
		a := first[i].Content[0]
		b := second[i].Content[0]
		if pa, ok := a.(fantasy.ToolResultPart); ok {
			if toolOutputText(pa) != toolOutputText(b.(fantasy.ToolResultPart)) {
				t.Fatalf("message %d changed on the next step; the prefix would not cache", i)
			}
		}
	}
}

func TestMidTurnSummarizesWhenPruningIsNotEnough(t *testing.T) {
	calls := 0
	m, notices := newTestMidTurn(func(string, []session.Row) (string, error) { calls++; return "SUM", nil })
	m.pruneAt, m.keepWhole = 60, 5 // five whole results are still over the limit
	got := stepFor(m, turnMessages(6, 6000), 6)
	if calls != 1 || len(*notices) != 2 {
		t.Errorf("calls %d, notices %v", calls, *notices)
	}
	if !strings.Contains(got[1].Content[0].(fantasy.TextPart).Text, "SUM") {
		t.Error("expected the summary after pruning")
	}
}

func TestStubbingTwiceChangesNothing(t *testing.T) {
	once := stubToolResults(toolMsg(500))
	twice := stubToolResults(once)
	if toolOutputText(once.Content[0].(fantasy.ToolResultPart)) != toolOutputText(twice.Content[0].(fantasy.ToolResultPart)) {
		t.Error("a stub was stubbed again, and its byte count changed")
	}
}

func usageStep(input int64) fantasy.StepResult {
	return fantasy.StepResult{Response: fantasy.Response{Usage: fantasy.Usage{InputTokens: input}}}
}

func TestMidTurnLearnsOverheadFromProviderCount(t *testing.T) {
	m, _ := newTestMidTurn(func(string, []session.Row) (string, error) { return "SUM", nil })
	msgs := turnMessages(1, 100)
	stepFor(m, msgs, 0)
	est := m.lastEstimate
	m.calibrate(fantasy.PrepareStepFunctionOptions{Steps: []fantasy.StepResult{usageStep(int64(est + 40000))}})
	if m.overhead != 40000 || m.fixedOverhead() != 40000 {
		t.Errorf("overhead = %d, want 40000", m.overhead)
	}
}

func TestMidTurnSkipsPruneThatFreesLittle(t *testing.T) {
	m, notices := newTestMidTurn(func(string, []session.Row) (string, error) { return "SUM", nil })
	m.pruneAt, m.keepWhole = 60, 2
	m.overhead = 7000 // past the prune line (6000) but under the summarize line (8000)
	msgs := turnMessages(6, 40)
	got := stepFor(m, msgs, 0)
	if m.pruneIdx != 0 || len(*notices) != 0 {
		t.Errorf("pruned %d bytes of results for nothing: pruneIdx %d, notices %v", 40*4, m.pruneIdx, *notices)
	}
	if len(got) != len(msgs) {
		t.Errorf("messages changed: %d != %d", len(got), len(msgs))
	}
}

func TestMidTurnTellsAboutPruningOncePerTurn(t *testing.T) {
	m, notices := newTestMidTurn(func(string, []session.Row) (string, error) { return "SUM", nil })
	m.pruneAt, m.keepWhole = 60, 2
	msgs := turnMessages(6, 4000)
	stepFor(m, msgs, 0)
	msgs = append(msgs, asst("call"), toolMsg(4000))
	stepFor(m, msgs, 1)
	msgs = append(msgs, asst("call"), toolMsg(4000))
	stepFor(m, msgs, 2)
	if n := len(*notices); n != 1 {
		t.Errorf("%d notices, want 1: %v", n, *notices)
	}
}
