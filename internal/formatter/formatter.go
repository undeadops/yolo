// Package formatter runs formatters on a file right after yolo writes it, so
// every edit lands already formatted. It follows opencode's design
// (https://opencode.ai/docs/formatters/): a list of built-in formatters that
// each run only when their tool and project requirements are present, matched
// by the file's final extension, tried in order until one succeeds, and
// extended or overridden by the `formatter` config. EditorConfig rules are
// applied on top. Formatting is best-effort: it never fails a write.
package formatter

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/undeadops/yolo/internal/config"
)

// runTimeout bounds one formatter run. A variable so tests can shorten it.
var runTimeout = 30 * time.Second

type entry struct {
	name       string
	command    []string
	extensions []string
	env        map[string]string
	resolve    func(*probe) ([]string, bool) // built-ins only
}

// Result describes what formatting did to a file.
type Result struct {
	Formatter string // the formatter that succeeded, "" if none did
	Changed   bool   // the file's bytes changed
	Failures  []string
}

// Formatter formats files. A nil *Formatter does nothing.
type Formatter struct {
	root    string
	entries []entry
	lookup  func(string) (string, error)
	help    func(...string) (string, error)
}

// New builds a Formatter from the config, for files under root. It returns nil
// when formatters are turned off.
func New(cfg config.FormatterConfig, root string) *Formatter {
	if cfg.Off {
		return nil
	}
	f := &Formatter{root: root, lookup: exec.LookPath, help: helpOutput}
	overrides := map[string]config.FormatterEntry{}
	for _, e := range cfg.Entries {
		overrides[e.Name] = e
	}
	for _, b := range builtins {
		e := entry{name: b.name, command: b.command, extensions: b.extensions, resolve: b.resolve}
		if o, ok := overrides[b.name]; ok {
			if o.Disabled {
				continue
			}
			if o.Command != nil {
				e.command, e.resolve = o.Command, nil // a replaced command always runs
			}
			if o.Extensions != nil {
				e.extensions = o.Extensions
			}
			e.env = o.Environment
		}
		f.entries = append(f.entries, e)
	}
	builtinNames := map[string]bool{}
	for _, b := range builtins {
		builtinNames[b.name] = true
	}
	for _, o := range cfg.Entries { // custom formatters follow, in config order
		if builtinNames[o.Name] || o.Disabled || len(o.Command) == 0 || len(o.Extensions) == 0 {
			continue
		}
		f.entries = append(f.entries, entry{name: o.Name, command: o.Command, extensions: o.Extensions, env: o.Environment})
	}
	return f
}

// Format runs the matching formatters on the file at path, which must already
// be written. The first to succeed wins; one that fails is noted and the next
// is tried. Then EditorConfig rules are applied. Problems never escape: the
// file is left as it was.
func (f *Formatter) Format(ctx context.Context, path string) Result {
	if f == nil {
		return Result{}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		return Result{}
	}
	res := Result{}
	ext := filepath.Ext(path)
	p := &probe{dir: filepath.Dir(path), lookup: f.lookup, help: f.help}

	for _, e := range f.entries {
		if !contains(e.extensions, ext) {
			continue
		}
		command := e.command
		if e.resolve != nil {
			var ok bool
			if command, ok = e.resolve(p); !ok {
				continue // its tool or project requirement is missing
			}
		}
		if err := f.run(ctx, e, command, path); err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("%s: %v", e.name, err))
			continue
		}
		res.Formatter = e.name
		break
	}

	rules := rulesFor(path)
	if current, err := os.ReadFile(path); err == nil {
		if updated := rules.apply(string(current), res.Formatter == ""); updated != string(current) {
			_ = os.WriteFile(path, []byte(updated), fileMode(path))
		}
	}
	if after, err := os.ReadFile(path); err == nil {
		res.Changed = !bytes.Equal(before, after)
	}
	return res
}

func fileMode(path string) os.FileMode {
	if info, err := os.Stat(path); err == nil {
		return info.Mode().Perm()
	}
	return 0o644
}

// run executes one formatter on the file from the project root, with $FILE
// replaced by the file's absolute path.
func (f *Formatter) run(ctx context.Context, e entry, command []string, path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	argv := make([]string, len(command))
	for i, a := range command {
		argv[i] = strings.ReplaceAll(a, "$FILE", abs)
	}
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = f.root
	cmd.Env = os.Environ()
	for k, v := range e.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if line, _, _ := strings.Cut(msg, "\n"); line != "" {
			return fmt.Errorf("%w: %s", err, line)
		}
		return err
	}
	return nil
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// Note summarizes a Result for the model after a write or edit, or "" when
// formatting changed nothing worth saying.
func (r Result) Note() string {
	if !r.Changed {
		return ""
	}
	if r.Formatter == "" {
		return "formatted per .editorconfig"
	}
	return "formatted with " + r.Formatter
}

// FormatFile lets a *Formatter serve as tools.Formatter.
func (f *Formatter) FormatFile(ctx context.Context, path string) string {
	return f.Format(ctx, path).Note()
}
