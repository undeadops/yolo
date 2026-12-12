package session

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func TestRowsAndSummaries(t *testing.T) {
	s := open(t)
	id, _ := s.Create("m", "/w", "hello")
	for i := 0; i < 3; i++ {
		if err := s.Append(id, "m", []fantasy.Message{fantasy.NewUserMessage(fmt.Sprintf("q%d", i))}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.Rows(id)
	if err != nil || len(rows) != 3 || rows[0].ID >= rows[1].ID || rows[1].ID >= rows[2].ID {
		t.Fatalf("rows = %+v %v", rows, err)
	}
	if _, ok, _ := s.LatestSummary(id); ok {
		t.Fatal("no summary yet")
	}
	if err := s.AddSummary(id, rows[0].ID, "first"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSummary(id, rows[1].ID, "second"); err != nil {
		t.Fatal(err)
	}
	sum, ok, err := s.LatestSummary(id)
	if err != nil || !ok || sum.Body != "second" || sum.ThroughID != rows[1].ID {
		t.Fatalf("summary = %+v %v %v", sum, ok, err)
	}
	if msgs, _ := s.Messages(id); len(msgs) != 3 {
		t.Fatal("summarizing must not delete messages")
	}
}

func TestContextTokensRoundTrip(t *testing.T) {
	s := open(t)
	id, _ := s.Create("m", "/w", "hi")
	if info, _ := s.Get(id); info.ContextTokens != 0 {
		t.Fatalf("starts at zero, got %d", info.ContextTokens)
	}
	if err := s.SetContextTokens(id, 12345); err != nil {
		t.Fatal(err)
	}
	if info, _ := s.Get(id); info.ContextTokens != 12345 {
		t.Fatalf("got %d", info.ContextTokens)
	}
	if infos, _ := s.List(5); len(infos) != 1 || infos[0].ContextTokens != 12345 {
		t.Fatalf("list = %+v", infos)
	}
}

func TestOpenMigratesAnOlderDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// The schema before summaries and context_tokens existed.
	if _, err := old.Exec(`
		CREATE TABLE sessions (id TEXT PRIMARY KEY, title TEXT NOT NULL, cwd TEXT NOT NULL, model TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
		CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT NOT NULL, body TEXT NOT NULL);
		INSERT INTO sessions VALUES ('abc', 'old session', '/w', 'm', 1, 1);`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open an old database: %v", err)
	}
	defer s.Close()
	info, err := s.Get("abc")
	if err != nil || info.Title != "old session" || info.ContextTokens != 0 {
		t.Fatalf("info = %+v %v", info, err)
	}
	if err := s.SetContextTokens("abc", 5); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSummary("abc", 1, "x"); err != nil {
		t.Fatal(err)
	}
	if again, err := Open(path); err != nil { // opening twice must not fail on the existing column
		t.Fatal(err)
	} else {
		again.Close()
	}
}

func imageMessage(data []byte) fantasy.Message {
	return fantasy.NewUserMessage("look at this", fantasy.FilePart{Filename: "shot.png", MediaType: "image/png", Data: data})
}

func TestImagesAreStoredAsFilesNotInRows(t *testing.T) {
	s := open(t)
	id, _ := s.Create("m", "/w", "pic")
	data := bytes.Repeat([]byte{0x89, 'P', 'N', 'G'}, 5000) // 20 KB
	msg := imageMessage(data)
	if err := s.Append(id, "m", []fantasy.Message{msg}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(id, "m", []fantasy.Message{imageMessage(data)}); err != nil { // same image again
		t.Fatal(err)
	}

	var body string
	if err := s.db.QueryRow(`SELECT body FROM messages WHERE session_id = ? ORDER BY id LIMIT 1`, id).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if len(body) > 1000 {
		t.Fatalf("the row holds %d bytes: the image should live in a file", len(body))
	}
	files, _ := os.ReadDir(s.imagesDir)
	if len(files) != 1 {
		t.Fatalf("identical images share one file, got %d", len(files))
	}
	if info, _ := files[0].Info(); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}

	msgs, err := s.Messages(id)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("%v %d", err, len(msgs))
	}
	fp, ok := msgs[0].Content[1].(fantasy.FilePart)
	if !ok || !bytes.Equal(fp.Data, data) || fp.MediaType != "image/png" {
		t.Fatalf("image not restored: %+v", msgs[0].Content[1])
	}
	rows, _ := s.Rows(id)
	if fp, ok := rows[1].Message.Content[1].(fantasy.FilePart); !ok || !bytes.Equal(fp.Data, data) {
		t.Fatal("Rows must restore images too")
	}
	if orig := msg.Content[1].(fantasy.FilePart); len(orig.Data) != len(data) {
		t.Fatal("the caller's message must not be modified")
	}
}

func TestMissingImageFileBecomesANote(t *testing.T) {
	s := open(t)
	id, _ := s.Create("m", "/w", "pic")
	s.Append(id, "m", []fantasy.Message{imageMessage([]byte("abc"))})
	files, _ := os.ReadDir(s.imagesDir)
	os.Remove(filepath.Join(s.imagesDir, files[0].Name()))

	msgs, err := s.Messages(id)
	if err != nil {
		t.Fatal(err)
	}
	note, ok := msgs[0].Content[1].(fantasy.TextPart)
	if !ok || !strings.Contains(note.Text, "no longer available") {
		t.Fatalf("got %+v", msgs[0].Content[1])
	}
}
