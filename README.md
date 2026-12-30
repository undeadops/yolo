# yolo

A provider-neutral coding agent harness in Go. Works the same against a local
OpenAI-compatible server (oMLX, LM Studio, llama.cpp, Ollama) and Claude.

Built on [charm.land/fantasy](https://github.com/charmbracelet/fantasy).

## Quick start (local oMLX)

Install and start [oMLX](https://omlx.ai) (or any OpenAI-compatible
server) on your machine, then install yolo from the
[releases page](https://github.com/undeadops/yolo/releases) and write
`~/.config/yolo/yolo.json`:

```json
{
  "provider": {
    "omlx": {
      "type": "openai-compat",
      "options": { "baseURL": "http://localhost:8000/v1" }
    }
  },
  "model": "omlx/your-model-id"
}
```

A local server needs no API key, so leave `apiKey` out. List the model ids it
serves with `yolo -model omlx/x -models`, put one in `model`, and run `yolo`.
Add `"apiKey": "env:OMLX_API_KEY"` only if you started the server with a key.

## Config

`~/.config/yolo/yolo.json`, overlaid by `./yolo.json`. See `yolo.example.json`.

- `provider.<id>.type`: `openai-compat` or `anthropic`
- `options.apiKey`: a literal, or `env:NAME` to read `$NAME`; optional for local servers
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

`ask_user` lets the model put a question to you when it needs a decision or
information only you have. In the UI it opens a selector (arrows or a number
pick an option, "Type my own answer" or a question without options opens the
prompt box, `esc` skips); in a one-shot run on a terminal it prompts with
numbered options. With piped input there is nobody to ask, so the tool is not
offered. The question and your answer stay in the transcript.

`write_file` refuses to overwrite an existing, non-empty file the model has not
read (or edited, or written itself) in this process, even with `-yes`; it tells
the model to read the file first and then decide or ask.

## Formatters

Every file `write_file` and `edit_file` produce goes through a formatter right
after it is written, so edits land already formatted. This follows
[opencode's formatters](https://opencode.ai/docs/formatters/), except that they
are **on by default** here (they only ever run when a formatter applies).

- **Built-ins**, tried in this order, each only when its tool is installed and
  the project asks for it: `gofmt`, `mix`, `oxfmt`, `prettier`, `biome`, `zig`,
  `clang-format`, `ktlint`, `ruff`, `air`, `uv`, `rubocop`, `standardrb`,
  `htmlbeautifier`, `dart`, `ocamlformat`, `terraform`, `latexindent`, `gleam`,
  `shfmt`, `nixfmt`, `rustfmt`, `pint`, `ormolu`, `cljfmt`, `dfmt`. Project
  requirements: `prettier` and `oxfmt` need the dependency in `package.json`
  (the project's `node_modules/.bin` copy is used first), `biome` needs
  `biome.json(c)`, `clang-format` a `.clang-format`, `ocamlformat` an
  `.ocamlformat`, `ruff` a ruff config or mention in `pyproject.toml` /
  requirements, `uv` a version that can format, `air` the R formatter, `pint`
  `laravel/pint` in `composer.json`. The extensions each handles are those in
  opencode's table.
- **Selection:** the file's final extension, case-sensitively (`.part.md` is not
  a match for `notes.part.md`). Matching formatters are tried in order and the
  first that succeeds wins; one that fails is skipped. A failure never fails the
  write or the edit.
- **The model is told:** when formatting changed the file, the tool result says
  so (`wrote a.go (formatted with gofmt; read the file again before editing it
  further)`), since the bytes on disk are no longer exactly what it wrote.
- **EditorConfig:** the `.editorconfig` files from the file's directory upwards
  (nearer files win, `root = true` stops the search) apply
  `trim_trailing_whitespace` and `insert_final_newline` after any formatter, and
  `indent_style` / `indent_size` conversion only when no formatter handled the
  file.

Configure it under `formatter` in the config, in the same shape as opencode:

```json
{
  "formatter": {
    "prettier": { "disabled": true },
    "deno-markdown": { "command": ["deno", "fmt", "$FILE"], "extensions": [".md"] },
    "gofmt": { "environment": { "GOFLAGS": "-mod=mod" } }
  }
}
```

`"formatter": false` turns it all off and `true` resets to the built-ins. An
entry named after a built-in overrides its `command`, `extensions` or
`environment` (or `disabled`); a new name needs both `command` and `extensions`.
Commands are argument arrays, not shell strings; `$FILE` is the file's absolute
path and the command runs from the working directory, with a 30 second limit.
Custom formatters run after the built-ins, in the order written. A project's
`yolo.json` adds to your user config. `--no-format` skips formatting for one run, and `--no-lsp` skips language-server error reports.

## Skills

A skill is a folder with a `SKILL.md`: YAML frontmatter with a `name` and a
`description`, then the instructions. yolo reads the same format and folders as
Claude Code and opencode, so existing skills work as they are.

```
.yolo/skills/release-notes/SKILL.md
.yolo/skills/release-notes/scripts/stamp.sh   (optional bundled files)
```

```markdown
---
name: release-notes
description: Write release notes in the team format. Use when asked for a changelog.
---
Start with "RELEASE <version>", then run scripts/stamp.sh ...
```

**Where yolo looks** (the most specific wins when names clash): `~/.config/yolo/skills`,
`~/.claude/skills`, `~/.agents/skills`, `~/.config/opencode/skills`, then
`.yolo/skills`, `.claude/skills` and `.agents/skills` in each folder from your
home down to the working directory, then any `skills.paths` from the config.

**Cheap for small models.** Only each skill's name and description go into the
system prompt (descriptions are cut at 300 characters, the list at 8 KB). The
model calls the `skill` tool to load the full text when a task matches, and that
result lists the skill's bundled files, which `read_file` can open even though
they sit outside the project (read only). You can also start a skill yourself:
`/release-notes the 2.0 fixes`. `/skills` lists them.

Frontmatter switches: `disable-model-invocation: true` hides a skill from the
model (only you can start it), and `user-invocable: false` hides it from `/`.

```json
{"skills": {"paths": ["~/team-skills"], "disabled": ["noisy-skill"]}}
```

`"skills": false` turns them all off. A skill run through a script still goes
through the normal bash approval.

## Language servers

After each `write_file` or `edit_file` (and after the formatter), yolo asks the
project's language server about the file and appends any **errors** to the tool
result, so the model fixes type and compile errors in the same turn instead of
finding them later. Warnings and hints are left out to save context, and at most
10 errors are listed.

Built in, used when the program is on your `PATH` and a project marker is found
between the file and the workspace root:

| server | program | files | project marker |
|---|---|---|---|
| `gopls` | `gopls` | `.go` | `go.work`, `go.mod` |
| `typescript` | `typescript-language-server --stdio` | `.ts .tsx .js .jsx .mjs .cjs .mts .cts` | `tsconfig.json`, `jsconfig.json`, `package.json` |
| `pyright` | `pyright-langserver --stdio` | `.py .pyi` | `pyrightconfig.json`, `pyproject.toml`, `setup.py`, `setup.cfg`, `requirements.txt` |
| `rust-analyzer` | `rust-analyzer` | `.rs` | `Cargo.toml` |

Servers start on the first matching edit and stay up until yolo exits. If a
server is missing, slow (6 seconds per edit) or crashes, the edit goes through
with no report. Turn it all off with `--no-lsp` or `"lsp": false`; change or add
servers in the config:

```json
{
  "lsp": {
    "gopls": {"disabled": true},
    "pyright": {"command": ["basedpyright-langserver", "--stdio"]},
    "zls": {"command": ["zls"], "extensions": [".zig"], "rootMarkers": ["build.zig"]}
  }
}
```

## Sessions

Every run is saved to SQLite at `$XDG_DATA_HOME/yolo/yolo.db` (default
`~/.local/share/yolo/yolo.db`). Messages are stored in a provider-neutral
format, so a session can continue on a different model: `yolo --continue --model
claude/claude-sonnet-5-5 "..."`. Without `-model`, a resumed session uses its
last model. A run that fails mid-way saves nothing.

### Undo

`/undo` reverts the file changes of the latest turn, and again for the turn
before it. `/redo` brings back what you undid. Only changes made by `write_file`
and `edit_file` (and sub-agents) are tracked; whatever `bash` did is not, and the
reply says so when the turn ran shell commands. The copies live beside the
database (`undo/<session>/`), not in git, so it works in any folder and survives
`--continue`. If a file changed since the turn wrote it (you edited it, or a
shell command did), nothing is touched and the files are listed; `/undo force`
goes ahead anyway. The next message you send tells the model what was reverted,
so it re-reads those files. New work after an undo discards the redo.

## Interactive UI

`enter` sends, `alt+enter` adds a line, `esc` cancels a running turn (nothing
from a cancelled turn is saved), `ctrl+t` (or `/tools`) shows or hides each tool
call, `ctrl+c` quits.

**Scrolling back:** `pgup`/`pgdn` (`fn+↑`/`fn+↓` on a Mac laptop), `shift+↑` and
`shift+↓` for three lines, `ctrl+home` for the top and `ctrl+end` for the
latest. The status line says `scrolled up` while you are above the newest
output, and new output does not pull you down. The mouse wheel scrolls too.

**Mouse:** yolo captures the mouse. Drag over the transcript to select and copy
it, double-click for a word, triple-click for a line; the text goes to the
clipboard when you let go (through the terminal and the system clipboard tool).
Click a link to open it in your browser. Hold shift (option in some terminals)
for the terminal's own selection.

**Slash commands:** type `/` and a list of commands (and your skills) opens
just above the input box, filtering as you type, so the box keeps showing what
you typed. `↑`/`↓` choose, `enter` runs the command (or fills in its name when it
needs an argument, such as `/image`), `tab` fills in the name so you can add
arguments, `esc` closes the list. `/help` lists every command. The list stays
closed while a turn is running.

**Typing while it works:** `enter` while a turn is running queues the message
above the input (`queued ...`). It reaches the model at the next step boundary
of the running turn, right after the current tool results, so you can change
course without waiting for the end; it then appears in the transcript where the
model got it, and is saved in that place. If the turn ends first, the queued
messages are sent together as the next message. If you cancel (`esc`) or the
turn fails, they go back into the prompt box instead of being lost. Commands
(`/...`) and messages with images wait in the box until yolo is idle. Write
and shell approvals appear in the status line: `y`, `n`, or `a` for always.

**Input history:** `up` at the top of the prompt box recalls your previous
inputs (slash commands too), `down` steps forward again and ends back at what
you were typing. In a multi-line input the arrows move the cursor first and
recall only from the top or bottom row. It keeps the last 25 inputs of the
session; `"historySize": 50` changes that and `-1` turns it off. A resumed
session (`--resume`, `/resume`) brings its earlier inputs back, since yolo
already stores them; `/new` starts empty. Large pastes come back as their
placeholder with the text intact; images are not recalled. Nothing is written to
a separate history file, so a token you pasted into one session does not end up
in a plain file or turn up in another project.

Tool calls are collapsed to `+ N tools` (`⋮` while running) and answers are
rendered as markdown. The status bar shows a working indicator with
`esc interrupt`, and the context size (`64.3K (32%)`). The window is read from
the server when it reports one (oMLX and vLLM `max_model_len`, LM Studio
`max_context_length`, OpenRouter `context_length`); `contextTokens` in the
config overrides it, and is needed for providers that report nothing, such as
Anthropic.

**Side pane:** on terminals at least 110 columns wide, a pane on the right shows
the context bar and where the tokens went (system prompt and tool schemas,
messages, tool output, pruned results), the language servers with their error
counts and the files they are unhappy about, the state of each MCP server, and
the files the tools have changed this session with their `+`/`-` counts. Click
a changed file, or run `/diff [N|path]`, to put its diff in the transcript.
`ctrl+o` or `/pane` toggles it; `"hidePane": true` in the config starts with it
off. The system + tools figure is measured from the provider's own count once
a request has been made, and marked `est.` until then.

When a conversation passes 90% of the model's window, yolo summarizes the
older turns with the same model and keeps the newest ones (about a quarter of
the window) verbatim, then tells you (`summarized N earlier messages`). The
summary is stored next to the full transcript, which stays intact for display
and `--resume`; later turns send the summary plus the recent messages. `/compact`
does it on demand, keeping only the newest turn. If the summary cannot be made
the turn still runs and the oldest turns are left out of the request instead.
The size used for the check is the provider's own count from the last request
when it reports one. Tune it in the config:
`"compaction": {"atPercent": 90, "keepPercent": 25, "disabled": false}`.

Before summarizing, yolo prunes: past 75% of the window it replaces the output of
all but the newest 5 tool results with a short stub (`pruneAtPercent`,
`keepToolResults`, `noPrune`). The mark is stored with the session, so the
request stays the same from turn to turn and prefix caches keep hitting; the
transcript keeps the full output. On Claude, if the session sat idle past the
5-minute cache lifetime, the threshold halves, since the cache is gone and
shrinking the prompt costs nothing extra.

Compaction and pruning need a known window (see above). Compaction also happens
inside a turn: when tool results push a running request past the same
threshold, yolo first stubs old tool results as above (past the prune
threshold, keeping the newest 5 whole), and only if that is not enough
summarizes everything older than the newest 25% of the window (earlier history
and this turn's early steps, but not your prompt, which stays as you wrote it). Only what is sent changes; the saved session
keeps every message, and the next turn compacts it as usual. If the summary
fails, the turn goes on without it.

Large pastes (4+ lines, or 400+ characters) collapse in the prompt box to
`[Pasted text #1 +12 lines]`. The model still receives the full text; the
transcript keeps the compact form, and long messages show shortened there.
Backspace right after a placeholder removes all of it.

On quit, yolo leaves a small dumpster fire, a tagline, and (if you said
anything) the session's title with the exact command to continue it, like
`yolo --resume d1bef415` (plus `--config` if you used one). `"quietExit": true`
in the config turns it off.

Slash commands: `/model` opens a selector (type to filter, arrows, enter; the
current model is marked; `/model omlx` limits it to one provider;
`/model provider/model` sets directly), `/sessions`, `/resume <id>`, `/new`,
`/tools`, `/compact`, `/context`, `/pane`, `/diff [N|path]`, `/consult [model] Q`, `/agents`, `/trust`, `/image PATH`, `/mcp [on|off|reload|restart|NAME]`, `/quit`.

## Small local models

- **Tool-call repair:** broken or double-encoded JSON arguments, near-miss tool
  names (`readFile`, `shell`, `cat`) and parameter names (`file_path`, `cmd`),
  and numbers sent as strings are fixed before the tool runs. Anything it
  cannot fix goes back to the model as an error so it can retry.
- **Loading indicator:** a local server may load a model on first use, which
  can take minutes. Once a request has gone unanswered for 3 seconds the status
  line counts the wait (`waiting for the model 12s`), and one-shot mode prints
  a note, then says how long the model took. oMLX servers are asked why: the note
  says whether the model is being loaded (with its size and oMLX's own load-time
  estimate) or is already loaded and the server is reading the prompt. Other
  servers get a general "may still be loading" after 10 seconds.
- **Prompt caching:** requests to Claude mark the system prompt (which covers
  the tools) and the last two messages for Anthropic's prompt cache, so each
  turn reads the earlier conversation at the cached rate instead of paying for
  it again; sub-agents on Claude do the same. For local servers that cache
  prefixes (llama.cpp, oMLX), every request starts with exactly the bytes of the
  one before it, within a turn, across turns and after a restart, so the server
  can reuse its work. A test sends the requests and compares them byte for byte.
  If your server still reprocesses everything, check its cache setting.
- **Concurrency limit:** a small local server handles requests one after
  another, so sending several at once only makes each slower (measured on oMLX:
  one request 8.7s, two together 16.4s, three 23.4s). Requests to a local
  (OpenAI-compatible) server are limited to 2 at a time, shared by your turn,
  background sub-agents and consults; the rest wait their turn, and a waiting
  turn says so (`queued: this server takes 2 requests at a time and 2 are
  running`). Change it per provider, or use `-1` for no limit; hosted providers
  are unlimited unless you set it:
  `"provider": {"omlx": {"options": {"maxConcurrent": 1}}}`.
- **Loaded-model preference:** several apps can share one oMLX server, and a
  model switch is slow (a cold load is tens of seconds). With `preferLoaded`, yolo
  asks the server (`GET {baseURL}/models/status`, no admin key needed) which model
  it already has in memory and uses that instead of the session's or config's
  default, when you have not given `-model`; the most recently used loaded model
  wins. A server without that endpoint, or a cold one, simply falls back to the
  usual chain. `-models` marks loaded models with `(loaded)`:

  `"provider": {"omlx": {"options": {"preferLoaded": true}}}`.
- **Step limit:** a turn stops after 50 tool rounds (a model stuck in a loop)
  and says so.
- **Per-model hints** in `provider.<id>.models.<model id>`:

```json
"models": { "org/qwen3-coder": { "contextTokens": 32768, "toolOutputBytes": 8000, "maxSteps": 20 } }
```

  `contextTokens` drops the oldest turns from what is sent (stored history is
  untouched) and tells you when it did. `toolOutputBytes` caps each tool result.

## herdr

Inside a [herdr](https://herdr.dev) pane (it sets `HERDR_ENV=1`), yolo reports
what it is doing so herdr can show the pane's state, notify you, and reopen the
session after a restart. Nothing happens outside herdr, and a missing or failing
herdr never slows or breaks yolo. It follows herdr's guide for agent authors:
reports go through the herdr binary named by `HERDR_BIN_PATH`, in the
background, with only the latest state sent.

- **State:** `working` while a turn, `/compact` or `/consult` runs; `blocked`
  (with a message such as `approve bash`) while an approval prompt or a model's
  question waits for you, `working` again once you answer; `idle` when it is
  ready for input.
- **Resume:** once a session exists, herdr is given the command that reopens it,
  `yolo --resume ID --model provider/model`, plus `--config` and `--yes` if you
  started with them. It follows the model you switch to. The command is only
  sent when `yolo` is on your `PATH`, and herdr 0.9.2 or later is needed to use it.
- **Release:** quitting releases the pane.

Nothing to install or configure. The implementation is written from herdr's
published protocol, not copied from another agent.

## Releases and updating

Pushing a `v*` tag runs GoReleaser (`.github/workflows/release.yml`) and
publishes `yolo_<version>_<os>_<arch>.tar.gz` for linux and darwin, amd64 and
arm64, with `checksums.txt`. `yolo update` (alias `upgrade`) downloads the
latest release for your platform over plain HTTPS, verifies it against
`checksums.txt`, and swaps the binary in place. If that fails (a private fork,
say) it falls back to the authenticated `gh` CLI. Release builds check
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

## Consulting another model

Ask a stronger model for advice without leaving your local one. Name it in the
config:

```json
"agents": { "consult": { "model": "claude/claude-opus-5-5" } }
```

- **The model decides:** it gets a `consult` tool (`question`, `context`,
  optional `include_history`) and is told to use it when stuck. The consultant
  has no tools and sees only what is sent. Its answer comes back as the tool
  result.
- **You decide:** `/consult QUESTION` (or `/consult provider/model QUESTION`)
  sends the conversation so far to that model and records its answer in the
  session, so the model you are using sees it on its next turn.
- **Privacy:** a consult that goes to a different provider than the one you are
  chatting with asks for approval first, showing the model, the question and
  about how many tokens leave, and whether the conversation is included. `y`,
  `n`, or `a` for always this session. `"trust": true` on the agent skips the
  prompt, and a consultant on the same provider as your current model does not
  ask. `/consult` is your own request, so it does not ask.

## Approvals

Writes, edits, shell commands, MCP tools, and work sent to another model ask
first. The prompt appears in its own block just above the input box, showing
what is about to happen in a readable form: the command, the path and the diff
of an edit (removed lines red, added green), or the arguments of an MCP call
with line breaks kept, cut to what fits with a `+N more lines` note.

Answer with `y` (this once), `a` (always this tool, for the session), `s`
(everything from this MCP server, for the session), or `n`. `esc` means no, and
`ctrl+c` cancels the turn.

- **Take a grant back:** `/trust` lists what is allowed, numbered. `/trust off 2`,
  `/trust off browse`, `/trust off execute` (or any name from the list) takes
  one back individually; `/trust clear` takes everything back. `/trust SERVER`
  allows a server without waiting for a prompt.
- **Exceptions:** a trusted server can keep some tools asking, which suits a
  browser: trust it, but still ask before it runs code.

  ```
  yolo mcp trust browse --ask execute
  ```

  The `ask` list applies to `trust: true`, `/trust`, and the `s` answer alike.
  An explicit `a` on one tool still allows just that tool.
- **Make it permanent:** `yolo mcp trust NAME` (with `--ask TOOL` for
  exceptions) and `yolo mcp untrust NAME` edit the config file; `/mcp reload`
  applies the change to a running session without reconnecting.

## Sub-agents

Any other entry under `agents` is a sub-agent the model can hand a task to with
the `delegate` tool. It runs in a fresh context with its own model and returns
a report, so exploring or searching many files does not fill your window.
Sub-agents run **in the background**: `delegate` returns a job id at once, so
the model can start several and keep working.

```json
"agents": {
  "explorer": { "model": "omlx/gemma-4-26B-A4B-it-MLX-5bit",
                "description": "searches and reads code and reports what it finds",
                "maxSteps": 20 },
  "builder":  { "model": "claude/claude-sonnet-5-5", "tools": "all", "prompt": "Prefer small diffs." }
}
```

- **Tools:** read-only by default (`read_file`, `list_dir`, `glob`, `grep`);
  `"tools": "all"` adds writing, editing and shell commands, which still ask you
  first, with the sub-agent's name on the prompt (`[builder] ...`). A sub-agent
  must read a file before overwriting it, independently of the main model. It
  has no `ask_user`, no `consult`, no `delegate` and no MCP tools, so it cannot
  recurse or reach you directly, and it stops after `maxSteps` (20 by default)
  with a note that it was cut off.
- **Context:** it knows nothing of the conversation. The model is told to give
  it a complete task, plus optional `context`. It gets your `AGENTS.md` /
  `CLAUDE.md` instructions and the working directory.
- **Approval:** like consults, work sent to a different provider than the one
  you are chatting with asks first (model, tools, task); `"trust": true` or the
  same provider skips it.
- **Visible:** its tool calls appear in the transcript as `explorer › grep ...`
  (collapsed with the rest), and a note says how many it made. `/agents` lists
  what is configured and which will ask.
- **Background:** the model collects reports with `await_agents` (it waits for
  them by default). If a turn ends first, the report is sent to the model as a
  message when the agent finishes: the TUI starts a turn for it, and one-shot
  mode waits and goes back to the model (up to 5 times). The status line shows
  `N background agents` while any are working. `esc` stops them (along with the
  turn), as does `/new`; interrupting a turn while it waits for one does not.
  Approvals from several agents at once queue up in the prompt above the input.
- **Not yet:** sub-agents cannot use MCP tools.

## Images

Attach images to a message when the model can see them (Claude, or a local
vision model; oMLX marks those `vlm`). Terminals can only paste text, so there
are three ways in:

- **`ctrl+v`** reads an image from the system clipboard: `osascript` on macOS
  (a screenshot copied with `cmd+ctrl+shift+4` works), `wl-paste` or `xclip` on
  Linux. No CGO, nothing to install on macOS.
- **Drag a file into the terminal**, or paste its path: an existing image file
  (png, jpg, gif, webp, tiff, bmp) attaches instead of pasting text. Quoted
  paths, `\ ` escaped spaces, `file://` and `~/` work, and several files at once.
- **`/image PATH`**, and `yolo --image shot.png "what is wrong here?"` for
  one-shot runs (repeatable).

An attached image shows as `[Image #1]` in the prompt box; deleting the chip
(backspace removes it whole) drops the image. Images over 1568 px on the long
side or 4.5 MB are scaled down first, and TIFF/BMP are converted to PNG; at most
6 per message.

yolo asks the server whether a model sees images (`model_type: vlm` and
similar) when the model is selected (at startup, with `/model` or the picker,
and on resume), and remembers the answer until another model is selected. The
prompt box shows `· vision` or `· text only` next to the model. A text-only
model refuses an attachment with a message instead of failing, and a session's
earlier images are replaced by a note when you switch to one. If a
server does not say, the image is tried; override with
`"models": {"my-model": {"vision": true}}`. Images are stored as `0600` files in
`~/.local/share/yolo/images/` next to the session database, so sessions keep
them across `--resume` without bloating the database. Each image counts as a flat
1500 tokens in the context estimate.

## MCP servers

yolo can use tools from MCP servers. Add them from the command line (the
syntax follows `claude mcp add`) or in the config:

```
yolo mcp add cairn https://cairn.example/mcp -H "Authorization: Bearer ${CAIRN_TOKEN}"
yolo mcp add files -e ROOT=/srv -- npx -y @modelcontextprotocol/server-filesystem /srv
yolo mcp list                  # connect to each and show state, tool count, errors
yolo mcp get cairn             # transport, server version, auth, approval mode, every tool
yolo mcp remove cairn
```

```json
"mcp": {
  "cairn": { "type": "remote", "url": "https://cairn.example/mcp",
             "headers": { "Authorization": "Bearer ${CAIRN_TOKEN}" } },
  "files": { "type": "local", "command": ["npx", "-y", "@modelcontextprotocol/server-filesystem", "/srv"],
             "environment": { "ROOT": "/srv" } }
}
```

The shape matches opencode's `mcp` block. `type` is inferred from `command` or
`url`. Other keys: `enabled`, `timeout` (ms per request), `cwd`, `transport`
(`http` or `sse`; default tries http, then sse), `trust`, and `oauth`.
`${VAR}` in headers, environment and commands reads the environment, and a
whole value of `env:NAME` does too, so secrets stay out of the file.
`yolo mcp add` writes `~/.config/yolo/yolo.json` (`--project` for `./yolo.json`,
`--config PATH` for another file); it keeps your other settings, sorts the
top-level keys, and sets the file to mode 0600.

- **Tools** appear to the model as `server_tool`. Servers connect in the
  background; one that fails or needs a login never blocks the rest. In the
  UI, `/mcp` shows each server's state.
- **Approval:** every MCP tool call asks first (`y`, `n`, or `a` for always
  this session). `--trust` / `"trust": true` skips the prompt for a server you
  trust. Results are capped like other tool output.
- **OAuth:** a remote server that answers 401 starts an OAuth login (discovery,
  dynamic client registration, PKCE). Run `yolo mcp auth NAME`: it prints a URL,
  opens your browser, and catches the redirect on `127.0.0.1`. Tokens are saved
  (0600) in `~/.local/share/yolo/mcp-auth.json` and refreshed automatically;
  later runs never open a browser, and a server whose login lapsed shows
  `needs login` until you run `yolo mcp auth NAME` again. `yolo mcp logout NAME`
  forgets the login. For a pre-registered client use `--client-id`,
  `--client-secret` and `--scope` (or `oauth.clientId`, `clientSecret`,
  `scope` in the config); `--no-oauth` / `"oauth": false` turns it off.
  A static `Authorization` header works without any of this.
- **Reload and status in the UI:** `/mcp` lists servers, `/mcp NAME` shows the
  same detail as `yolo mcp get`, `/mcp reload` re-reads your config (so a server
  added with `yolo mcp add` in another terminal appears, a removed one goes
  away, a changed one reconnects), retries servers that failed or need a login,
  and refreshes the tool list of healthy ones. `/mcp restart NAME` reconnects
  one server. `/mcp off NAME` disconnects a server for the session, so its
  tool definitions stop being sent (the side pane shows what each connected
  server costs, as `~28K`); `/mcp on NAME` connects it again. Neither touches
  the config, and `/mcp reload` returns every server to what the config says.
  For a server that should start off, set `"enabled": false` on it. A server
  that announces a changed tool list is picked up
  automatically, and one whose connection drops is marked failed (its tools stop
  being offered) until you reload or restart it. Auth is described, never
  shown: `static headers`, or `oauth: logged in, refreshes automatically`.
- **Not supported yet:** MCP resources and prompts (tools only).

## License

Apache License 2.0. See [LICENSE](LICENSE).
