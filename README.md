# yolo

A provider-neutral coding agent harness in Go. Works the same against a local
OpenAI-compatible server (oMLX, LM Studio, llama.cpp, Ollama) and Claude.

Built on [charm.land/fantasy](https://github.com/charmbracelet/fantasy).

## Config

`~/.config/yolo/yolo.json`, overlaid by `./yolo.json`. See `yolo.example.json`.

- `provider.<id>.type`: `openai-compat` or `anthropic`
- `options.apiKey`: a literal, or `env:NAME` to read `$NAME`
- `options.baseURL`: required for `openai-compat`; optional for `anthropic` (proxies, gateways)
- `model`: default `provider/model`

## Usage

Run `yolo` with no prompt in a terminal for the interactive UI. Give it a
prompt for a one-shot run that streams to stdout.

```
yolo                              # interactive UI
yolo "summarize go.mod"
yolo -model claude/claude-sonnet-5-5 "summarize go.mod"
yolo -model omlx/x -models        # list models the omlx server offers
yolo --continue "now add a test"  # continue the latest session in this directory
yolo --resume ab12cd34 "..."      # resume a specific session
yolo --sessions                   # list recent sessions
yolo -yes "run the tests and fix failures"   # skip approval prompts
```

## Tools

`read_file`, `list_dir`, `glob`, `grep` run freely. `write_file`, `edit_file` and `bash`
ask first (`y`, `n`, or `a` to allow that tool for the session); `-yes` skips
the prompts. File tools stay inside the directory yolo was started in plus any
`workspace.roots` from config (absolute paths or `~/...`). `glob` and `grep`
take an optional `path`, skip `.git` and `node_modules`, and honor
`.gitignore` files found while walking down. `bash` is not confined.

`write_file` refuses to overwrite an existing, non-empty file the model has not
read (or edited, or written itself) in this process, even with `-yes`; it tells
the model to read the file first and then decide or ask.

## Sessions

Every run is saved to SQLite at `$XDG_DATA_HOME/yolo/yolo.db` (default
`~/.local/share/yolo/yolo.db`). Messages are stored in a provider-neutral
format, so a session can continue on a different model: `yolo --continue --model
claude/claude-sonnet-5-5 "..."`. Without `-model`, a resumed session uses its
last model. A run that fails mid-way saves nothing.

## Interactive UI

`enter` sends, `alt+enter` adds a line, `esc` cancels a running turn (nothing
from a cancelled turn is saved), `pgup`/`pgdn` scroll, `ctrl+t` (or `/tools`)
shows or hides each tool call, `ctrl+c` quits. Write
and shell approvals appear in the status line: `y`, `n`, or `a` for always.

Tool calls are collapsed to `+ N tools` (`⋮` while running) and answers are
rendered as markdown. The status bar shows a working indicator with
`esc interrupt`, and the context size (`64.3K`, plus a percentage when the
model has `contextTokens` set in the config).

Slash commands: `/model` opens a selector (type to filter, arrows, enter; the
current model is marked; `/model omlx` limits it to one provider;
`/model provider/model` sets directly), `/sessions`, `/resume <id>`, `/new`, `/quit`.

## Small local models

- **Tool-call repair:** broken or double-encoded JSON arguments, near-miss tool
  names (`readFile`, `shell`, `cat`) and parameter names (`file_path`, `cmd`),
  and numbers sent as strings are fixed before the tool runs. Anything it
  cannot fix goes back to the model as an error so it can retry.
- **Step limit:** a turn stops after 50 tool rounds (a model stuck in a loop)
  and says so.
- **Per-model hints** in `provider.<id>.models.<model id>`:

```json
"models": { "org/qwen3-coder": { "contextTokens": 32768, "toolOutputBytes": 8000, "maxSteps": 20 } }
```

  `contextTokens` drops the oldest turns from what is sent (stored history is
  untouched) and tells you when it did. `toolOutputBytes` caps each tool result.

## Releases and updating

Pushing a `v*` tag runs GoReleaser (`.github/workflows/release.yml`) and
publishes `yolo_<version>_<os>_<arch>.tar.gz` for linux and darwin, amd64 and
arm64, with `checksums.txt`. `yolo update` (alias `upgrade`) downloads the
latest release for your platform through the authenticated `gh` CLI, so it
works with a private repo, and swaps the binary in place. Release builds check
for a newer version at most once a day and print a one-line notice. `yolo
version` prints the version. Source builds report `dev` and stay quiet; use
`make install-src` for those.

To cut a release: `git tag v0.1.0 && git push origin v0.1.0`.

## Standing instructions

Like Claude Code and opencode, yolo reads `AGENTS.md` and `CLAUDE.md` and
puts them in the system prompt. Files are read on every turn, in this order,
with later (more specific) files winning:

1. `~/.config/yolo/AGENTS.md`, `~/.claude/CLAUDE.md`, `~/.config/opencode/AGENTS.md`
2. each parent of the working directory below your home directory, outermost first
3. the working directory itself

In a directory, `AGENTS.md` is used if present, otherwise `CLAUDE.md`. The same
file reached by symlink, or identical content, is loaded once. Each file is
capped at 32 KB. Loading is silent. `@file` imports
inside these files are not followed yet.
