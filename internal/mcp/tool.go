package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"charm.land/fantasy"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadops/yolo/internal/tools"
)

const maxToolName = 64

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// ToolName builds the name the model sees: server_tool, restricted to the
// characters every provider accepts.
func ToolName(server, tool string) string {
	name := unsafeName.ReplaceAllString(server+"_"+tool, "_")
	if len(name) > maxToolName {
		name = name[:maxToolName]
	}
	return name
}

// Tools returns agent tools for every connected server. Unless a server is
// trusted, each call asks approver first. It is read fresh on every turn, so a
// server that connects late shows up on the next one.
func (m *Manager) Tools(approver tools.Approver, ws *tools.Workspace) []fantasy.AgentTool {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, 0, len(m.servers))
	for name := range m.servers {
		names = append(names, name)
	}
	sort.Strings(names)

	var out []fantasy.AgentTool
	for _, name := range names {
		s := m.servers[name]
		if s.state != StateConnected {
			continue
		}
		timeout := defaultCallTimeout
		if s.cfg.Timeout > 0 {
			timeout = time.Duration(s.cfg.Timeout) * time.Millisecond
		}
		for _, t := range s.tools {
			out = append(out, &remoteTool{
				name: ToolName(name, t.Name), server: name, tool: t, session: s.session,
				trust: s.cfg.Trust, approver: approver, ws: ws, timeout: timeout,
			})
		}
	}
	return out
}

// remoteTool adapts one MCP tool to fantasy.AgentTool.
type remoteTool struct {
	name, server string
	tool         *mcpsdk.Tool
	session      *mcpsdk.ClientSession
	trust        bool
	approver     tools.Approver
	ws           *tools.Workspace
	timeout      time.Duration
	opts         fantasy.ProviderOptions
}

func (t *remoteTool) Info() fantasy.ToolInfo {
	props, required := schemaParts(t.tool.InputSchema)
	desc := t.tool.Description
	if desc == "" {
		desc = t.tool.Name
	}
	return fantasy.ToolInfo{
		Name:        t.name,
		Description: fmt.Sprintf("[%s] %s", t.server, desc),
		Parameters:  props,
		Required:    required,
	}
}

// schemaParts pulls the properties and required list out of a JSON schema.
func schemaParts(schema any) (map[string]any, []string) {
	props := map[string]any{}
	required := []string{}
	m, ok := schema.(map[string]any)
	if !ok {
		return props, required
	}
	if p, ok := m["properties"].(map[string]any); ok {
		props = p
	}
	if r, ok := m["required"].([]any); ok {
		for _, v := range r {
			if s, ok := v.(string); ok {
				required = append(required, s)
			}
		}
	}
	return props, required
}

func (t *remoteTool) ProviderOptions() fantasy.ProviderOptions     { return t.opts }
func (t *remoteTool) SetProviderOptions(o fantasy.ProviderOptions) { t.opts = o }

func (t *remoteTool) Run(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	args := map[string]any{}
	if strings.TrimSpace(call.Input) != "" {
		if err := json.Unmarshal([]byte(call.Input), &args); err != nil {
			return fantasy.NewTextErrorResponse("arguments are not a JSON object: " + err.Error()), nil
		}
	}
	if !t.trust {
		if t.approver == nil {
			return fantasy.NewTextErrorResponse("permission denied by user"), nil
		}
		ok, err := t.approver.Approve(ctx, "mcp:"+t.name, summarize(args))
		if err != nil {
			return fantasy.ToolResponse{}, err
		}
		if !ok {
			return fantasy.NewTextErrorResponse("permission denied by user"), nil
		}
	}
	cctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	res, err := t.session.CallTool(cctx, &mcpsdk.CallToolParams{Name: t.tool.Name, Arguments: args})
	if err != nil {
		return fantasy.NewTextErrorResponse(t.server + ": " + err.Error()), nil
	}
	text := t.ws.Truncate(resultText(res))
	if res.IsError {
		return fantasy.NewTextErrorResponse(text), nil
	}
	return fantasy.NewTextResponse(text), nil
}

func summarize(args map[string]any) string {
	b, err := json.Marshal(args)
	if err != nil {
		return ""
	}
	return string(b)
}

// resultText flattens a tool result to text for the model.
func resultText(res *mcpsdk.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		switch v := c.(type) {
		case *mcpsdk.TextContent:
			parts = append(parts, v.Text)
		case *mcpsdk.ImageContent:
			parts = append(parts, fmt.Sprintf("[image omitted: %s]", v.MIMEType))
		case *mcpsdk.AudioContent:
			parts = append(parts, fmt.Sprintf("[audio omitted: %s]", v.MIMEType))
		case *mcpsdk.ResourceLink:
			parts = append(parts, fmt.Sprintf("[resource: %s %s]", v.Name, v.URI))
		case *mcpsdk.EmbeddedResource:
			if v.Resource != nil && v.Resource.Text != "" {
				parts = append(parts, v.Resource.Text)
			} else if v.Resource != nil {
				parts = append(parts, "[binary resource: "+v.Resource.URI+"]")
			}
		}
	}
	if len(parts) == 0 && res.StructuredContent != nil {
		if b, err := json.Marshal(res.StructuredContent); err == nil {
			return string(b)
		}
	}
	if len(parts) == 0 {
		return "(no output)"
	}
	return strings.Join(parts, "\n")
}
