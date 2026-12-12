package local

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"charm.land/fantasy"
)

type in struct {
	Path   string `json:"path"`
	Limit  int    `json:"limit,omitempty"`
	Cmd    string `json:"command"`
	OldStr string `json:"old_string"`
}

func noop(context.Context, in, fantasy.ToolCall) (fantasy.ToolResponse, error) {
	return fantasy.NewTextResponse(""), nil
}

func repair(t *testing.T, name, input string) (*fantasy.ToolCallContent, error) {
	t.Helper()
	tools := []fantasy.AgentTool{
		fantasy.NewAgentTool("read_file", "", noop),
		fantasy.NewAgentTool("bash", "", noop),
		fantasy.NewAgentTool("edit_file", "", noop),
	}
	return RepairToolCall(context.Background(), fantasy.ToolCallRepairOptions{
		OriginalToolCall: fantasy.ToolCallContent{ToolName: name, Input: input},
		AvailableTools:   tools,
	})
}

func args(t *testing.T, call *fantasy.ToolCallContent) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(call.Input), &m); err != nil {
		t.Fatalf("repaired input is not JSON: %q", call.Input)
	}
	return m
}

func TestRepairToolNames(t *testing.T) {
	for name, want := range map[string]string{
		"readFile": "read_file", "Read_File": "read_file", "cat": "read_file",
		"shell": "bash", "BASH": "bash", "strReplace": "edit_file",
	} {
		call, err := repair(t, name, `{}`)
		if err != nil || call.ToolName != want {
			t.Errorf("%q -> %v %v, want %s", name, call, err, want)
		}
	}
	if _, err := repair(t, "launch_missiles", `{}`); err == nil {
		t.Fatal("unknown tool must stay an error")
	}
}

func TestRepairArgs(t *testing.T) {
	call, err := repair(t, "read_file", `{"file_path": "a.go", "limit": "20"}`)
	if err != nil {
		t.Fatal(err)
	}
	got := args(t, call)
	if got["path"] != "a.go" || got["limit"] != float64(20) {
		t.Fatalf("got %v", got)
	}
	if _, stale := got["file_path"]; stale {
		t.Fatal("alias key should be removed")
	}

	call, _ = repair(t, "bash", `{"cmd": "ls"}`)
	if args(t, call)["command"] != "ls" {
		t.Fatalf("got %s", call.Input)
	}
	call, _ = repair(t, "edit_file", `{"path":"x","old_str":"a","new_string":"b"}`)
	if args(t, call)["old_string"] != "a" {
		t.Fatalf("got %s", call.Input)
	}
}

func TestRepairKeepsCorrectArgs(t *testing.T) {
	call, err := repair(t, "read_file", `{"path":"a.go","file":"ignored"}`)
	if err != nil || args(t, call)["path"] != "a.go" {
		t.Fatalf("explicit key must win: %v %v", call, err)
	}
}

func TestRepairBrokenAndWrappedJSON(t *testing.T) {
	call, err := repair(t, "read_file", `{"path": "a.go",`)
	if err != nil || args(t, call)["path"] != "a.go" {
		t.Fatalf("truncated JSON: %v %v", call, err)
	}
	call, err = repair(t, "read_file", `"{\"path\":\"b.go\"}"`)
	if err != nil || args(t, call)["path"] != "b.go" {
		t.Fatalf("double-encoded JSON: %v %v", call, err)
	}
	if _, err := repair(t, "read_file", `[1,2]`); err == nil {
		t.Fatal("array arguments must fail")
	}
	call, err = repair(t, "bash", ``)
	if err != nil || call.Input != "{}" {
		t.Fatalf("empty input: %v %v", call, err)
	}
}

func turn(prompt, answer string) []fantasy.Message {
	return []fantasy.Message{
		fantasy.NewUserMessage(prompt),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: answer}}},
	}
}

func TestTrimHistory(t *testing.T) {
	big := strings.Repeat("x", 4000) // about 1000 tokens
	var msgs []fantasy.Message
	for _, p := range []string{"one", "two", "three"} {
		msgs = append(msgs, turn(p, big)...)
	}

	kept, dropped := TrimHistory(msgs, 100000)
	if dropped != 0 || len(kept) != 6 {
		t.Fatalf("fits: dropped=%d kept=%d", dropped, len(kept))
	}
	kept, dropped = TrimHistory(msgs, 2200)
	if dropped != 2 || len(kept) != 4 {
		t.Fatalf("two turns fit: dropped=%d kept=%d", dropped, len(kept))
	}
	kept, dropped = TrimHistory(msgs, 10)
	if dropped != 6 || len(kept) != 0 {
		t.Fatalf("nothing fits: dropped=%d kept=%d", dropped, len(kept))
	}
}

func TestTrimNeverSplitsToolCallFromResult(t *testing.T) {
	msgs := []fantasy.Message{
		fantasy.NewUserMessage("old"),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.ToolCallPart{ToolCallID: "c", ToolName: "bash"}}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: "c", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("y", 4000)}}}},
		fantasy.NewUserMessage("new"),
	}
	kept, dropped := TrimHistory(msgs, 100)
	if dropped != 3 || len(kept) != 1 || kept[0].Role != fantasy.MessageRoleUser {
		t.Fatalf("must cut at the user message, not between call and result: dropped=%d kept=%+v", dropped, kept)
	}
}

type askArgs struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

func noopAsk(context.Context, askArgs, fantasy.ToolCall) (fantasy.ToolResponse, error) {
	return fantasy.NewTextResponse(""), nil
}

func TestRepairAskUser(t *testing.T) {
	tools := []fantasy.AgentTool{fantasy.NewAgentTool("ask_user", "", noopAsk)}
	run := func(name, input string) map[string]any {
		t.Helper()
		call, err := RepairToolCall(context.Background(), fantasy.ToolCallRepairOptions{
			OriginalToolCall: fantasy.ToolCallContent{ToolName: name, Input: input}, AvailableTools: tools,
		})
		if err != nil {
			t.Fatalf("%s %s: %v", name, input, err)
		}
		if call.ToolName != "ask_user" {
			t.Fatalf("name = %q", call.ToolName)
		}
		return args(t, call)
	}
	got := run("askUser", `{"prompt":"Which?","choices":["a","b"]}`)
	if got["question"] != "Which?" || len(got["options"].([]any)) != 2 {
		t.Fatalf("aliases: %v", got)
	}
	for _, in := range []string{`{"question":"Q","options":"[\"a\",\"b\"]"}`, `{"question":"Q","options":"a, b"}`, `{"question":"Q","options":"1. a\n2. b"}`, `{"question":"Q","options":"a | b"}`} {
		opts := run("question", in)["options"].([]any)
		if len(opts) != 2 || opts[0] != "a" || opts[1] != "b" {
			t.Errorf("%s -> %v", in, opts)
		}
	}
}

func TestImagesCountAsAFlatCostNotTheirBytes(t *testing.T) {
	img := fantasy.NewUserMessage("what is this", fantasy.FilePart{MediaType: "image/png", Data: make([]byte, 2<<20)})
	got := EstimateTokens([]fantasy.Message{img})
	if got < imageTokens || got > imageTokens+100 {
		t.Fatalf("a 2 MB image should cost about %d tokens, got %d", imageTokens, got)
	}
	plain := EstimateTokens([]fantasy.Message{fantasy.NewUserMessage("what is this")})
	if extra := got - plain; extra < imageTokens || extra > imageTokens+60 {
		t.Fatalf("the image should add about %d tokens, added %d", imageTokens, extra)
	}
}
