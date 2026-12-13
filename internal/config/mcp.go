package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	MCPLocal  = "local"  // a subprocess speaking MCP over stdio
	MCPRemote = "remote" // an HTTP endpoint
)

// MCPServer describes one MCP server. The shape follows opencode's `mcp`
// block, so entries move between the two tools.
type MCPServer struct {
	Type string `json:"type,omitempty"`

	// local
	Command     []string          `json:"command,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
	CWD         string            `json:"cwd,omitempty"`

	// remote
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Transport string            `json:"transport,omitempty"` // "http" or "sse"; empty tries http, then sse
	OAuth     *MCPOAuth         `json:"oauth,omitempty"`

	Enabled *bool `json:"enabled,omitempty"`
	// Trust skips the approval prompt for this server's tools.
	Trust bool `json:"trust,omitempty"`
	// Ask lists tools that still ask when the server is trusted, whether by
	// Trust, /trust, or the "everything from this server" answer. For a browser
	// server: trust it, but keep asking before it runs code.
	Ask []string `json:"ask,omitempty"`
	// Timeout is the per-request timeout in milliseconds.
	Timeout int `json:"timeout,omitempty"`
}

func (s MCPServer) IsEnabled() bool { return s.Enabled == nil || *s.Enabled }

// MCPOAuth is `"oauth": false` (never use OAuth) or an object with optional
// pre-registered client details. Leaving it out enables OAuth with dynamic
// client registration, used only if the server asks for authorization.
type MCPOAuth struct {
	Disabled     bool
	ClientID     string
	ClientSecret string
	Scope        string
}

type mcpOAuthFields struct {
	ClientID     string `json:"clientId,omitempty"`
	ClientSecret string `json:"clientSecret,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

func (o *MCPOAuth) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	switch string(trimmed) {
	case "false":
		*o = MCPOAuth{Disabled: true}
		return nil
	case "true", "null":
		*o = MCPOAuth{}
		return nil
	}
	var f mcpOAuthFields
	if err := json.Unmarshal(trimmed, &f); err != nil {
		return fmt.Errorf("oauth must be false or an object: %w", err)
	}
	*o = MCPOAuth{ClientID: f.ClientID, ClientSecret: f.ClientSecret, Scope: f.Scope}
	return nil
}

func (o MCPOAuth) MarshalJSON() ([]byte, error) {
	if o.Disabled {
		return []byte("false"), nil
	}
	return json.Marshal(mcpOAuthFields{ClientID: o.ClientID, ClientSecret: o.ClientSecret, Scope: o.Scope})
}

// normalize fills in Type from the other fields and checks the entry.
func (s MCPServer) normalize(name string) (MCPServer, error) {
	if s.Type == "" {
		switch {
		case len(s.Command) > 0:
			s.Type = MCPLocal
		case s.URL != "":
			s.Type = MCPRemote
		}
	}
	switch s.Type {
	case MCPLocal:
		if len(s.Command) == 0 {
			return s, fmt.Errorf("mcp %q: command is required for a local server", name)
		}
	case MCPRemote:
		if !strings.HasPrefix(s.URL, "http://") && !strings.HasPrefix(s.URL, "https://") {
			return s, fmt.Errorf("mcp %q: url must start with http:// or https://", name)
		}
		if s.Transport != "" && s.Transport != "http" && s.Transport != "sse" {
			return s, fmt.Errorf("mcp %q: transport must be http or sse", name)
		}
	default:
		return s, fmt.Errorf("mcp %q: type must be %q or %q", name, MCPLocal, MCPRemote)
	}
	return s, nil
}

var braceVar = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ExpandEnv resolves "env:NAME" (the whole value) and ${NAME} (anywhere) from
// the environment, so secrets stay out of the config file.
func ExpandEnv(value string) string {
	if name, ok := strings.CutPrefix(value, "env:"); ok {
		return os.Getenv(name)
	}
	return braceVar.ReplaceAllStringFunc(value, func(m string) string {
		return os.Getenv(braceVar.FindStringSubmatch(m)[1])
	})
}

// SetMCPServer adds or replaces a server in the config file at path,
// creating the file if needed. Other settings are kept, though top-level keys
// come back in alphabetical order. The file is written 0600 since it may hold
// headers.
func SetMCPServer(path, name string, server MCPServer, replace bool) error {
	normalized, err := server.normalize(name)
	if err != nil {
		return err
	}
	top, err := readTop(path)
	if err != nil {
		return err
	}
	servers, err := readServers(top)
	if err != nil {
		return err
	}
	if _, exists := servers[name]; exists && !replace {
		return fmt.Errorf("mcp server %q already exists in %s; remove it first", name, path)
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		return err
	}
	servers[name] = raw
	return writeTop(path, top, servers)
}

// SetMCPTrust changes whether a server is trusted, and which tools still ask,
// in the config file at path, keeping every other field of the server. ask
// replaces the server's list when non-nil. It reports whether the server was in
// the file.
func SetMCPTrust(path, name string, trust bool, ask []string) (bool, error) {
	top, err := readTop(path)
	if err != nil {
		return false, err
	}
	servers, err := readServers(top)
	if err != nil {
		return false, err
	}
	raw, ok := servers[name]
	if !ok {
		return false, nil
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false, fmt.Errorf("server %q: %w", name, err)
	}
	if trust {
		fields["trust"] = json.RawMessage("true")
	} else {
		delete(fields, "trust")
	}
	if ask != nil {
		if len(ask) == 0 {
			delete(fields, "ask")
		} else {
			enc, err := json.Marshal(ask)
			if err != nil {
				return false, err
			}
			fields["ask"] = enc
		}
	}
	updated, err := json.Marshal(fields)
	if err != nil {
		return false, err
	}
	servers[name] = updated
	return true, writeTop(path, top, servers)
}

// RemoveMCPServer deletes a server from the config file. It reports whether
// the server was there.
func RemoveMCPServer(path, name string) (bool, error) {
	top, err := readTop(path)
	if err != nil {
		return false, err
	}
	servers, err := readServers(top)
	if err != nil {
		return false, err
	}
	if _, ok := servers[name]; !ok {
		return false, nil
	}
	delete(servers, name)
	return true, writeTop(path, top, servers)
}

func readTop(path string) (map[string]json.RawMessage, error) {
	top := map[string]json.RawMessage{}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return top, nil
	}
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return top, nil
	}
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return top, nil
}

func readServers(top map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	servers := map[string]json.RawMessage{}
	if raw, ok := top["mcp"]; ok {
		if err := json.Unmarshal(raw, &servers); err != nil {
			return nil, fmt.Errorf("the mcp setting must be an object: %w", err)
		}
	}
	return servers, nil
}

func writeTop(path string, top map[string]json.RawMessage, servers map[string]json.RawMessage) error {
	if len(servers) == 0 {
		delete(top, "mcp")
	} else {
		raw, err := json.Marshal(servers)
		if err != nil {
			return err
		}
		top["mcp"] = raw
	}
	keys := make([]string, 0, len(top))
	for k := range top {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out bytes.Buffer
	for i, k := range keys {
		sep := ","
		if i == len(keys)-1 {
			sep = ""
		}
		kb, _ := json.Marshal(k)
		fmt.Fprintf(&out, "  %s: %s%s\n", kb, indentValue(top[k]), sep)
	}
	body := "{\n" + out.String() + "}\n"
	if len(keys) == 0 {
		body = "{}\n"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// indentValue pretty-prints a JSON value nested one level inside the file.
func indentValue(raw json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "  ", "  "); err != nil {
		return string(raw)
	}
	return buf.String()
}
