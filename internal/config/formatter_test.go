package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func parseFormatter(t *testing.T, body string) FormatterConfig {
	t.Helper()
	var w struct {
		Formatter FormatterConfig `json:"formatter"`
	}
	if err := json.Unmarshal([]byte(`{"formatter":`+body+`}`), &w); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return w.Formatter
}

func names(f FormatterConfig) string {
	var out []string
	for _, e := range f.Entries {
		out = append(out, e.Name)
	}
	return strings.Join(out, ",")
}

func TestFormatterConfigForms(t *testing.T) {
	if f := parseFormatter(t, `false`); !f.Off {
		t.Fatal("false turns formatting off")
	}
	if f := parseFormatter(t, `true`); f.Off || len(f.Entries) != 0 {
		t.Fatalf("true is the built-ins: %+v", f)
	}
	f := parseFormatter(t, `{
		"zeta":  {"command": ["z","$FILE"], "extensions": [".z"], "environment": {"A": "1"}},
		"alpha": {"disabled": true},
		"mid":   {"extensions": [".m"]}}`)
	if names(f) != "zeta,alpha,mid" {
		t.Fatalf("entries must keep the order they were written in, got %s", names(f))
	}
	z := f.Entries[0]
	if z.Command[0] != "z" || z.Extensions[0] != ".z" || z.Environment["A"] != "1" || z.Disabled {
		t.Fatalf("zeta = %+v", z)
	}
	if !f.Entries[1].Disabled || f.Entries[1].Command != nil || f.Entries[2].Command != nil || f.Entries[2].Extensions[0] != ".m" {
		t.Fatalf("omitted fields stay unset: %+v %+v", f.Entries[1], f.Entries[2])
	}

	var w struct {
		Formatter FormatterConfig `json:"formatter"`
	}
	for _, bad := range []string{`{"formatter": "yes"}`, `{"formatter": 3}`, `{"formatter": {"x": "nope"}}`, `{"formatter": [1]}`} {
		if err := json.Unmarshal([]byte(bad), &w); err == nil {
			t.Errorf("%s should be rejected", bad)
		}
	}
	if err := json.Unmarshal([]byte(`{}`), &w); err != nil || w.Formatter.Off || len(w.Formatter.Entries) != 0 {
		t.Fatal("left out means the default: on, no overrides")
	}
}

func TestFormatterConfigMerge(t *testing.T) {
	var f FormatterConfig
	f.merge(parseFormatter(t, `{"prettier": {"extensions": [".md"], "environment": {"A": "1"}}, "mine": {"command": ["m","$FILE"], "extensions": [".m"]}}`))
	f.merge(parseFormatter(t, `{}`)) // an empty object keeps what is inherited
	if names(f) != "prettier,mine" {
		t.Fatalf("{} must change nothing, got %s", names(f))
	}

	f.merge(parseFormatter(t, `{"prettier": {"environment": {"B": "2"}}, "mine": {"disabled": true}, "extra": {"command": ["e","$FILE"], "extensions": [".e"]}}`))
	if names(f) != "prettier,mine,extra" {
		t.Fatalf("same-named entries merge, new ones are added: %s", names(f))
	}
	p := f.Entries[0]
	if p.Extensions[0] != ".md" || p.Environment["A"] != "1" || p.Environment["B"] != "2" {
		t.Fatalf("fields not mentioned are kept and environments combine: %+v", p)
	}
	if !f.Entries[1].Disabled || f.Entries[1].Command[0] != "m" {
		t.Fatalf("disabling keeps the rest: %+v", f.Entries[1])
	}

	f.merge(parseFormatter(t, `true`))
	if f.Off || len(f.Entries) != 0 {
		t.Fatalf("true resets to the built-ins: %+v", f)
	}
	f.merge(parseFormatter(t, `{"x": {"command": ["x","$FILE"], "extensions": [".x"]}}`))
	f.merge(parseFormatter(t, `false`))
	if !f.Off {
		t.Fatal("false turns it off even over entries")
	}
}

func TestFormatterSettingAcrossConfigFiles(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{"formatter": {"prettier": {"disabled": true}}}`)
	writeFile(t, dir, "yolo.json", `{"formatter": {"shfmt": {"disabled": true}}}`)
	t.Chdir(dir)
	cfg, err := Load(user)
	if err != nil {
		t.Fatal(err)
	}
	if names(cfg.Formatter) != "prettier,shfmt" || cfg.Formatter.Off {
		t.Fatalf("the project file adds to the user file: %+v", cfg.Formatter)
	}
	writeFile(t, dir, "yolo.json", `{"formatter": false}`)
	if cfg, _ := Load(user); !cfg.Formatter.Off {
		t.Fatal("a project can turn formatting off")
	}
	t.Chdir(t.TempDir()) // away from the project file that turned it off
	if cfg, _ := Load(writeFile(t, t.TempDir(), "u.json", `{}`)); cfg.Formatter.Off {
		t.Fatal("formatting is on by default")
	}
}
