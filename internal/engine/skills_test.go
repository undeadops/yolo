package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
)

func addSkill(t *testing.T, name, desc, extra string) string {
	t.Helper()
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".claude", "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: " + desc + "\n---\nDo the " + name + " thing.\n"
	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644)
	if extra != "" {
		os.WriteFile(filepath.Join(dir, "notes.md"), []byte(extra), 0o644)
	}
	return dir
}

func TestSkillsAreListedCheaplyAndLoadedOnDemand(t *testing.T) {
	srv := newScripted(t, toolCall("skill", `{"name":"deploy"}`), say("ok"))
	eng := newEngine(t, srv.URL, config.Model{})
	addSkill(t, "deploy", "ship the service to production", "secret recipe")
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "deploy it"}, Events{}); err != nil {
		t.Fatal(err)
	}
	bodies := srv.requests()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d", len(bodies))
	}
	first, second := bodies[0], bodies[1]
	if !strings.Contains(first, "deploy: ship the service to production") || !strings.Contains(first, `\"skill\"`) && !strings.Contains(first, `"skill"`) {
		t.Fatalf("the list and the tool are offered:\n%s", first)
	}
	if strings.Contains(first, "Do the deploy thing") {
		t.Fatal("only the description is in the prompt; the body loads on demand")
	}
	if !strings.Contains(second, "Do the deploy thing") || !strings.Contains(second, "notes.md") {
		t.Fatalf("the loaded skill carries its body and bundled files:\n%s", second)
	}
}

func TestNoSkillsMeansNoSkillTool(t *testing.T) {
	srv := newScripted(t, say("hi"))
	eng := newEngine(t, srv.URL, config.Model{})
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "hi"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if body := srv.requests()[0]; strings.Contains(body, "Available skills") || strings.Contains(body, `"name":"skill"`) {
		t.Fatalf("nothing to offer:\n%s", body)
	}
}

func TestSkillsCanBeTurnedOffAndAskingForAMissingOneListsTheRest(t *testing.T) {
	addSkillTo := func(eng *Engine) {
		addSkill(t, "deploy", "ship it", "")
	}
	srv := newScripted(t, say("hi"))
	eng := newEngine(t, srv.URL, config.Model{})
	addSkillTo(eng)
	eng.Config.Skills = config.SkillsConfig{Off: true}
	if got := eng.Skills(); len(got) != 0 {
		t.Fatalf("off means none: %+v", got)
	}
	eng.Config.Skills = config.SkillsConfig{}
	list := eng.Skills()
	tool := eng.skillTool(list)
	resp, err := tool.Run(context.Background(), toolCallParams("skill", `{"name":"nope"}`))
	if err != nil || !resp.IsError || !strings.Contains(resp.Content, "deploy") {
		t.Fatalf("%+v %v", resp, err)
	}
}

func TestBundledSkillFilesAreReadableButNotWritable(t *testing.T) {
	srv := newScripted(t, say("x"))
	eng := newEngine(t, srv.URL, config.Model{})
	dir := addSkill(t, "deploy", "ship it", "secret recipe")
	eng.Workspace.Approver = &decider{allow: true}
	ws := *eng.Workspace
	ws.ReadRoots = skillRoots(eng.Skills())
	var read, write func(string) string
	for _, tl := range ws.All() {
		tl := tl
		switch tl.Info().Name {
		case "read_file":
			read = func(p string) string {
				r, _ := tl.Run(context.Background(), toolCallParams("read_file", `{"path":"`+p+`"}`))
				return r.Content
			}
		case "write_file":
			write = func(p string) string {
				r, _ := tl.Run(context.Background(), toolCallParams("write_file", `{"path":"`+p+`","content":"x"}`))
				return r.Content
			}
		}
	}
	if got := read(filepath.Join(dir, "notes.md")); got != "secret recipe" {
		t.Fatalf("read: %q", got)
	}
	if got := write(filepath.Join(dir, "evil.md")); !strings.Contains(got, "outside the allowed roots") {
		t.Fatalf("a skill folder is read-only: %q", got)
	}
}

func toolCallParams(name, input string) fantasy.ToolCall {
	return fantasy.ToolCall{ID: "c1", Name: name, Input: input}
}
