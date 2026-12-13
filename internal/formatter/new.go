// Package formatter runs yolo's save-time formatters: commands run against a file it was
// just written to, so edits land already formatted. Like opencode's built-in formatters,
// selection is two things — an `.editorconfig` found walking up from the file, and a
// built-in map of language to command. With no editorconfig or registry match there is
// nothing to run, and that is fine: formatters are an opt-in aid, not a gate.
package formatter

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Formatter is the interface tools needs: run formatters against a file with new content,
// best-effort. See New for the concrete implementation and tools.Formatter for how it is
// wired into write_file / edit_file.

type Formatter interface {
	Format(path, content string)
}

var (
	errEmpty             = errors.New("empty formatter command")
	errUnterminatedQuote = errors.New("unterminated quote in formatter command")
)

// Registry is the built-in map of language to command. It mirrors opencode's default
// formatters closely enough that projects move between the two without rewriting their
// conventions. Languages absent from the map produce no command; if a project needs one it
// can be added here, or via its editorconfig.

var Registry = map[string]string{
	"go":         "gofmt",
	"rust":       "cargo fmt --message-format=json-fixable -",
	"typescript": "prettier --stdin-filepath {path}",
	"javascript": "prettier --stdin-filepath {path}",
	"json":       "editorconfig-checker", // bundled in formatters.json as json
	"jsonc":      "editorconfig-checker",
	"yaml":       "black -q",
	"python":     "prettier --stdin-filepath {path} -u --parser python",
	"markdown":   "prettier --stdin-filepath {path}",
	"css":        "prettier --stdin-filepath {path}",
	"less":       "prettier --stdin-filepath {path}",
	"scss":       "prettier --stdin-filepath {path}",
	"sass":       "prettier --stdin-filepath {path}",
	"html":       "prettier --stdin-filepath {path}",
	"vue":        "prettier --stdin-filepath {path}",
	"svelte":     "prettier --stdin-filepath {path} --plugin prettier-plugin-svelte",
	"php":        "prettier --stdin-filepath {path}",
	"ruby":       "rubocop -A",
	"sql":        "editorconfig-checker",
	"plaintext":  "editorconfig-checker", // .txt files
}

// languageFor returns the registry language for an extension (lower-cased), or "".
func languageFor(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".go":
		return "go"
	case ".rs":
		return "rust"
	case ".ts", ".tsx":
		return "typescript"
	case ".js", ".jsx", ".cjs", ".mjs":
		return "javascript"
	case ".json", ".jsonc":
		if strings.EqualFold(filepath.Ext(path), ".json") {
			return "json"
		}
		return "jsonc"
	case ".yml", ".yaml":
		return "yaml"
	case ".py":
		return "python"
	case ".md", ".markdown":
		return "markdown"
	case ".css":
		return "css"
	case ".less":
		return "less"
	case ".scss", ".sass":
		return "scss"
	case ".html", ".htm":
		return "html"
	case ".vue":
		return "vue"
	case ".svelte":
		return "svelte"
	case ".php":
		return "php"
	case ".rb":
		return "ruby"
	case ".sql":
		return "sql"
	default:
		if ext == "" {
			return "plaintext"
		}
		return strings.TrimPrefix(ext, ".")
	}
}

// New returns a value satisfying tools.Formatter: run formatters against a file with new
// content, best-effort. A failing command is logged to the returned streams (if any) and
// swallowed — it never aborts the write.
func New(stdout, stderr interface {
	Write([]byte) (int, error)
}) Formatter {
	return newRunner{stdout: stdout, stderr: stderr}
}

type newRunner struct {
	stdout interface{ Write([]byte) (int, error) }
	stderr interface{ Write([]byte) (int, error) }
}

// Format runs formatters for path given its new content. It is a no-op when there is
// nothing to run (no editorconfig match, no registry command). A failing command does not
// stop the write.
func (r newRunner) Format(path, content string) {
	changed, err := RunOnce(context.Background(), path, content)
	if changed || err != nil {
		r.logf(err)
	}
}

// RunOnce applies EditorConfig rules or the registry command for path's language and writes
// back any change. changed reports whether the on-disk file was rewritten (registry paths).

func RunOnce(ctx context.Context, path, content string) (changed bool, err error) {
	if cfg, ok := locateEditorConfig(path); ok { // EditorConfig matches on language (not
		if t, matched := cfg.matching(path); matched { // extension) — consult it first.
			return false, applyTool(path, content, t) // editorconfig edits in place.
		}
	}
	cmd, ok := selectCommand(path) // registry command for the file's language, if any.
	if !ok {
		return false, nil // nothing to run.
	}
	args, splitErr := splitCmd(cmd)
	if splitErr != nil {
		return false, splitErr
	}
	args = substitutePath(args, path) // substitute the file; trailing {path} => stdin/stdout.
	if len(args) == 0 {
		return false, nil
	}
	stdout, stderr, runErr := execCommand(ctx, args, content) // read stdin, write stdout.
	if runErr != nil {
		return false, formatError(args, stdout, stderr, runErr)
	}
	if newContent := trimLeadingNewline(stdout); newContent != content { // made a change.
		return true, os.WriteFile(path, []byte(newContent), 0o644)
	}
	return false, nil // command succeeded but its output already matched.
}

// selectCommand returns the registry command for path's language, and ok true when one is
// configured (matched on extension).
func selectCommand(path string) (string, bool) {
	cmd, ok := Registry[languageFor(path)]
	return cmd, ok
}

// logf writes to both diagnostic streams (either may be nil). err is the formatter failure.
func (r newRunner) logf(err error) {
	if err == nil {
		return
	}
	msg := "formatter failed: " + err.Error() + "\n"
	if r.stderr != nil {
		_, _ = r.stderr.Write([]byte(msg))
	}
	if r.stdout != nil {
		_, _ = r.stdout.Write([]byte(msg))
	}
}

// applyTool applies an EditorConfig match's rules (final_newline, trim_trailing_whitespace)
// to content and writes the result. EditorConfig carries rules (not commands); projects
// that want a command use the registry's language map instead, handled by RunOnce.
func applyTool(path, content string, t *tool) error {
	for _, m := range t.Match {
		content = applyRules(content, m)
	}
	if strings.EqualFold(t.Indent, "space") {
		content = toSpaces(content, t.TabWidth)
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// applyRules applies a matcher's final_newline and trim_trailing_whitespace rules.
func applyRules(content string, m matcher) string {
	if m.LastNL != nil {
		content = withFinalNewline(content, *m.LastNL)
	}
	if m.TrailingSpace != nil {
		content = stripTrailing(content, *m.TrailingSpace)
	}
	return content
}

// withFinalNewline forces content to end with exactly one "\n" (want true) or none
// (want false).
func withFinalNewline(content string, want bool) string {
	trimmed := strings.TrimRight(content, "\n")
	if !want {
		return trimmed
	}
	return trimmed + "\n"
}

// stripTrailing removes (want true) or preserves (want false) trailing whitespace on each
// line. It always leaves the final newline intact when present.
func stripTrailing(content string, want bool) string {
	if !want {
		return content
	}
	var b strings.Builder
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		b.WriteString(strings.TrimRight(line, " \t"))
		if i < len(lines)-1 || line != "" { // keep newlines between lines; preserve the final one.
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// toSpaces converts leading tabs and indented runs of space_units spaces (or fewer) to
// spaces. A tab_size of 0 means "use the file's own", so tabs are left untouched.
func toSpaces(content string, size int) string {
	if size < 1 {
		return content
	}
	var b strings.Builder
	for _, line := range strings.Split(content, "\n") {
		var indent string
		if strings.HasPrefix(line, "\t") { // a tab-indented line rewrites to spaces.
			indent = strings.Repeat(" ", size)
		} else if unit := indentUnit(line, size); unit > 0 { // runs of space_units spaces.
			indent = strings.Repeat(" ", unit)
		}
		b.WriteString(indent)
		b.WriteString(strings.TrimLeft(line, " \t"))
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// indentUnit finds the length of the longest leading run of spaces divisible by size on a
// line, or 0.
func indentUnit(line string, size int) int {
	lead := len(line) - len(strings.TrimLeft(line, " "))
	for i := size; i <= lead && i%size == 0; i += size {
		if isAllSpaces(line[lead-i : lead]) {
			return i
		}
	}
	return 0
}

// isAllSpaces reports whether s consists solely of spaces (empty counts as all-spaces).
func isAllSpaces(s string) bool {
	if s == "" {
		return true
	}
	for _, r := range s {
		if r != ' ' {
			return false
		}
	}
	return true
}

// splitCmd splits a command like "gofmt" or "cargo fmt --message-format=json-fixable -"
// into argv. It fails on malformed quoted segments.
func splitCmd(cmd string) ([]string, error) {
	if cmd == "" {
		return nil, errEmpty
	}
	var argv []string
	for {
		cmd = strings.TrimLeft(cmd, " \t")
		if cmd == "" {
			return argv, nil
		}
		if cmd[0] == '"' || cmd[0] == '\'' { // honour quotes: "gofmt" or 'cargo fmt'.
			q := cmd[0]
			end := strings.IndexByte(cmd[1:], q)
			if end < 0 {
				return nil, errUnterminatedQuote
			}
			argv = append(argv, cmd[1:1+end])
			cmd = cmd[1+end+1:]
			continue
		}
		next := strings.IndexFunc(cmd, func(r rune) bool { return r == ' ' || r == '\t' })
		if next < 0 {
			return append(argv, cmd), nil
		}
		argv = append(argv, cmd[:next])
		cmd = cmd[next:]
	}
}

// substitutePath replaces {path} in each argv element with the file's path, except a
// trailing "{path}" (which is kept as-is so execCommand sees it and pipes stdin). Returns
// the (possibly shortened) argv.
func substitutePath(args []string, path string) []string {
	var out []string
	for i, a := range args {
		if i == len(args)-1 && strings.Trim(a, "{}") == "path" { // keep as stdin marker.
			out = append(out, "{path}")
			continue
		}
		out = append(out, strings.ReplaceAll(a, "{path}", path))
	}
	return out
}

// execCommand runs args (argv), capturing combined stdout and stderr. It returns the
// outputs and any error from starting or running the command. When the argv is just the
// binary (e.g. `gofmt` with no file argument, or a command whose operand is the trailing
// "{path}"), content is piped in via stdin.
func execCommand(ctx context.Context, args []string, content string) (stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var b strings.Builder
	cmd.Stdout = &b
	cmd.Stderr = &b
	if len(args) == 1 { // the binary with no operands — pipe content in.
		cmd.Stdin = strings.NewReader(content)
	} else if len(args) > 1 && args[len(args)-1] == "{path}" { // trailing {path}: stdin in.
		cmd.Stdin = strings.NewReader(content)
		args = args[:len(args)-1] // drop the placeholder now consumed as stdin.
	}
	err = cmd.Run()
	return strings.TrimLeft(b.String(), "\n"), b.String(), err
}

// formatError renders a command failure for the model, including stdout and stderr.
func formatError(args []string, stdout, stderr string, err error) error {
	msg := strings.TrimSpace(stdout + stderr)
	if msg == "" {
		return err // nothing to add.
	}
	return errors.New("formatter " + strings.Join(args, " ") + " failed:\n" + msg)
}

// trimLeadingNewline drops a single leading newline from command output, which formatters
// frequently emit for readability.
func trimLeadingNewline(s string) string {
	if strings.HasPrefix(s, "\n") {
		return s[1:]
	}
	return s
}
