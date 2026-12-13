package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
)

func runWithSteer(t *testing.T, eng *Engine, q *Steering, ev Events) Result {
	t.Helper()
	res, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go", Steer: q}, ev)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func roles(msgs []json.RawMessage) []string {
	var out []string
	for _, m := range msgs {
		var r struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		}
		json.Unmarshal(m, &r)
		out = append(out, r.Role)
	}
	return out
}

func TestSteeringReachesTheModelAtTheNextStepAndIsSaved(t *testing.T) {
	srv := newScripted(t, toolCall("list_dir", `{}`), say("done, in Go"))
	eng := newEngine(t, srv.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	q := &Steering{}
	q.Push("actually use Go")
	q.Push("and keep it short")

	var steered []int
	res := runWithSteer(t, eng, q, Events{Steered: func(n int) { steered = append(steered, n) }})

	bodies := srv.requests()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d", len(bodies))
	}
	if strings.Contains(bodies[0], "actually use Go") {
		t.Fatal("the first request starts the turn; steering comes at a step boundary")
	}
	second := parseWire(t, bodies[1])
	last := string(second.Messages[len(second.Messages)-1])
	if got := strings.Join(roles(second.Messages), ","); !strings.HasSuffix(got, "tool,user") {
		t.Fatalf("the message follows the tool results: %s", got)
	}
	if !strings.Contains(last, "actually use Go\\n\\nand keep it short") {
		t.Fatalf("queued messages arrive together as one: %s", last)
	}
	if len(steered) != 1 || steered[0] != 2 {
		t.Fatalf("Steered should report both messages once: %v", steered)
	}
	if left := q.Take(); len(left) != 0 {
		t.Fatalf("delivered messages leave the queue: %v", left)
	}

	// Saved in the order the model saw them.
	msgs, err := eng.Store.Messages(res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, m := range msgs {
		text := ""
		for _, p := range m.Content {
			if tp, ok := p.(fantasy.TextPart); ok {
				text = tp.Text
			}
		}
		order = append(order, string(m.Role)+":"+shorten(text, 12))
	}
	got := strings.Join(order, " | ")
	if !strings.HasPrefix(got, "user:go | assistant: | tool: | user:actually use ") || !strings.HasSuffix(got, "assistant:done, in Go") {
		t.Fatalf("saved order = %s", got)
	}
}

func TestASteeringMessageStaysPutInLaterSteps(t *testing.T) {
	srv := newScripted(t, toolCall("list_dir", `{}`), toolCall("list_dir", `{}`), toolCall("list_dir", `{}`), say("done"))
	eng := newEngine(t, srv.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	q := &Steering{}
	q.Push("change of plan")
	runWithSteer(t, eng, q, Events{})

	bodies := srv.requests()
	if len(bodies) != 4 {
		t.Fatalf("requests = %d", len(bodies))
	}
	var prev wireRequest
	injectedAt := -1
	for i := 1; i < len(bodies); i++ {
		r := parseWire(t, bodies[i])
		if strings.Count(bodies[i], "change of plan") != 1 {
			t.Fatalf("request %d should carry the message exactly once", i)
		}
		at := -1
		for j, m := range r.Messages {
			if strings.Contains(string(m), "change of plan") {
				at = j
			}
		}
		if injectedAt == -1 {
			injectedAt = at
		} else if at != injectedAt {
			t.Fatalf("request %d moved the message from %d to %d", i, injectedAt, at)
		}
		if i > 1 { // the cache needs each request to start with the last one's bytes
			for j, m := range prev.Messages {
				if !bytes.Equal(m, r.Messages[j]) {
					t.Fatalf("request %d changed message %d of the one before", i, j)
				}
			}
		}
		prev = r
	}
}

func TestUndeliveredSteeringStaysQueuedWhenTheTurnEnds(t *testing.T) {
	srv := newScripted(t, say("all done in one step"))
	eng := newEngine(t, srv.URL, config.Model{})
	q := &Steering{}
	q.Push("too late")
	called := false
	runWithSteer(t, eng, q, Events{Steered: func(int) { called = true }})
	if called || strings.Contains(srv.requests()[0], "too late") {
		t.Fatal("a one-step turn has no boundary to deliver at")
	}
	if left := q.Take(); len(left) != 1 || left[0] != "too late" {
		t.Fatalf("the caller still has it: %v", left)
	}
}

func TestSteeringWithNoQueueChangesNothing(t *testing.T) {
	srv := newScripted(t, toolCall("list_dir", `{}`), say("done"))
	eng := newEngine(t, srv.URL, config.Model{})
	eng.Workspace.Approver = &decider{allow: true}
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "go"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if len(srv.requests()) != 2 {
		t.Fatal("a turn without a queue runs as before")
	}
}

// For Anthropic the message lands in the same user message as the tool results,
// which the API accepts, and the cache marks still end the request.
func TestSteeringOnClaudeSharesTheToolResultMessage(t *testing.T) {
	srv, requests := anthropicServer(t, true)
	eng := claudeEngine(t, srv.URL)
	q := &Steering{}
	q.Push("also mention f.txt's size")
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "claude/claude-test", Prompt: "read f.txt", Steer: q}, Events{}); err != nil {
		t.Fatal(err)
	}
	reqs := requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d", len(reqs))
	}
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(reqs[1]), &req); err != nil {
		t.Fatal(err)
	}
	last := req.Messages[len(req.Messages)-1]
	var kinds []string
	for _, c := range last.Content {
		kinds = append(kinds, c.Type)
	}
	if last.Role != "user" || strings.Join(kinds, ",") != "tool_result,text" || last.Content[1].Text != "also mention f.txt's size" {
		t.Fatalf("last message = %s %v", last.Role, kinds)
	}
	for i := 1; i < len(req.Messages); i++ {
		if req.Messages[i].Role == req.Messages[i-1].Role {
			t.Fatalf("Anthropic needs alternating roles: %d and %d are both %s", i-1, i, req.Messages[i].Role)
		}
	}
	if marks, _ := cacheMarks(t, reqs[1]); len(marks) == 0 || marks[0] != "system" {
		t.Fatalf("cache marks = %v", marks)
	}
}
