package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/skills"
)

func addSkill(t *testing.T, name, frontExtra string) {
	t.Helper()
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".claude", "skills", name)
	os.MkdirAll(dir, 0o755)
	body := "---\nname: " + name + "\ndescription: does " + name + "\n" + frontExtra + "---\nSteps for " + name + ".\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSlashNameStartsASkillTurn(t *testing.T) {
	m, _ := newModel(t)
	addSkill(t, "review", "")
	m.send = func(tea.Msg) {}

	cmd := m.command("/review the parser")
	if cmd == nil || !m.running {
		t.Fatal("a skill command starts a turn")
	}
	last := m.blocks[len(m.blocks)-1]
	if last.kind != blockUser || last.text != "/review the parser" {
		t.Fatalf("the transcript shows what the user typed, not the skill text: %+v", last)
	}
}

func TestSkillPromptKeepsTheUsersWordsFirstAndRecallsThem(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".claude/skills/review")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: review\ndescription: d\n---\nCheck for bugs.\n"), 0o644)
	s := skills.Load(home, home, skills.Options{})[0]

	prompt, err := skillPrompt(s, "/review the parser", "the parser")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(prompt, "/review the parser\n\n[yolo: the user started the skill") ||
		!strings.Contains(prompt, "Check for bugs.") || !strings.HasSuffix(prompt, "Task from the user: the parser") {
		t.Fatalf("prompt:\n%s", prompt)
	}
	msgs := []fantasy.Message{fantasy.NewUserMessage(prompt)}
	if got := userPrompts(msgs); len(got) != 1 || got[0] != "/review the parser" {
		t.Fatalf("history shows what was typed: %q", got)
	}
}

func TestOnlyUserVisibleSkillsAreSlashCommands(t *testing.T) {
	m, _ := newModel(t)
	addSkill(t, "internal", "user-invocable: false\n")
	addSkill(t, "manual", "disable-model-invocation: true\n")
	if _, ok := m.skillCommand("/internal", ""); ok {
		t.Fatal("a model-only skill is not a user command")
	}
	m.send = func(tea.Msg) {}
	if cmd, ok := m.skillCommand("/manual", ""); !ok || cmd == nil {
		t.Fatal("a user-only skill runs from the keyboard")
	}
	if _, ok := m.skillCommand("/nothing", ""); ok {
		t.Fatal("unknown names fall through to the help")
	}
}

func TestSkillsListSaysWhoCanUseEach(t *testing.T) {
	m, _ := newModel(t)
	m.command("/skills")
	if got := lastNotice(t, m); !strings.Contains(got, "no skills found") {
		t.Fatalf("empty: %s", got)
	}
	addSkill(t, "both", "")
	addSkill(t, "manual", "disable-model-invocation: true\n")
	addSkill(t, "auto", "user-invocable: false\n")
	m.command("/skills")
	got := lastNotice(t, m)
	for _, want := range []string{"/both  does both", "/manual [you only]", "/auto [model only]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %s", want, got)
		}
	}
}
