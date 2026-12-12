package tools

import (
	"bufio"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"charm.land/fantasy"
	ignore "github.com/sabhiram/go-gitignore"
)

const maxResults = 200

type globInput struct {
	Pattern string `json:"pattern" description:"Glob such as *.go or internal/**/*.go."`
	Path    string `json:"path,omitempty" description:"Directory to search. Defaults to the workspace root."`
}

func (w *Workspace) glob(_ context.Context, in globInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	var matches []string
	err := w.walk(in.Path, func(rel, abs string) error {
		if matchGlob(in.Pattern, rel) {
			matches = append(matches, w.display(abs))
		}
		if len(matches) >= maxResults {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	if len(matches) == 0 {
		return fantasy.NewTextResponse("no matches"), nil
	}
	return fantasy.NewTextResponse(strings.Join(matches, "\n")), nil
}

// matchGlob supports "**" as "any number of directories". A pattern with no
// slash matches against the file's base name.
func matchGlob(pattern, rel string) bool {
	if !strings.Contains(pattern, "/") {
		ok, _ := filepath.Match(pattern, filepath.Base(rel))
		return ok
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(rel, "/"))
}

func matchSegments(pat, parts []string) bool {
	if len(pat) == 0 {
		return len(parts) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(parts); i++ {
			if matchSegments(pat[1:], parts[i:]) {
				return true
			}
		}
		return false
	}
	if len(parts) == 0 {
		return false
	}
	if ok, _ := filepath.Match(pat[0], parts[0]); !ok {
		return false
	}
	return matchSegments(pat[1:], parts[1:])
}

type grepInput struct {
	Pattern string `json:"pattern" description:"Regular expression to search for."`
	Glob    string `json:"glob,omitempty" description:"Only search files matching this glob."`
	Path    string `json:"path,omitempty" description:"Directory to search. Defaults to the workspace root."`
}

func (w *Workspace) grep(_ context.Context, in grepInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	re, err := regexp.Compile(in.Pattern)
	if err != nil {
		return fantasy.NewTextErrorResponse("bad pattern: " + err.Error()), nil
	}
	var hits []string
	err = w.walk(in.Path, func(rel, abs string) error {
		if in.Glob != "" && !matchGlob(in.Glob, rel) {
			return nil
		}
		hits = append(hits, grepFile(re, w.display(abs), abs)...)
		if len(hits) >= maxResults {
			hits = hits[:maxResults]
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	if len(hits) == 0 {
		return fantasy.NewTextResponse("no matches"), nil
	}
	return fantasy.NewTextResponse(w.Truncate(strings.Join(hits, "\n"))), nil
}

func grepFile(re *regexp.Regexp, rel, abs string) []string {
	f, err := os.Open(abs)
	if err != nil {
		return nil
	}
	defer f.Close()
	var hits []string
	scanner := bufio.NewScanner(f)
	for n := 1; scanner.Scan(); n++ {
		if re.MatchString(scanner.Text()) {
			hits = append(hits, fmt.Sprintf("%s:%d:%s", rel, n, scanner.Text()))
		}
	}
	return hits
}

// alwaysSkip lists directories never worth searching, ignore files or not.
var alwaysSkip = map[string]bool{".git": true, "node_modules": true}

type ignoreLevel struct {
	dir     string
	matcher *ignore.GitIgnore
}

// walk visits regular files under base (default Root), honoring .gitignore
// files found on the way down. fn gets the slash-separated path relative to
// base and the absolute path.
func (w *Workspace) walk(base string, fn func(rel, abs string) error) error {
	start := w.Root
	if base != "" {
		var err error
		if start, err = w.resolve(base); err != nil {
			return err
		}
	}
	var levels []ignoreLevel
	return filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		for len(levels) > 0 && !within(levels[len(levels)-1].dir, path) {
			levels = levels[:len(levels)-1]
		}
		if d.IsDir() {
			if alwaysSkip[d.Name()] || isIgnored(levels, path, true) {
				return fs.SkipDir
			}
			if gi, err := ignore.CompileIgnoreFile(filepath.Join(path, ".gitignore")); err == nil {
				levels = append(levels, ignoreLevel{dir: path, matcher: gi})
			}
			return nil
		}
		if isIgnored(levels, path, false) {
			return nil
		}
		rel, err := filepath.Rel(start, path)
		if err != nil {
			return nil
		}
		return fn(filepath.ToSlash(rel), path)
	})
}

func isIgnored(levels []ignoreLevel, path string, isDir bool) bool {
	for _, l := range levels {
		rel, err := filepath.Rel(l.dir, path)
		if err != nil || rel == "." {
			continue
		}
		rel = filepath.ToSlash(rel)
		if isDir {
			rel += "/"
		}
		if l.matcher.MatchesPath(rel) {
			return true
		}
	}
	return false
}
