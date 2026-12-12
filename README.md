# yolo

A provider-neutral coding agent harness in Go. Works the same against a local
OpenAI-compatible server (oMLX, LM Studio, llama.cpp, Ollama) and Claude.

Built on [charm.land/fantasy](https://github.com/charmbracelet/fantasy).

## Config

`~/.config/yolo/yolo.json`, overlaid by `./yolo.json`. See `yolo.example.json`.

- `provider.<id>.type`: `openai-compat` or `anthropic`
- `options.apiKey`: a literal, or `env:NAME` to read `$NAME`
- `model`: default `provider/model`

## Usage

```
yolo "summarize go.mod"
yolo -model claude/claude-sonnet-5-5 "summarize go.mod"
yolo -model omlx/x -models        # list models the omlx server offers
yolo -yes "run the tests and fix failures"   # skip approval prompts
```

## Tools

`read_file`, `glob`, `grep` run freely. `write_file`, `edit_file` and `bash`
ask first (`y`, `n`, or `a` to allow that tool for the session); `-yes` skips
the prompts. File tools stay inside the directory yolo was started in plus any
`workspace.roots` from config (absolute paths or `~/...`). `glob` and `grep`
take an optional `path`, skip `.git` and `node_modules`, and honor
`.gitignore` files found while walking down. `bash` is not confined.
