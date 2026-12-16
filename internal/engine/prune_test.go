package engine

import (
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/session"
)

func toolRow(id int64, output string) session.Row {
	return session.Row{ID: id, Message: fantasy.Message{
		Role:    fantasy.MessageRoleTool,
		Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: "c", Output: fantasy.ToolResultOutputContentText{Text: output}}},
	}}
}

func textRow(id int64, role fantasy.MessageRole, text string) session.Row {
	return session.Row{ID: id, Message: fantasy.Message{Role: role, Content: []fantasy.MessagePart{fantasy.TextPart{Text: text}}}}
}

func TestPruneWatermarkKeepsNewestResults(t *testing.T) {
	rows := []session.Row{
		textRow(1, fantasy.MessageRoleUser, "go"),
		toolRow(2, "a"), toolRow(3, "b"), toolRow(4, "c"), toolRow(5, "d"),
	}
	if got := pruneWatermark(rows, 2); got != 3 {
		t.Errorf("watermark = %d, want 3 (rows 4 and 5 stay whole)", got)
	}
	if got := pruneWatermark(rows, 4); got != 0 {
		t.Errorf("watermark = %d, want 0 when everything is kept", got)
	}
}

func TestPruneLiveStubsOnlyThroughWatermark(t *testing.T) {
	rows := []session.Row{toolRow(2, strings.Repeat("x", 500)), toolRow(3, "keep me")}
	out := pruneLive(rows, 2)
	if got := toolOutputText(out[0].Message.Content[0].(fantasy.ToolResultPart)); !strings.Contains(got, "pruned") || !strings.Contains(got, "500") {
		t.Errorf("row 2 not stubbed: %q", got)
	}
	if got := toolOutputText(out[1].Message.Content[0].(fantasy.ToolResultPart)); got != "keep me" {
		t.Errorf("row 3 changed: %q", got)
	}
	if got := toolOutputText(rows[0].Message.Content[0].(fantasy.ToolResultPart)); len(got) != 500 {
		t.Error("input rows were modified")
	}
}

func TestPruneIsStableAcrossTurns(t *testing.T) {
	rows := []session.Row{toolRow(2, "aaaa"), toolRow(3, "bbbb"), toolRow(4, "cccc")}
	first := pruneLive(rows, 2)
	second := pruneLive(append(rows, toolRow(5, "dddd")), 2)
	for i := range first {
		if toolOutputText(first[i].Message.Content[0].(fantasy.ToolResultPart)) != toolOutputText(second[i].Message.Content[0].(fantasy.ToolResultPart)) {
			t.Fatalf("row %d differs once newer rows arrive; the prefix would not cache", i)
		}
	}
}

func TestCacheIsColdOnlyForAnthropic(t *testing.T) {
	e := &Engine{Config: &config.Config{Provider: map[string]config.Provider{
		"claude": {Type: config.TypeAnthropic}, "omlx": {Type: config.TypeOpenAICompat},
	}}}
	old := time.Now().Add(-time.Hour)
	if !e.cacheIsCold("claude", old) {
		t.Error("an hour-old Anthropic cache should be cold")
	}
	if e.cacheIsCold("claude", time.Now()) {
		t.Error("a fresh cache should not be cold")
	}
	if e.cacheIsCold("omlx", old) {
		t.Error("local servers have no known cache lifetime")
	}
}

func TestPruneSettingsDefaults(t *testing.T) {
	at, keep := config.Compaction{}.PruneSettings()
	if at != 75 || keep != 5 {
		t.Errorf("defaults = %d, %d", at, keep)
	}
	at, _ = config.Compaction{AtPercent: 50, PruneAtPercent: 70}.PruneSettings()
	if at >= 50 {
		t.Errorf("prune threshold %d must stay below the compact threshold", at)
	}
}
