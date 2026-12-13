// Package skills finds Agent Skills: folders holding a SKILL.md with a name and
// description in YAML frontmatter, followed by instructions. Only the names and
// descriptions go into the system prompt; the full text is loaded on demand,
// which keeps the cost small for models with little context.
package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/goccy/go-yaml"
)

const (
	maxBodyBytes     = 32 * 1024
	maxDescription   = 300
	maxListedBytes   = 8 * 1024
	maxBundledListed = 40
)

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// Skill is one skill found on disk.
type Skill struct {
	Name        string
	Description string
	Dir         string // the skill's folder
	Path        string // its SKILL.md
	// ModelHidden keeps the skill out of the model's list; only the user can
	// start it, with /name. UserHidden does the reverse.
	ModelHidden bool
	UserHidden  bool
}

type frontmatter struct {
	Name                   string `yaml:"name"`
	Description            string `yaml:"description"`
	DisableModelInvocation bool   `yaml:"disable-model-invocation"`
	UserInvocable          *bool  `yaml:"user-invocable"`
}

// Options say where else to look and what to leave out.
type Options struct {
	Paths    []string // extra folders that hold skill folders
	Disabled []string // skill names to ignore
}

// projectDirs hold skills in a project folder; globalDirs sit under home.
var (
	projectDirs = []string{".yolo/skills", ".claude/skills", ".agents/skills"}
	globalDirs  = []string{".config/yolo/skills", ".claude/skills", ".agents/skills", ".config/opencode/skills"}
)

// Load finds skills for a working directory. Global skills come first, then
// the project folders from the outermost parent below home down to cwd, then
// any configured paths; a later skill replaces an earlier one with the same
// name, so the most specific wins. Skills reached twice through symlinks load once.
func Load(cwd, home string, opt Options) []Skill {
	var roots []string
	if home != "" {
		for _, d := range globalDirs {
			roots = append(roots, filepath.Join(home, d))
		}
	}
	for _, dir := range searchDirs(cwd, home) {
		for _, d := range projectDirs {
			roots = append(roots, filepath.Join(dir, d))
		}
	}
	for _, p := range opt.Paths {
		roots = append(roots, expand(p, home, cwd))
	}

	disabled := map[string]bool{}
	for _, n := range opt.Disabled {
		disabled[n] = true
	}
	byName := map[string]Skill{}
	seenFile := map[string]bool{}
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			skillPath := filepath.Join(root, e.Name(), "SKILL.md")
			real, err := filepath.EvalSymlinks(skillPath)
			if err != nil {
				continue
			}
			s, ok := parse(skillPath, e.Name())
			if !ok || disabled[s.Name] {
				continue
			}
			if seenFile[real] {
				continue
			}
			seenFile[real] = true
			byName[s.Name] = s
		}
	}
	out := make([]Skill, 0, len(byName))
	for _, s := range byName {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func expand(p, home, cwd string) string {
	switch {
	case p == "~":
		return home
	case strings.HasPrefix(p, "~/"):
		return filepath.Join(home, p[2:])
	case !filepath.IsAbs(p):
		return filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}

// searchDirs lists cwd and its parents up to, not including, home, outermost first.
func searchDirs(cwd, home string) []string {
	cwd = filepath.Clean(cwd)
	dirs := []string{cwd}
	rel, err := filepath.Rel(home, cwd)
	if home == "" || err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return dirs
	}
	for dir := filepath.Dir(cwd); dir != filepath.Clean(home) && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		dirs = append([]string{dir}, dirs...)
	}
	return dirs
}

// parse reads a SKILL.md header. A skill needs a description; the name
// defaults to the folder's name.
func parse(path, folder string) (Skill, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Skill{}, false
	}
	fm, _, ok := split(string(data))
	if !ok {
		return Skill{}, false
	}
	var h frontmatter
	if yaml.Unmarshal([]byte(fm), &h) != nil {
		return Skill{}, false
	}
	name := strings.TrimSpace(h.Name)
	if name == "" {
		name = folder
	}
	desc := strings.Join(strings.Fields(h.Description), " ")
	if !validName.MatchString(name) || desc == "" {
		return Skill{}, false
	}
	s := Skill{Name: name, Description: desc, Dir: filepath.Dir(path), Path: path, ModelHidden: h.DisableModelInvocation}
	if h.UserInvocable != nil && !*h.UserInvocable {
		s.UserHidden = true
	}
	return s, true
}

// split separates the YAML frontmatter from the body.
func split(text string) (front, body string, ok bool) {
	text = strings.TrimPrefix(text, "\ufeff")
	rest, found := strings.CutPrefix(text, "---")
	if !found {
		return "", "", false
	}
	rest, found = strings.CutPrefix(strings.TrimLeft(rest, " \t"), "\n")
	if !found {
		if r, f := strings.CutPrefix(rest, "\r\n"); f {
			rest = r
		} else {
			return "", "", false
		}
	}
	end := regexp.MustCompile(`(?m)^---[ \t]*\r?$`).FindStringIndex(rest)
	if end == nil {
		return "", "", false
	}
	return rest[:end[0]], strings.TrimSpace(rest[end[1]:]), true
}

// Body returns the skill's instructions without the frontmatter, capped.
func (s Skill) Body() (string, error) {
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return "", err
	}
	_, body, ok := split(string(data))
	if !ok {
		body = strings.TrimSpace(string(data))
	}
	if len(body) > maxBodyBytes {
		body = body[:maxBodyBytes] + "\n[skill truncated]"
	}
	return body, nil
}

// Bundled lists the other files in the skill's folder, relative to it.
func (s Skill) Bundled() []string {
	var files []string
	_ = filepath.WalkDir(s.Dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == s.Path {
			return nil
		}
		if len(files) >= maxBundledListed {
			return filepath.SkipAll
		}
		if rel, err := filepath.Rel(s.Dir, p); err == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	return files
}

// Render is what the model gets when it loads a skill.
func (s Skill) Render() (string, error) {
	body, err := s.Body()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Skill %q. Its files are in %s; relative paths in the instructions are relative to that folder.\n\n%s", s.Name, s.Dir, body)
	if files := s.Bundled(); len(files) > 0 {
		b.WriteString("\n\nBundled files (read them with read_file when the instructions call for them):\n")
		for _, f := range files {
			b.WriteString("- " + f + "\n")
		}
	}
	return b.String(), nil
}

// ForModel returns the skills the model may load.
func ForModel(all []Skill) []Skill {
	var out []Skill
	for _, s := range all {
		if !s.ModelHidden {
			out = append(out, s)
		}
	}
	return out
}

// ForUser returns the skills the user may start with /name.
func ForUser(all []Skill) []Skill {
	var out []Skill
	for _, s := range all {
		if !s.UserHidden {
			out = append(out, s)
		}
	}
	return out
}

// Find returns the skill with a name.
func Find(all []Skill, name string) (Skill, bool) {
	for _, s := range all {
		if s.Name == name {
			return s, true
		}
	}
	return Skill{}, false
}

// Format renders the system prompt section listing the skills, or "" for none.
// Descriptions are shortened and the list is capped so many skills stay cheap.
func Format(skills []Skill) string {
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Skills are saved instructions for particular kinds of work. When a task matches one of these, call the skill tool with its name to load the full instructions, then follow them. Load a skill only when it applies.\n\nAvailable skills:")
	for i, s := range skills {
		desc := s.Description
		if len(desc) > maxDescription {
			desc = desc[:maxDescription] + "…"
		}
		line := fmt.Sprintf("\n- %s: %s", s.Name, desc)
		if b.Len()+len(line) > maxListedBytes {
			fmt.Fprintf(&b, "\n- ... and %d more; ask the user to name one", len(skills)-i)
			break
		}
		b.WriteString(line)
	}
	return b.String()
}
