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
```
