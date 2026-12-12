package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"charm.land/fantasy"
)

type stubAsker struct {
	answer   Answer
	err      error
	question string
	options  []string
}

func (a *stubAsker) Ask(_ context.Context, q string, o []string) (Answer, error) {
	a.question, a.options = q, o
	return a.answer, a.err
}

func names(ts []fantasy.AgentTool) string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Info().Name)
	}
	return strings.Join(out, ",")
}

func TestAskUserIsOfferedOnlyWithAnAsker(t *testing.T) {
	w := newWS(t, true)
	if strings.Contains(names(w.All()), "ask_user") {
		t.Fatal("no asker, no ask_user")
	}
	w.Asker = &stubAsker{}
	if !strings.Contains(names(w.All()), "ask_user") {
		t.Fatal("ask_user missing")
	}
}

func TestAskUserPassesQuestionAndReturnsAnswer(t *testing.T) {
	w := newWS(t, true)
	a := &stubAsker{answer: Answer{Text: " blue "}}
	w.Asker = a
	resp, err := w.askUser(context.Background(),
		askInput{Question: "  Which color? ", Options: []string{" blue ", "Blue", "", "red  dark", "green"}}, fantasy.ToolCall{})
	if got := text(t, resp, err); got != "The user answered: blue" {
		t.Fatalf("got %q", got)
	}
	if a.question != "Which color?" || strings.Join(a.options, "|") != "blue|red dark|green" {
		t.Fatalf("asker saw %q %q", a.question, a.options)
	}
}

func TestAskUserCapsOptions(t *testing.T) {
	var many []string
	for i := 0; i < 20; i++ {
		many = append(many, strings.Repeat("o", i+1))
	}
	if got := cleanOptions(many); len(got) != maxAskOptions {
		t.Fatalf("len = %d", len(got))
	}
}

func TestAskUserSkippedAndErrors(t *testing.T) {
	w := newWS(t, true)
	ctx := context.Background()

	w.Asker = &stubAsker{answer: Answer{Dismissed: true}}
	resp, err := w.askUser(ctx, askInput{Question: "q"}, fantasy.ToolCall{})
	if got := text(t, resp, err); resp.IsError || !strings.Contains(got, "skipped") {
		t.Fatalf("skip: %+v", resp)
	}
	w.Asker = &stubAsker{answer: Answer{Text: "   "}}
	resp, err = w.askUser(ctx, askInput{Question: "q"}, fantasy.ToolCall{})
	if got := text(t, resp, err); !strings.Contains(got, "skipped") {
		t.Fatalf("blank answer should count as skipped: %q", got)
	}

	resp, err = w.askUser(ctx, askInput{Question: "  "}, fantasy.ToolCall{})
	if text(t, resp, err); !resp.IsError {
		t.Fatal("empty question must be an error")
	}

	w.Asker = &stubAsker{err: errors.New("terminal gone")}
	resp, err = w.askUser(ctx, askInput{Question: "q"}, fantasy.ToolCall{})
	if got := text(t, resp, err); !resp.IsError || !strings.Contains(got, "terminal gone") {
		t.Fatalf("asker failure: %+v", resp)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	w.Asker = &stubAsker{err: context.Canceled}
	if _, err := w.askUser(cancelled, askInput{Question: "q"}, fantasy.ToolCall{}); err == nil {
		t.Fatal("a cancelled turn must stop, not become a tool result")
	}
}
