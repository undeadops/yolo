package formatter

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/undeadops/yolo/internal/config"
)

// fakeTools installs formatter scripts on PATH. Each one logs how it was
// called and replaces the file (its last argument) with "formatted-by-NAME".
type fakeTools struct {
	bin string
	log string
}

func newFakeTools(t *testing.T) *fakeTools {
	t.Helper()
	ft := &fakeTools{bin: t.TempDir(), log: filepath.Join(t.TempDir(), "calls.log")}
	t.Setenv("PATH", ft.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FMT_LOG", ft.log)
	return ft
}

func (ft *fakeTools) add(t *testing.T, dir, name string, fail bool) string {
	t.Helper()
	body := "#!/bin/sh\necho \"$0 $* cwd=$(pwd) var=$MYVAR\" >> \"$FMT_LOG\"\n"
	if fail {
		body += "echo 'boom: bad input' >&2\nexit 1\n"
	} else {
		body += "f=\"\"; for a in \"$@\"; do f=\"$a\"; done\n[ -f \"$f\" ] && printf 'formatted-by-" + name + "\\n' > \"$f\"\nexit 0\n"
	}
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func (ft *fakeTools) calls() string {
	data, _ := os.ReadFile(ft.log)
	return string(data)
}

func cfg(t *testing.T, formatterJSON string) config.FormatterConfig {
	t.Helper()
	var wrapper struct {
		Formatter config.FormatterConfig `json:"formatter"`
	}
	if err := json.Unmarshal([]byte(`{"formatter":`+formatterJSON+`}`), &wrapper); err != nil {
		t.Fatal(err)
	}
	return wrapper.Formatter
}

func write(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestGofmtFormatsAGoFile(t *testing.T) {
	if _, err := exec.LookPath("gofmt"); err != nil {
		t.Skip("gofmt is not installed")
	}
	root := t.TempDir()
	path := write(t, filepath.Join(root, "a.go"), "package main\nfunc foo( ){ }\n")
	res := New(config.FormatterConfig{}, root).Format(context.Background(), path)
	if got := read(t, path); got != "package main\n\nfunc foo() {}\n" {
		t.Fatalf("file = %q", got)
	}
	if res.Formatter != "gofmt" || !res.Changed || res.Note() != "formatted with gofmt" {
		t.Fatalf("result = %+v", res)
	}
	if again := New(config.FormatterConfig{}, root).Format(context.Background(), path); again.Changed || again.Note() != "" {
		t.Fatalf("a formatted file changes nothing: %+v", again)
	}
}

func TestOnlyTheFinalExtensionMatchesAndCaseMatters(t *testing.T) {
	ft := newFakeTools(t)
	ft.add(t, ft.bin, "fmt-md", false)
	root := t.TempDir()
	f := New(cfg(t, `{"compound": {"command": ["fmt-md","$FILE"], "extensions": [".part.md"]},
	                 "upper":    {"command": ["fmt-md","$FILE"], "extensions": [".MD"]}}`), root)

	for _, name := range []string{"notes.part.md", "readme.md", "x.Md"} {
		path := write(t, filepath.Join(root, name), "x\n")
		if f.Format(context.Background(), path).Formatter != "" {
			t.Errorf("%s must not match (.part.md is not a final extension, matching is case-sensitive)", name)
		}
	}
	if f.Format(context.Background(), write(t, filepath.Join(root, "SHOUT.MD"), "x\n")).Formatter != "upper" {
		t.Fatal(".MD should match exactly")
	}
}

func TestBuiltinsRunOnlyWhenTheProjectUsesThem(t *testing.T) {
	ft := newFakeTools(t)
	ft.add(t, ft.bin, "prettier", false)
	root := t.TempDir()
	path := write(t, filepath.Join(root, "app.ts"), "let a=1\n")
	f := New(config.FormatterConfig{}, root)

	// prettier is installed but the project never declared it: it is left alone.
	if res := f.Format(context.Background(), path); res.Formatter != "" || read(t, path) != "let a=1\n" {
		t.Fatalf("prettier without a package.json dependency must not run: %+v", res)
	}

	write(t, filepath.Join(root, "package.json"), `{"devDependencies": {"prettier": "^3"}}`)
	if res := f.Format(context.Background(), path); res.Formatter != "prettier" || read(t, path) != "formatted-by-prettier\n" {
		t.Fatalf("declared and installed: %+v", res)
	}

	// The project's own node_modules/.bin copy wins over PATH.
	write(t, path, "let a=1\n")
	local := ft.add(t, filepath.Join(root, "node_modules", ".bin"), "prettier", false)
	f.Format(context.Background(), path)
	if !strings.Contains(ft.calls(), local) {
		t.Fatalf("expected the project-local prettier to run:\n%s", ft.calls())
	}
	if !strings.Contains(ft.calls(), "--write "+path) {
		t.Fatalf("prettier is run as `--write $FILE`:\n%s", ft.calls())
	}
}

func TestClangFormatNeedsItsConfigFile(t *testing.T) {
	ft := newFakeTools(t)
	ft.add(t, ft.bin, "clang-format", false)
	root := t.TempDir()
	path := write(t, filepath.Join(root, "src", "main.cpp"), "int  main(){}\n")
	f := New(config.FormatterConfig{}, root)
	if f.Format(context.Background(), path).Formatter != "" {
		t.Fatal("no .clang-format, no clang-format")
	}
	write(t, filepath.Join(root, ".clang-format"), "BasedOnStyle: LLVM\n")
	if f.Format(context.Background(), path).Formatter != "clang-format" {
		t.Fatal("with the config file in an ancestor directory it should run")
	}
}

func TestRuffNeedsAConfigAndComesBeforeUV(t *testing.T) {
	ft := newFakeTools(t)
	ft.add(t, ft.bin, "ruff", false)
	ft.add(t, ft.bin, "uv", false)
	root := t.TempDir()
	path := write(t, filepath.Join(root, "m.py"), "x=1\n")
	f := New(config.FormatterConfig{}, root)

	if res := f.Format(context.Background(), path); res.Formatter != "uv" {
		t.Fatalf("with no ruff config the next formatter, uv, is used: %+v", res)
	}
	write(t, path, "x=1\n")
	write(t, filepath.Join(root, "pyproject.toml"), "[tool.ruff]\nline-length = 100\n")
	if res := f.Format(context.Background(), path); res.Formatter != "ruff" {
		t.Fatalf("ruff configured: %+v", res)
	}
	if strings.Count(ft.calls(), "uv format -- ") != 1 { // once, in the first phase
		t.Fatalf("after ruff succeeds uv must not run again:\n%s", ft.calls())
	}
}

func TestFirstSuccessWinsAndAFailureFallsThroughToTheNext(t *testing.T) {
	ft := newFakeTools(t)
	ft.add(t, ft.bin, "broken-fmt", true)
	ft.add(t, ft.bin, "good-fmt", false)
	ft.add(t, ft.bin, "never-fmt", false)
	root := t.TempDir()
	path := write(t, filepath.Join(root, "a.foo"), "x\n")
	f := New(cfg(t, `{
		"first":  {"command": ["broken-fmt","$FILE"], "extensions": [".foo"]},
		"second": {"command": ["good-fmt","$FILE"],   "extensions": [".foo"]},
		"third":  {"command": ["never-fmt","$FILE"],  "extensions": [".foo"]}}`), root)

	res := f.Format(context.Background(), path)
	if res.Formatter != "second" || read(t, path) != "formatted-by-good-fmt\n" {
		t.Fatalf("result = %+v, file = %q", res, read(t, path))
	}
	if len(res.Failures) != 1 || !strings.Contains(res.Failures[0], "first") || !strings.Contains(res.Failures[0], "boom: bad input") {
		t.Fatalf("the failure should be recorded with its message: %v", res.Failures)
	}
	if strings.Contains(ft.calls(), "never-fmt") {
		t.Fatal("formatters after the first success must not run")
	}
}

func TestAllFailingLeavesTheFileAlone(t *testing.T) {
	ft := newFakeTools(t)
	ft.add(t, ft.bin, "broken-fmt", true)
	root := t.TempDir()
	path := write(t, filepath.Join(root, "a.foo"), "keep\n")
	res := New(cfg(t, `{"x": {"command": ["broken-fmt","$FILE"], "extensions": [".foo"]}}`), root).Format(context.Background(), path)
	if res.Formatter != "" || res.Changed || read(t, path) != "keep\n" || len(res.Failures) != 1 {
		t.Fatalf("result = %+v", res)
	}
	// A command that is not installed is just a failure too.
	res = New(cfg(t, `{"x": {"command": ["no-such-formatter-anywhere","$FILE"], "extensions": [".foo"]}}`), root).Format(context.Background(), path)
	if res.Formatter != "" || read(t, path) != "keep\n" {
		t.Fatalf("result = %+v", res)
	}
}

func TestConfigOverridesAndAdditions(t *testing.T) {
	ft := newFakeTools(t)
	ft.add(t, ft.bin, "custom-fmt", false)
	root := t.TempDir()

	// Environment is added to the parent's; $FILE is absolute; the command runs from the root.
	f := New(cfg(t, `{"mine": {"command": ["custom-fmt","--write","$FILE"], "extensions": [".custom"], "environment": {"MYVAR": "hello"}}}`), root)
	path := write(t, filepath.Join(root, "sub", "a.custom"), "x\n")
	if res := f.Format(context.Background(), path); res.Formatter != "mine" {
		t.Fatalf("result = %+v", res)
	}
	call := ft.calls()
	rootReal, _ := filepath.EvalSymlinks(root)
	if !strings.Contains(call, "--write "+path) || !strings.Contains(call, "var=hello") || !strings.Contains(call, "cwd="+rootReal) {
		t.Fatalf("call = %q (want absolute path, MYVAR, and cwd=%s)", call, rootReal)
	}

	// A custom entry needs both a command and extensions.
	g := New(cfg(t, `{"nocmd": {"extensions": [".custom"]}, "noext": {"command": ["custom-fmt","$FILE"]}}`), root)
	if g.Format(context.Background(), write(t, filepath.Join(root, "b.custom"), "x\n")).Formatter != "" {
		t.Fatal("an entry missing its command or extensions cannot run")
	}

	// Disabling a built-in, and replacing a built-in's extensions.
	ft.add(t, ft.bin, "gofmt", false) // a fake gofmt shadows the real one
	goFile := write(t, filepath.Join(root, "x.go"), "package x\n")
	if New(cfg(t, `{"gofmt": {"disabled": true}}`), root).Format(context.Background(), goFile).Formatter != "" {
		t.Fatal("a disabled built-in must not run")
	}
	h := New(cfg(t, `{"gofmt": {"extensions": [".gox"]}}`), root)
	if h.Format(context.Background(), goFile).Formatter != "" {
		t.Fatal(".go is no longer gofmt's after overriding its extensions")
	}
	if h.Format(context.Background(), write(t, filepath.Join(root, "x.gox"), "p\n")).Formatter != "gofmt" {
		t.Fatal("the new extension should match")
	}
	// A replaced command always runs, without the built-in's requirement checks.
	i := New(cfg(t, `{"prettier": {"command": ["custom-fmt","$FILE"]}}`), root)
	if i.Format(context.Background(), write(t, filepath.Join(root, "p.ts"), "x\n")).Formatter != "prettier" {
		t.Fatal("an explicit command is trusted")
	}
}

func TestCustomFormattersKeepConfigOrder(t *testing.T) {
	ft := newFakeTools(t)
	ft.add(t, ft.bin, "preferred-fmt", false)
	ft.add(t, ft.bin, "fallback-fmt", false)
	root := t.TempDir()
	path := write(t, filepath.Join(root, "a.foo"), "x\n")
	res := New(cfg(t, `{
		"preferred": {"command": ["preferred-fmt","$FILE"], "extensions": [".foo"]},
		"fallback":  {"command": ["fallback-fmt","$FILE"],  "extensions": [".foo"]}}`), root).Format(context.Background(), path)
	if res.Formatter != "preferred" {
		t.Fatalf("the first entry in the config is tried first: %+v", res)
	}
}

func TestFormattingOffAndNilAreHarmless(t *testing.T) {
	if New(cfg(t, `false`), t.TempDir()) != nil {
		t.Fatal(`"formatter": false should give no formatter`)
	}
	var f *Formatter
	if res := f.Format(context.Background(), "/no/such/file"); res.Formatter != "" || res.Changed || len(res.Failures) != 0 {
		t.Fatalf("%+v", res)
	}
	if f.FormatFile(context.Background(), "/no/such/file") != "" {
		t.Fatal("nil formatter notes nothing")
	}
	real := New(config.FormatterConfig{}, t.TempDir())
	if res := real.Format(context.Background(), "/no/such/file.go"); res.Changed || res.Formatter != "" {
		t.Fatalf("a missing file is skipped: %+v", res)
	}
}

func TestAHungFormatterIsCutOff(t *testing.T) {
	ft := newFakeTools(t)
	script := filepath.Join(ft.bin, "slow-fmt")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { runTimeout = d }(runTimeout)
	runTimeout = 200 * time.Millisecond
	root := t.TempDir()
	path := write(t, filepath.Join(root, "a.foo"), "keep\n")
	start := time.Now()
	res := New(cfg(t, `{"x": {"command": ["slow-fmt","$FILE"], "extensions": [".foo"]}}`), root).Format(context.Background(), path)
	if time.Since(start) > 3*time.Second || res.Formatter != "" || read(t, path) != "keep\n" {
		t.Fatalf("took %v, result %+v", time.Since(start), res)
	}
}

func TestEveryBuiltinHasACommandWithFILEAndExtensions(t *testing.T) {
	seen := map[string]bool{}
	for _, b := range builtins {
		if seen[b.name] {
			t.Errorf("duplicate built-in %s", b.name)
		}
		seen[b.name] = true
		if len(b.extensions) == 0 || len(b.command) == 0 {
			t.Errorf("%s has no command or extensions", b.name)
		}
		for _, ext := range b.extensions {
			if !strings.HasPrefix(ext, ".") {
				t.Errorf("%s: extension %q needs its leading dot", b.name, ext)
			}
		}
		if !strings.Contains(strings.Join(b.command, " "), "$FILE") {
			t.Errorf("%s: the command has no $FILE", b.name)
		}
	}
	for _, name := range []string{"gofmt", "prettier", "biome", "ruff", "uv", "rustfmt", "shfmt", "clang-format", "rubocop", "terraform", "dart"} {
		if !seen[name] {
			t.Errorf("opencode's built-in %s is missing", name)
		}
	}
	if len(builtins) != 26 {
		t.Errorf("opencode documents 26 built-ins, have %d", len(builtins))
	}
}

func TestEditorConfigAfterAFormatter(t *testing.T) {
	ft := newFakeTools(t)
	ft.add(t, ft.bin, "x-fmt", false)
	root := t.TempDir()
	write(t, filepath.Join(root, ".editorconfig"), "root = true\n[*]\ntrim_trailing_whitespace = true\ninsert_final_newline = true\nindent_style = space\nindent_size = 4\n")
	path := write(t, filepath.Join(root, "a.foo"), "x\n")
	res := New(cfg(t, `{"x": {"command": ["x-fmt","$FILE"], "extensions": [".foo"]}}`), root).Format(context.Background(), path)
	if res.Formatter != "x" || read(t, path) != "formatted-by-x-fmt\n" {
		t.Fatalf("result %+v, file %q", res, read(t, path))
	}
}

func TestEditorConfigAloneRewritesWhitespaceAndKeepsNesting(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".editorconfig"),
		"root = true\n\n[*.txt]\ntrim_trailing_whitespace = true\ninsert_final_newline = true\nindent_style = space\nindent_size = 4\n\n[*.log]\ninsert_final_newline = false\n")
	f := New(config.FormatterConfig{}, root)

	path := write(t, filepath.Join(root, "notes.txt"), "a   \n\tb\t\n\t\tc\nd")
	res := f.Format(context.Background(), path)
	if got := read(t, path); got != "a\n    b\n        c\nd\n" {
		t.Fatalf("file = %q (tabs become spaces per level, trailing space trimmed, one final newline)", got)
	}
	if res.Formatter != "" || !res.Changed || res.Note() != "formatted per .editorconfig" {
		t.Fatalf("result = %+v", res)
	}

	logFile := write(t, filepath.Join(root, "run.log"), "line\n\n")
	f.Format(context.Background(), logFile)
	if got := read(t, logFile); got != "line" {
		t.Fatalf("insert_final_newline = false removes trailing newlines: %q", got)
	}

	other := write(t, filepath.Join(root, "data.bin"), "keep  \n\t\n")
	if f.Format(context.Background(), other).Changed || read(t, other) != "keep  \n\t\n" {
		t.Fatal("a file no section matches is untouched")
	}
}

func TestEditorConfigPrecedenceAndGlobs(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".editorconfig"), "root = true\n[*]\ntrim_trailing_whitespace = true\ninsert_final_newline = true\n[*.{md,txt}]\ntrim_trailing_whitespace = false\n")
	write(t, filepath.Join(root, "docs", ".editorconfig"), "[*.md]\ntrim_trailing_whitespace = true\n")
	f := New(config.FormatterConfig{}, root)

	top := write(t, filepath.Join(root, "a.txt"), "x  \n")
	f.Format(context.Background(), top)
	if read(t, top) != "x  \n" {
		t.Fatalf("a later section in the same file overrides an earlier one, and braces expand: %q", read(t, top))
	}
	nearer := write(t, filepath.Join(root, "docs", "b.md"), "y  \n")
	f.Format(context.Background(), nearer)
	if read(t, nearer) != "y\n" {
		t.Fatalf("an .editorconfig nearer the file wins: %q", read(t, nearer))
	}
	both := write(t, filepath.Join(root, "docs", "c.txt"), "z  ")
	f.Format(context.Background(), both)
	if read(t, both) != "z  \n" {
		t.Fatalf("settings from the parent apply too: %q", read(t, both))
	}
}

func TestEditorConfigRootStopsTheSearch(t *testing.T) {
	outer := t.TempDir()
	write(t, filepath.Join(outer, ".editorconfig"), "[*]\ninsert_final_newline = true\n")
	inner := filepath.Join(outer, "proj")
	write(t, filepath.Join(inner, ".editorconfig"), "root = true\n[*.go]\ntrim_trailing_whitespace = true\n")
	path := write(t, filepath.Join(inner, "a.txt"), "no newline")
	New(config.FormatterConfig{}, inner).Format(context.Background(), path)
	if read(t, path) != "no newline" {
		t.Fatal("root = true must stop the search from reaching the outer file")
	}
}
