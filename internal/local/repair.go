// Package local holds workarounds for models that follow tool-calling
// conventions loosely: repairing tool calls and fitting history into small
// context windows.
package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"charm.land/fantasy"
	"charm.land/fantasy/jsonrepair"
)

// toolAliases maps normalized names models commonly use to our tool names.
var toolAliases = map[string]string{
	"read": "read_file", "readfile": "read_file", "cat": "read_file", "view": "read_file", "viewfile": "read_file",
	"write": "write_file", "writefile": "write_file", "createfile": "write_file",
	"edit": "edit_file", "editfile": "edit_file", "strreplace": "edit_file", "replace": "edit_file", "strreplaceeditor": "edit_file",
	"shell": "bash", "sh": "bash", "run": "bash", "exec": "bash", "execute": "bash", "runcommand": "bash", "terminal": "bash",
	"find": "glob", "findfiles": "glob",
	"ls": "list_dir", "listdir": "list_dir", "listdirectory": "list_dir", "listfiles": "list_dir", "readdir": "list_dir",
	"search": "grep", "rg": "grep", "ripgrep": "grep", "searchfiles": "grep",
	"ask": "ask_user", "question": "ask_user", "askquestion": "ask_user", "clarify": "ask_user", "askuserquestion": "ask_user",
}

// argAliases maps our parameter names to spellings models commonly use.
var argAliases = map[string][]string{
	"path":       {"file_path", "filepath", "filename", "file_name", "file", "target", "filePath"},
	"command":    {"cmd", "script", "shell_command", "commandLine"},
	"old_string": {"old", "old_str", "oldString", "old_text", "oldText"},
	"new_string": {"new", "new_str", "newString", "new_text", "newText"},
	"content":    {"contents", "text", "file_content", "fileContent"},
	"pattern":    {"query", "regex", "regexp", "search"},
	"question":   {"prompt", "query", "message", "ask"},
	"glob":       {"include", "file_pattern", "filePattern"},
	"options":    {"choices", "answers", "choice", "alternatives"},
}

// RepairToolCall fixes the mistakes small local models make: malformed or
// double-encoded JSON, near-miss tool names, near-miss parameter names, and
// numbers sent as strings. It returns an error when it cannot help, which
// leaves the call invalid so the model sees the original error and can retry.
func RepairToolCall(_ context.Context, opts fantasy.ToolCallRepairOptions) (*fantasy.ToolCallContent, error) {
	call := opts.OriginalToolCall
	tool := findTool(opts.AvailableTools, call.ToolName)
	if tool == nil {
		return nil, fmt.Errorf("no tool resembling %q", call.ToolName)
	}
	call.ToolName = tool.Info().Name

	input, err := repairInput(call.Input, tool.Info())
	if err != nil {
		return nil, err
	}
	call.Input = input
	return &call, nil
}

func findTool(available []fantasy.AgentTool, name string) fantasy.AgentTool {
	want := normalize(name)
	if canonical, ok := toolAliases[want]; ok {
		want = normalize(canonical)
	}
	for _, t := range available {
		if normalize(t.Info().Name) == want {
			return t
		}
	}
	return nil
}

func normalize(s string) string {
	return strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(s))
}

func repairInput(raw string, info fantasy.ToolInfo) (string, error) {
	args, err := parseObject(raw)
	if err != nil {
		return "", err
	}
	props := properties(info)
	for target, spellings := range argAliases {
		if _, wanted := props[target]; !wanted {
			continue
		}
		if _, have := args[target]; have {
			continue
		}
		for _, alt := range spellings {
			if v, ok := args[alt]; ok {
				args[target] = v
				delete(args, alt)
				break
			}
		}
	}
	for name, v := range args {
		args[name] = coerce(v, props[name])
	}
	out, err := json.Marshal(args)
	return string(out), err
}

// parseObject accepts JSON that is broken, wrapped in a string, or empty.
func parseObject(raw string) (map[string]any, error) {
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}, nil
	}
	fixed, err := jsonrepair.RepairJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("cannot repair tool arguments: %w", err)
	}
	var v any
	if err := json.Unmarshal([]byte(fixed), &v); err != nil {
		return nil, err
	}
	if s, ok := v.(string); ok { // double-encoded: "{\"path\":\"a\"}"
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, errors.New("tool arguments are a string, not an object")
		}
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("tool arguments are not a JSON object")
	}
	return obj, nil
}

func properties(info fantasy.ToolInfo) map[string]map[string]any {
	raw, _ := info.Parameters["properties"].(map[string]any)
	if raw == nil {
		raw = info.Parameters
	}
	props := make(map[string]map[string]any, len(raw))
	for name, v := range raw {
		if m, ok := v.(map[string]any); ok {
			props[name] = m
		}
	}
	return props
}

// coerce turns "5" into 5 where the schema wants a number.
func coerce(v any, prop map[string]any) any {
	s, isString := v.(string)
	if !isString || prop == nil {
		return v
	}
	switch prop["type"] {
	case "array":
		return stringList(s)
	case "integer":
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return n
		}
	case "number":
		if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return f
		}
	case "boolean":
		if b, err := strconv.ParseBool(strings.TrimSpace(s)); err == nil {
			return b
		}
	}
	return v
}

// stringList reads a list a model wrote as text: a JSON array, or items split
// on newlines, "|", ";" or ",".
func stringList(s string) any {
	s = strings.TrimSpace(s)
	var arr []any
	if json.Unmarshal([]byte(s), &arr) == nil {
		return arr
	}
	sep := ","
	for _, c := range []string{"\n", "|", ";"} {
		if strings.Contains(s, c) {
			sep = c
			break
		}
	}
	var out []any
	for _, part := range strings.Split(s, sep) {
		part = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(part), "-*•0123456789.) "))
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
