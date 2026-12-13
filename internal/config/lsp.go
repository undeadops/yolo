package config

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// LSPServer configures one language server. For a built-in, omitted fields
// keep the built-in's value; a new name needs Command and Extensions.
type LSPServer struct {
	Disabled    bool     `json:"disabled"`
	Command     []string `json:"command"`     // the program and its arguments; nil = not set
	Extensions  []string `json:"extensions"`  // with the leading dot; nil = not set
	RootMarkers []string `json:"rootMarkers"` // files that mark a project root; nil = not set
}

// LSPConfig is the `lsp` setting: `false` (no language servers), `true` (the
// built-ins) or an object of overrides and additions keyed by server name.
// Left out, the built-ins run for the servers that are installed.
type LSPConfig struct {
	Off     bool
	Servers map[string]LSPServer

	reset bool
	set   bool
}

func (l *LSPConfig) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	*l = LSPConfig{set: true}
	switch string(data) {
	case "true":
		l.reset = true
		return nil
	case "false":
		l.Off = true
		return nil
	case "null":
		l.set = false
		return nil
	}
	if err := json.Unmarshal(data, &l.Servers); err != nil {
		return fmt.Errorf("lsp must be true, false, or an object of servers: %w", err)
	}
	return nil
}

// merge applies a later config file over this one: false turns servers off,
// true resets to the built-ins, an object overrides same-named servers.
func (l *LSPConfig) merge(next LSPConfig) {
	if !next.set {
		return
	}
	switch {
	case next.Off:
		l.Off = true
		return
	case next.reset:
		l.Off, l.Servers = false, nil
		return
	}
	if l.Servers == nil {
		l.Servers = map[string]LSPServer{}
	}
	for name, s := range next.Servers {
		have, ok := l.Servers[name]
		if !ok {
			l.Servers[name] = s
			continue
		}
		have.Disabled = s.Disabled
		if s.Command != nil {
			have.Command = s.Command
		}
		if s.Extensions != nil {
			have.Extensions = s.Extensions
		}
		if s.RootMarkers != nil {
			have.RootMarkers = s.RootMarkers
		}
		l.Servers[name] = have
	}
}
