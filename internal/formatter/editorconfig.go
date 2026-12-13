package formatter

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// parseEditorConfig parses an `.editorconfig` document into its tool sections, matching on
// file-name glob (the section header) rather than content.

type editorConfig struct {
	tools []tool // in document order; first whose glob matches the file wins.
}

type tool struct {
	Glob     string    // section header, e.g. "*.go"; "" matches everything.
	Match    []matcher // final_newline / trim_trailing_whitespace; a nil field means "any".
	Indent   string    // "space", "tab" or unset ("").
	TabWidth int       // indent_size / tab_size in spaces; drives toSpaces.
}

type matcher struct {
	TrailingSpace *bool // nil: any; true: strip trailing whitespace from each line.
	LastNL        *bool // nil: any; true: exactly one trailing newline; false: no trailing newline.
}

// parseEditorConfig splits a document into tool sections. It collects properties under each
// `[...]` header, recording the first header's glob per section.
func parseEditorConfig(content string) editorConfig {
	var cfg editorConfig
	var cur *tool
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if section, ok := sectionName(line); ok && strings.TrimSpace(section) != "" {
			// A new tool section: close the previous one, then start collecting its props.
			if strings.Contains(section, "tools") {
				if cur != nil {
					cfg.tools = append(cfg.tools, *cur)
				}
				cur = &tool{}
				continue // a bare section has no file glob; it applies to everything.
			}
			if cur == nil {
				cur = &tool{}
			}
			// record this section's file glob (e.g. "*.go" on the first [..] header).
			if cur.Glob == "" {
				cur.Glob = section
			}
			continue
		}
		if cur != nil { // a property line under the current section.
			key, value := part(line)
			switch key {
			case "final_newline":
				if b, ok := parseBool(value); ok {
					cur.Match = append(cur.Match, matcher{LastNL: &b})
				}
			case "trim_trailing_whitespace":
				if b, ok := parseBool(value); ok {
					cur.Match = append(cur.Match, matcher{TrailingSpace: &b})
				}
			case "indent_style":
				cur.Indent = value
			case "indent_size":
				if n, err := strconv.Atoi(value); err == nil {
					cur.TabWidth = n
				}
			case "tab_size":
				if n, err := strconv.Atoi(value); err == nil {
					cur.TabWidth = n
				}
			}
		}
	}
	if cur != nil { // close the final section.
		cfg.tools = append(cfg.tools, *cur)
	}
	return cfg
}

// sectionName extracts the bracketed matchers from a line like "[*.go]" or
// "*.{rs, go}". ok is false when the line is not a section header.
func sectionName(line string) (string, bool) {
	if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
		return line[1 : len(line)-1], true
	}
	return "", false
}

// part splits "key = value" on the first `=`.
func part(s string) (string, string) {
	if i := strings.IndexByte(s, '='); i >= 0 {
		return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:])
	}
	return s, ""
}

// parseBool accepts true/false/y/n/yes/no/on/off (case-insensitive).
func parseBool(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "y", "on":
		return true, true
	case "false", "no", "n", "off":
		return false, true
	default:
		return false, false
	}
}

// locateEditorConfig walks path's directory and every ancestor looking for an `.editorconfig`,
// returning the nearest one. ok is false when none was found.
func locateEditorConfig(path string) (cfg editorConfig, ok bool) {
	dir := filepath.Dir(path)
	for {
		candidate := filepath.Join(dir, ".editorconfig")
		if data, err := os.ReadFile(candidate); err == nil {
			return parseEditorConfig(string(data)), true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return editorConfig{}, false
}

// matching returns the first tool in cfg whose glob matches path's base name, and ok true
// when one matched. Tools are considered in document order; within a tool the first
// matcher that fails ends the search.

func (cfg editorConfig) matching(path string) (*tool, bool) {
	name := filepath.Base(path)
	for i := range cfg.tools {
		t := &cfg.tools[i]
		if !matchGlob(t.Glob, name) { // skip sections whose glob does not hit this file.
			continue
		}
		return t, true
	}
	return nil, false
}

// matchGlob matches a simple editorconfig glob against name. It handles "star" patterns
// (*.go, *.{rs,go}), single-extension globs (*.json) and literal section names (e.g.
// ".editorconfig"). Brace expansion is not supported, matching editorconfig's own spec.
func matchGlob(glob, name string) bool {
	switch glob {
	case "":
		return true // a bare section matches everything.
	}
	if strings.Contains(glob, "*") {
		ok, _ := filepath.Match(glob, name) // "*.go", "*.json" etc.
		return ok
	}
	if strings.Contains(glob, "{") { // *.{rs,go}, *.rs — fall back to Match's brace support.
		ok, _ := filepath.Match(glob, name)
		return ok
	}
	return glob == name // a literal section name matches only that file.
}
