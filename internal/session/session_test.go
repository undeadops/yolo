package session

import (
	"errors"
	"path/filepath"
	"testing"

	"charm.land/fantasy"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "sub", "yolo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestRoundTripMessages(t *testing.T) {
	s := open(t)
	id, err := s.Create("omlx/a", "/work", "hello\nsecond line")
	if err != nil {
		t.Fatal(err)
	}
	in := []fantasy.Message{
		fantasy.NewUserMessage("hello"),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.TextPart{Text: "calling"},
			fantasy.ToolCallPart{ToolCallID: "c1", ToolName: "bash", Input: `{"command":"ls"}`},
		}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: "c1", Output: fantasy.ToolResultOutputContentText{Text: "a.go"}},
		}},
	}
	if err := s.Append(id, "claude/x", in); err != nil {
		t.Fatal(err)
	}
	got, err := s.Messages(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Role != fantasy.MessageRoleUser || got[2].Role != fantasy.MessageRoleTool {
		t.Fatalf("got %+v", got)
	}
	call, ok := got[1].Content[1].(fantasy.ToolCallPart)
	if !ok || call.ToolName != "bash" || call.ToolCallID != "c1" {
		t.Fatalf("tool call lost: %+v", got[1].Content)
	}
	info, _ := s.Get(id)
	if info.Title != "hello" || info.Model != "claude/x" {
		t.Fatalf("info = %+v", info)
	}
}

func TestLatestIsPerDirectory(t *testing.T) {
	s := open(t)
	a, _ := s.Create("m", "/a", "one")
	b, _ := s.Create("m", "/b", "two")
	a2, _ := s.Create("m", "/a", "three")

	got, err := s.Latest("/a")
	if err != nil || got.ID != a2 {
		t.Fatalf("got %+v %v, want %s (not %s)", got, err, a2, a)
	}
	if got, _ := s.Latest("/b"); got.ID != b {
		t.Fatalf("got %+v", got)
	}
	if _, err := s.Latest("/none"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestAppendUnknownSession(t *testing.T) {
	s := open(t)
	if err := s.Append("nope", "m", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestList(t *testing.T) {
	s := open(t)
	s.Create("m", "/a", "one")
	s.Create("m", "/a", "two")
	got, err := s.List(1)
	if err != nil || len(got) != 1 || got[0].Title != "two" {
		t.Fatalf("got %+v %v", got, err)
	}
}
