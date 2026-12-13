package config

import (
	"encoding/json"
	"testing"
)

func parseSkills(t *testing.T, body string) SkillsConfig {
	t.Helper()
	var w struct {
		Skills SkillsConfig `json:"skills"`
	}
	if err := json.Unmarshal([]byte(`{"skills":`+body+`}`), &w); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return w.Skills
}

func TestSkillsConfigForms(t *testing.T) {
	if !parseSkills(t, `false`).Off {
		t.Fatal("false turns skills off")
	}
	s := parseSkills(t, `{"paths":["~/my-skills"],"disabled":["noisy"]}`)
	if s.Off || s.Paths[0] != "~/my-skills" || s.Disabled[0] != "noisy" {
		t.Fatalf("%+v", s)
	}
	var bad struct {
		Skills SkillsConfig `json:"skills"`
	}
	if json.Unmarshal([]byte(`{"skills":"all"}`), &bad) == nil {
		t.Fatal("a string is not a valid setting")
	}
}

func TestSkillsConfigMerge(t *testing.T) {
	var cfg SkillsConfig
	cfg.merge(parseSkills(t, `{"paths":["a"],"disabled":["x"]}`))
	cfg.merge(parseSkills(t, `{"paths":["b"]}`))
	if len(cfg.Paths) != 2 || len(cfg.Disabled) != 1 {
		t.Fatalf("later files add to earlier ones: %+v", cfg)
	}
	cfg.merge(parseSkills(t, `false`))
	if !cfg.Off {
		t.Fatal("false turns it off")
	}
}
