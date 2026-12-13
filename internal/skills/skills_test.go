package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func skillFile(name, desc, body string) string {
	return fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n%s\n", name, desc, body)
}

func names(all []Skill) string {
	var out []string
	for _, s := range all {
		out = append(out, s.Name)
	}
	return strings.Join(out, ",")
}

func TestFindsSkillsInEveryKnownFolder(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "code", "p")
	put(t, filepath.Join(home, ".claude/skills/a/SKILL.md"), skillFile("a", "from claude home", "A"))
	put(t, filepath.Join(home, ".config/yolo/skills/b/SKILL.md"), skillFile("b", "from yolo home", "B"))
	put(t, filepath.Join(home, ".config/opencode/skills/c/SKILL.md"), skillFile("c", "from opencode", "C"))
	put(t, filepath.Join(home, "code/.agents/skills/d/SKILL.md"), skillFile("d", "parent project", "D"))
	put(t, filepath.Join(proj, ".yolo/skills/e/SKILL.md"), skillFile("e", "project", "E"))
	put(t, filepath.Join(proj, ".claude/skills/f/SKILL.md"), skillFile("f", "project claude", "F"))

	if got := names(Load(proj, home, Options{})); got != "a,b,c,d,e,f" {
		t.Fatalf("got %s", got)
	}
}

func TestMostSpecificSkillWinsByName(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "p")
	put(t, filepath.Join(home, ".claude/skills/review/SKILL.md"), skillFile("review", "global", "global body"))
	put(t, filepath.Join(proj, ".yolo/skills/review/SKILL.md"), skillFile("review", "project", "project body"))
	all := Load(proj, home, Options{})
	if len(all) != 1 || all[0].Description != "project" {
		t.Fatalf("%+v", all)
	}
}

func TestSymlinkedSkillLoadsOnce(t *testing.T) {
	home := t.TempDir()
	put(t, filepath.Join(home, ".config/yolo/skills/x/SKILL.md"), skillFile("x", "d", "b"))
	if err := os.MkdirAll(filepath.Join(home, ".claude/skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".config/yolo/skills/x"), filepath.Join(home, ".claude/skills/x")); err != nil {
		t.Fatal(err)
	}
	if all := Load(filepath.Join(home, "p"), home, Options{}); len(all) != 1 {
		t.Fatalf("%+v", all)
	}
}

func TestFrontmatterVariants(t *testing.T) {
	home := t.TempDir()
	skills := filepath.Join(home, ".claude/skills")
	put(t, filepath.Join(skills, "folded/SKILL.md"), "---\ndescription: >\n  Reviews code\n  for bugs.\n---\nbody")
	put(t, filepath.Join(skills, "nodesc/SKILL.md"), "---\nname: nodesc\n---\nbody")
	put(t, filepath.Join(skills, "nofront/SKILL.md"), "just text")
	put(t, filepath.Join(skills, "badname/SKILL.md"), skillFile("bad name!", "d", "b"))
	put(t, filepath.Join(skills, "broken/SKILL.md"), "---\ndescription: [unclosed\n---\nbody")
	put(t, filepath.Join(skills, "crlf/SKILL.md"), "---\r\nname: crlf\r\ndescription: windows file\r\n---\r\nbody")
	all := Load(filepath.Join(home, "p"), home, Options{})
	if names(all) != "crlf,folded" {
		t.Fatalf("got %s", names(all))
	}
	if all[1].Description != "Reviews code for bugs." || all[1].Name != "folded" {
		t.Fatalf("the name defaults to the folder and folded text joins: %+v", all[1])
	}
}

func TestVisibilityFlags(t *testing.T) {
	home := t.TempDir()
	skills := filepath.Join(home, ".claude/skills")
	put(t, filepath.Join(skills, "manual/SKILL.md"), "---\nname: manual\ndescription: only the user starts it\ndisable-model-invocation: true\n---\nb")
	put(t, filepath.Join(skills, "auto/SKILL.md"), "---\nname: auto\ndescription: only the model\nuser-invocable: false\n---\nb")
	put(t, filepath.Join(skills, "both/SKILL.md"), skillFile("both", "either", "b"))
	all := Load(filepath.Join(home, "p"), home, Options{})
	if got := names(ForModel(all)); got != "auto,both" {
		t.Fatalf("model sees %s", got)
	}
	if got := names(ForUser(all)); got != "both,manual" {
		t.Fatalf("user sees %s", got)
	}
}

func TestOptionsAddPathsAndDisable(t *testing.T) {
	home := t.TempDir()
	extra := t.TempDir()
	put(t, filepath.Join(extra, "shared/SKILL.md"), skillFile("shared", "d", "b"))
	put(t, filepath.Join(home, ".claude/skills/off/SKILL.md"), skillFile("off", "d", "b"))
	put(t, filepath.Join(home, "p/rel/one/SKILL.md"), skillFile("one", "d", "b"))
	all := Load(filepath.Join(home, "p"), home, Options{Paths: []string{extra, "rel"}, Disabled: []string{"off"}})
	if names(all) != "one,shared" {
		t.Fatalf("got %s", names(all))
	}
}

func TestRenderGivesBodyWithoutFrontmatterAndBundledFiles(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude/skills/deploy")
	put(t, filepath.Join(dir, "SKILL.md"), skillFile("deploy", "ship it", "Run scripts/go.sh then report."))
	put(t, filepath.Join(dir, "scripts/go.sh"), "echo hi")
	s := Load(filepath.Join(home, "p"), home, Options{})[0]
	out, err := s.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{dir, "Run scripts/go.sh then report.", "- scripts/go.sh"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "description:") || strings.Contains(out, "SKILL.md\n") {
		t.Fatalf("frontmatter and SKILL.md itself should not appear:\n%s", out)
	}
}

func TestFormatIsShortAndCapped(t *testing.T) {
	var all []Skill
	for i := 0; i < 200; i++ {
		all = append(all, Skill{Name: fmt.Sprintf("skill-%03d", i), Description: strings.Repeat("word ", 100)})
	}
	got := Format(all)
	if len(got) > maxListedBytes+200 || !strings.Contains(got, "and ") || !strings.Contains(got, "more") {
		t.Fatalf("list should be capped with a note, got %d bytes", len(got))
	}
	if strings.Contains(got, strings.Repeat("word ", 100)) {
		t.Fatal("long descriptions are shortened")
	}
	if Format(nil) != "" {
		t.Fatal("no skills, no section")
	}
}
