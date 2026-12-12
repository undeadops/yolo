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
)

const maxResults = 200

type globInput struct {
	Pattern string `json:"pattern" description:"Glob such as *.go or internal/**/*.go."`
}

func (w *Workspace) glob(_ context.Context, in globInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	var matches []string
	err := w.walk(func(rel, _ string) error {
		if matchGlob(in.Pattern, rel) {
			matches = append(matches, rel)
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
}

func (w *Workspace) grep(_ context.Context, in grepInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	re, err := regexp.Compile(in.Pattern)
	if err != nil {
		return fantasy.NewTextErrorResponse("bad pattern: " + err.Error()), nil
	}
	var hits []string
	err = w.walk(func(rel, abs string) error {
		if in.Glob != "" && !matchGlob(in.Glob, rel) {
			return nil
		}
		hits = append(hits, grepFile(re, rel, abs)...)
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
	return fantasy.NewTextResponse(truncate(strings.Join(hits, "\n"))), nil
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

// walk visits regular files under Root, skipping .git, calling fn with the
// slash-separated relative path and the absolute path.
func (w *Workspace) walk(fn func(rel, abs string) error) error {
	return filepath.WalkDir(w.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(w.Root, path)
		if err != nil {
			return nil
		}
		return fn(filepath.ToSlash(rel), path)
	})
}
