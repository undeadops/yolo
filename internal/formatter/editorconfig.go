package formatter

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// editorConfigRules are the EditorConfig properties yolo applies to a file.
// Unset means the file's own choice stands.
type editorConfigRules struct {
	trimTrailing *bool // trim_trailing_whitespace
	finalNewline *bool // insert_final_newline
	indentStyle  string
	indentSize   int
}

type section struct {
	glob  string
	props map[string]string
}

// rulesFor reads the .editorconfig files from the file's directory upwards, as
// the EditorConfig specification describes: files nearer the file win, a
// `root = true` file ends the search, and within a file later sections win.
func rulesFor(path string) editorConfigRules {
	var files [][]section
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if data, err := os.ReadFile(filepath.Join(dir, ".editorconfig")); err == nil {
			secs, root := parseEditorConfig(string(data), dir, path)
			files = append(files, secs)
			if root {
				break
			}
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	merged := map[string]string{}
	for i := len(files) - 1; i >= 0; i-- { // farthest first, so nearer files override
		for _, s := range files[i] {
			for k, v := range s.props {
				merged[k] = v
			}
		}
	}
	var r editorConfigRules
	if v, ok := boolProp(merged, "trim_trailing_whitespace"); ok {
		r.trimTrailing = &v
	}
	if v, ok := boolProp(merged, "insert_final_newline"); ok {
		r.finalNewline = &v
	}
	if style := merged["indent_style"]; style == "space" || style == "tab" {
		r.indentStyle = style
		size := merged["indent_size"]
		if size == "" || size == "tab" {
			size = merged["tab_width"]
		}
		r.indentSize, _ = strconv.Atoi(size)
	}
	return r
}

func boolProp(props map[string]string, key string) (bool, bool) {
	switch props[key] {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// parseEditorConfig returns the sections of one file that match path, with
// property names and values lower-cased as the specification says, and whether
// the file declares `root = true`.
func parseEditorConfig(content, dir, path string) (matching []section, root bool) {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		rel = filepath.Base(path)
	}
	rel = filepath.ToSlash(rel)
	var cur *section
	inPreamble := true
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' && strings.HasSuffix(line, "]") {
			inPreamble = false
			glob := line[1 : len(line)-1]
			if globMatches(glob, rel) {
				matching = append(matching, section{glob: glob, props: map[string]string{}})
				cur = &matching[len(matching)-1]
			} else {
				cur = nil
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.ToLower(strings.TrimSpace(value))
		if inPreamble {
			if key == "root" && value == "true" {
				root = true
			}
			continue
		}
		if cur != nil {
			cur.props[key] = value
		}
	}
	return matching, root
}

// globMatches matches an EditorConfig section glob against a path relative to
// the .editorconfig's directory. A glob without a slash matches the file name
// at any depth; `*.{go,rs}` alternatives are expanded.
func globMatches(glob, rel string) bool {
	for _, g := range expandBraces(glob) {
		target := rel
		g = strings.TrimPrefix(g, "/")
		if !strings.Contains(g, "/") {
			target = filepath.Base(rel)
		}
		g = strings.ReplaceAll(g, "**", "*")
		if ok, _ := filepath.Match(g, target); ok {
			return true
		}
	}
	return false
}

// expandBraces turns "*.{go,rs}" into "*.go" and "*.rs".
func expandBraces(glob string) []string {
	open := strings.Index(glob, "{")
	closeIdx := strings.Index(glob, "}")
	if open < 0 || closeIdx < open {
		return []string{glob}
	}
	var out []string
	for _, alt := range strings.Split(glob[open+1:closeIdx], ",") {
		out = append(out, expandBraces(glob[:open]+alt+glob[closeIdx+1:])...)
	}
	return out
}

// apply returns content with the rules applied. Indentation is only rewritten
// when convertIndent is set, that is, when no real formatter has handled the
// file, since formatters own indentation.
func (r editorConfigRules) apply(content string, convertIndent bool) string {
	if r.trimTrailing != nil && *r.trimTrailing {
		lines := strings.Split(content, "\n")
		for i, l := range lines {
			lines[i] = strings.TrimRight(l, " \t\r")
		}
		content = strings.Join(lines, "\n")
	}
	if convertIndent && r.indentStyle != "" && r.indentSize > 0 {
		content = convertIndentation(content, r.indentStyle, r.indentSize)
	}
	if r.finalNewline != nil && content != "" {
		trimmed := strings.TrimRight(content, "\n")
		if *r.finalNewline {
			content = trimmed + "\n"
		} else {
			content = trimmed
		}
	}
	return content
}

// convertIndentation rewrites each line's leading whitespace to the wanted
// style, keeping nesting depth: every tab becomes size spaces, or each run of
// size spaces becomes a tab. Spaces that are not a whole number of levels are
// left alone.
func convertIndentation(content, style string, size int) string {
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		body := strings.TrimLeft(line, " \t")
		lead := line[:len(line)-len(body)]
		if lead == "" || body == "" {
			continue
		}
		switch style {
		case "space":
			lines[i] = strings.ReplaceAll(lead, "\t", strings.Repeat(" ", size)) + body
		case "tab":
			if !strings.Contains(lead, "\t") && len(lead)%size == 0 {
				lines[i] = strings.Repeat("\t", len(lead)/size) + body
			}
		}
	}
	return strings.Join(lines, "\n")
}
