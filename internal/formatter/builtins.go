package formatter

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// builtin is a formatter yolo knows. Like opencode's built-ins it runs only
// when its tool is installed and the project asks for it (a config file or a
// declared dependency), so a project that does not use a formatter never has
// one run on it.
type builtin struct {
	name       string
	command    []string // $FILE is replaced with the file's absolute path
	extensions []string
	// resolve returns the command to run for the file, or ok=false when the
	// formatter does not apply to this project.
	resolve func(p *probe) (command []string, ok bool)
}

// probe answers the questions requirement checks ask about a file's project.
type probe struct {
	dir    string // the file's directory
	lookup func(string) (string, error)
	help   func(command ...string) (string, error) // output of a command, for capability checks
}

func (p *probe) findUp(name string) (string, bool) {
	for dir := p.dir; ; dir = filepath.Dir(dir) {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			return path, true
		}
		if dir == filepath.Dir(dir) {
			return "", false
		}
	}
}

func (p *probe) has(tool string) bool {
	_, err := p.lookup(tool)
	return err == nil
}

// fileContains reports whether the nearest file called name mentions needle.
func (p *probe) fileContains(name, needle string) bool {
	path, ok := p.findUp(name)
	if !ok {
		return false
	}
	data, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(data), needle)
}

// nodeBin finds a JavaScript tool declared in the project's package.json: the
// project's own node_modules/.bin copy first, then one on PATH.
func (p *probe) nodeBin(pkg string) (string, bool) {
	path, ok := p.findUp("package.json")
	if !ok {
		return "", false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	var manifest struct {
		Dependencies    map[string]json.RawMessage `json:"dependencies"`
		DevDependencies map[string]json.RawMessage `json:"devDependencies"`
	}
	if json.Unmarshal(data, &manifest) != nil {
		return "", false
	}
	_, inDeps := manifest.Dependencies[pkg]
	_, inDev := manifest.DevDependencies[pkg]
	if !inDeps && !inDev {
		return "", false
	}
	local := filepath.Join(filepath.Dir(path), "node_modules", ".bin", pkg)
	if _, err := os.Stat(local); err == nil {
		return local, true
	}
	if found, err := p.lookup(pkg); err == nil {
		return found, true
	}
	return "", false
}

func onPath(command ...string) func(*probe) ([]string, bool) {
	return func(p *probe) ([]string, bool) { return command, p.has(command[0]) }
}

// withFile is onPath for a tool that also needs a config file in the project.
func withFile(file string, command ...string) func(*probe) ([]string, bool) {
	return func(p *probe) ([]string, bool) {
		if _, ok := p.findUp(file); !ok {
			return nil, false
		}
		return command, p.has(command[0])
	}
}

func node(pkg string, args ...string) func(*probe) ([]string, bool) {
	return func(p *probe) ([]string, bool) {
		bin, ok := p.nodeBin(pkg)
		if !ok {
			return nil, false
		}
		return append([]string{bin}, args...), true
	}
}

var (
	jsExts       = []string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts"}
	prettierExts = append(append([]string{}, jsExts...),
		".html", ".htm", ".css", ".scss", ".sass", ".less", ".vue", ".svelte", ".json", ".jsonc",
		".yaml", ".yml", ".toml", ".xml", ".md", ".mdx", ".graphql", ".gql")
	cExts    = []string{".c", ".cc", ".cpp", ".cxx", ".c++", ".h", ".hh", ".hpp", ".hxx", ".h++", ".ino", ".C", ".H"}
	rubyExts = []string{".rb", ".rake", ".gemspec", ".ru"}
	pyExts   = []string{".py", ".pyi"}
)

// builtins lists the formatters in the order they are tried, as in opencode's
// formatter documentation (https://opencode.ai/docs/formatters/).
var builtins = []builtin{
	{"gofmt", []string{"gofmt", "-w", "$FILE"}, []string{".go"}, onPath("gofmt", "-w", "$FILE")},
	{"mix", []string{"mix", "format", "$FILE"}, []string{".ex", ".exs", ".eex", ".heex", ".leex", ".neex", ".sface"}, onPath("mix", "format", "$FILE")},
	{"oxfmt", []string{"oxfmt", "$FILE"}, jsExts, node("oxfmt", "$FILE")},
	{"prettier", []string{"prettier", "--write", "$FILE"}, prettierExts, node("prettier", "--write", "$FILE")},
	{"biome", []string{"biome", "check", "--write", "$FILE"}, prettierExts, resolveBiome},
	{"zig", []string{"zig", "fmt", "$FILE"}, []string{".zig", ".zon"}, onPath("zig", "fmt", "$FILE")},
	{"clang-format", []string{"clang-format", "-i", "$FILE"}, cExts, withFile(".clang-format", "clang-format", "-i", "$FILE")},
	{"ktlint", []string{"ktlint", "-F", "$FILE"}, []string{".kt", ".kts"}, onPath("ktlint", "-F", "$FILE")},
	{"ruff", []string{"ruff", "format", "$FILE"}, pyExts, resolveRuff},
	{"air", []string{"air", "format", "$FILE"}, []string{".R"}, resolveAir},
	{"uv", []string{"uv", "format", "--", "$FILE"}, pyExts, resolveUV},
	{"rubocop", []string{"rubocop", "--autocorrect", "$FILE"}, rubyExts, onPath("rubocop", "--autocorrect", "$FILE")},
	{"standardrb", []string{"standardrb", "--fix", "$FILE"}, rubyExts, onPath("standardrb", "--fix", "$FILE")},
	{"htmlbeautifier", []string{"htmlbeautifier", "$FILE"}, []string{".erb"}, onPath("htmlbeautifier", "$FILE")},
	{"dart", []string{"dart", "format", "$FILE"}, []string{".dart"}, onPath("dart", "format", "$FILE")},
	{"ocamlformat", []string{"ocamlformat", "-i", "$FILE"}, []string{".ml", ".mli"}, withFile(".ocamlformat", "ocamlformat", "-i", "$FILE")},
	{"terraform", []string{"terraform", "fmt", "$FILE"}, []string{".tf", ".tfvars"}, onPath("terraform", "fmt", "$FILE")},
	{"latexindent", []string{"latexindent", "-w", "-s", "$FILE"}, []string{".tex"}, onPath("latexindent", "-w", "-s", "$FILE")},
	{"gleam", []string{"gleam", "format", "$FILE"}, []string{".gleam"}, onPath("gleam", "format", "$FILE")},
	{"shfmt", []string{"shfmt", "-w", "$FILE"}, []string{".sh", ".bash"}, onPath("shfmt", "-w", "$FILE")},
	{"nixfmt", []string{"nixfmt", "$FILE"}, []string{".nix"}, onPath("nixfmt", "$FILE")},
	{"rustfmt", []string{"rustfmt", "$FILE"}, []string{".rs"}, onPath("rustfmt", "$FILE")},
	{"pint", []string{"./vendor/bin/pint", "$FILE"}, []string{".php"}, resolvePint},
	{"ormolu", []string{"ormolu", "-i", "$FILE"}, []string{".hs"}, onPath("ormolu", "-i", "$FILE")},
	{"cljfmt", []string{"cljfmt", "fix", "--quiet", "$FILE"}, []string{".clj", ".cljs", ".cljc", ".edn"}, onPath("cljfmt", "fix", "--quiet", "$FILE")},
	{"dfmt", []string{"dfmt", "-i", "$FILE"}, []string{".d"}, onPath("dfmt", "-i", "$FILE")},
}

// biome needs biome.json(c) and the tool, from node_modules or PATH.
func resolveBiome(p *probe) ([]string, bool) {
	if _, ok := p.findUp("biome.json"); !ok {
		if _, ok := p.findUp("biome.jsonc"); !ok {
			return nil, false
		}
	}
	args := []string{"check", "--write", "$FILE"}
	if path, ok := p.findUp("package.json"); ok {
		local := filepath.Join(filepath.Dir(path), "node_modules", ".bin", "biome")
		if _, err := os.Stat(local); err == nil {
			return append([]string{local}, args...), true
		}
	}
	if p.has("biome") {
		return append([]string{"biome"}, args...), true
	}
	return nil, false
}

// ruff needs the tool and the project to use it: a ruff config, or ruff named
// in pyproject.toml or a requirements file.
func resolveRuff(p *probe) ([]string, bool) {
	if !p.has("ruff") {
		return nil, false
	}
	used := false
	for _, f := range []string{"ruff.toml", ".ruff.toml"} {
		if _, ok := p.findUp(f); ok {
			used = true
		}
	}
	used = used || p.fileContains("pyproject.toml", "ruff") || p.fileContains("requirements.txt", "ruff") || p.fileContains("Pipfile", "ruff")
	return []string{"ruff", "format", "$FILE"}, used
}

// air is the R formatter; another tool may share the name, so ask it.
func resolveAir(p *probe) ([]string, bool) {
	if !p.has("air") {
		return nil, false
	}
	out, err := p.help("air", "--help")
	return []string{"air", "format", "$FILE"}, err == nil && strings.Contains(strings.ToLower(out), "formatter")
}

// uv needs a version that can format.
func resolveUV(p *probe) ([]string, bool) {
	if !p.has("uv") {
		return nil, false
	}
	_, err := p.help("uv", "format", "--help")
	return []string{"uv", "format", "--", "$FILE"}, err == nil
}

// pint needs laravel/pint in composer.json and the project's own binary.
func resolvePint(p *probe) ([]string, bool) {
	composer, ok := p.findUp("composer.json")
	if !ok || !p.fileContains("composer.json", "laravel/pint") {
		return nil, false
	}
	bin := filepath.Join(filepath.Dir(composer), "vendor", "bin", "pint")
	if _, err := os.Stat(bin); err != nil {
		return nil, false
	}
	return []string{bin, "$FILE"}, true
}

// helpOutput runs a command briefly and returns what it printed.
func helpOutput(command ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, command[0], command[1:]...).CombinedOutput()
	return string(out), err
}
