package main

import (
	"reflect"
	"testing"

	"github.com/undeadops/yolo/internal/config"
)

func TestParseAddRemote(t *testing.T) {
	req, err := parseAdd([]string{"-H", "Authorization: Bearer ${T}", "cairn", "https://c.example/mcp", "--trust", "--timeout", "9000", "--project", "--no-oauth"})
	if err != nil {
		t.Fatal(err)
	}
	want := config.MCPServer{
		Type: config.MCPRemote, URL: "https://c.example/mcp", Trust: true, Timeout: 9000,
		Headers: map[string]string{"Authorization": "Bearer ${T}"},
		OAuth:   &config.MCPOAuth{Disabled: true},
	}
	if req.name != "cairn" || !req.project || !reflect.DeepEqual(req.server, want) {
		t.Fatalf("got %+v", req)
	}
}

func TestParseAddLocalWithEnvAndDashDash(t *testing.T) {
	req, err := parseAdd([]string{"-e", "A=1", "--env=B=two=2", "files", "--", "npx", "-y", "--flag", "pkg"})
	if err != nil {
		t.Fatal(err)
	}
	if req.server.Type != config.MCPLocal || !reflect.DeepEqual(req.server.Command, []string{"npx", "-y", "--flag", "pkg"}) {
		t.Fatalf("command = %+v", req.server)
	}
	if req.server.Environment["A"] != "1" || req.server.Environment["B"] != "two=2" {
		t.Fatalf("env = %+v", req.server.Environment)
	}
}

func TestParseAddOAuthClientAndTransport(t *testing.T) {
	req, err := parseAdd([]string{"api", "https://a.example/mcp", "-t", "sse", "--client-id", "cid", "--client-secret=${S}", "--scope", "read write"})
	if err != nil {
		t.Fatal(err)
	}
	if req.server.Transport != "sse" || req.server.OAuth == nil || req.server.OAuth.ClientID != "cid" ||
		req.server.OAuth.ClientSecret != "${S}" || req.server.OAuth.Scope != "read write" {
		t.Fatalf("got %+v / %+v", req.server, req.server.OAuth)
	}
}

func TestParseAddErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"no name":          {},
		"name only":        {"x"},
		"url and command":  {"x", "https://a.example/mcp", "--", "cmd"},
		"unknown flag":     {"x", "https://a.example/mcp", "--bogus"},
		"flag needs value": {"x", "https://a.example/mcp", "--timeout"},
		"bad header":       {"x", "https://a.example/mcp", "-H", "nocolon"},
		"bad env":          {"x", "--", "cmd", "-e"}, // after -- everything is the command, so this one is fine
		"headers on local": {"-H", "A: b", "x", "--", "cmd"},
		"env on remote":    {"-e", "A=1", "x", "https://a.example/mcp"},
		"http for command": {"-t", "http", "x", "--", "cmd"},
		"bad transport":    {"-t", "carrier", "x", "https://a.example/mcp"},
		"bad timeout":      {"--timeout", "soon", "x", "https://a.example/mcp"},
		"oauth on local":   {"--client-id", "c", "x", "--", "cmd"},
	} {
		_, err := parseAdd(args)
		if name == "bad env" {
			if err != nil {
				t.Errorf("%s: arguments after -- belong to the command, got %v", name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: expected an error for %v", name, args)
		}
	}
}
