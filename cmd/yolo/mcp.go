package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/mcp"
)

const mcpUsage = `usage:
  yolo mcp add [flags] NAME URL              add a remote (HTTP) server
  yolo mcp add [flags] NAME -- COMMAND [ARGS...]   add a local (stdio) server
  yolo mcp list                              show servers and whether they connect
  yolo mcp get NAME                          details: transport, auth, tools
  yolo mcp trust NAME [--ask TOOL]...        stop asking before this server's tools run
  yolo mcp untrust NAME                      ask again
  yolo mcp remove NAME                       remove a server
  yolo mcp auth NAME                         log in to a server that uses OAuth
  yolo mcp logout NAME                       forget a server's saved login

add flags:
  -t, --transport http|sse   remote transport (default: try http, then sse)
  -H, --header "Name: value" add a request header (repeatable); ${VAR} reads the environment
  -e, --env KEY=VALUE        environment for a local server (repeatable)
      --trust                skip the approval prompt for this server's tools
      --ask TOOL             a tool that still asks on a trusted server (repeatable)
      --no-oauth             never start an OAuth login for this server
      --client-id ID         pre-registered OAuth client (with --client-secret, --scope)
      --timeout MS           per-request timeout in milliseconds
      --project              write ./yolo.json instead of ~/.config/yolo/yolo.json
      --config PATH          write this config file
      --force                replace an existing server of the same name
`

func runMCP(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stderr, mcpUsage)
		if len(args) == 0 {
			return errors.New("missing subcommand")
		}
		return nil
	}
	rest := args[1:]
	switch args[0] {
	case "add":
		return mcpAdd(rest, stdout)
	case "remove", "rm":
		return mcpRemove(rest, stdout)
	case "trust":
		return mcpTrust(rest, true, stdout)
	case "untrust":
		return mcpTrust(rest, false, stdout)
	case "list", "ls":
		return mcpList(stdout)
	case "get", "show":
		return mcpGet(rest, stdout)
	case "auth", "login":
		return mcpAuth(rest, stdout, stderr)
	case "logout":
		return mcpLogout(rest, stdout)
	}
	fmt.Fprint(stderr, mcpUsage)
	return fmt.Errorf("unknown mcp subcommand %q", args[0])
}

// addRequest is the parsed form of `yolo mcp add`.
type addRequest struct {
	name    string
	server  config.MCPServer
	project bool
	path    string
	force   bool
}

// parseAdd reads `yolo mcp add` arguments. Flags may come before or after
// NAME; everything after `--` is the command of a local server.
func parseAdd(args []string) (addRequest, error) {
	var req addRequest
	var positional []string
	var transport string
	oauth := config.MCPOAuth{}
	var oauthSet bool

	i := 0
	next := func(flag string) (string, error) {
		i++
		if i >= len(args) {
			return "", fmt.Errorf("%s needs a value", flag)
		}
		return args[i], nil
	}
	for ; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			req.server.Command = append([]string(nil), args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		flag, inline, hasInline := strings.Cut(arg, "=")
		value := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			return next(flag)
		}
		var err error
		var v string
		switch flag {
		case "-t", "--transport":
			if transport, err = value(); err == nil && transport != "http" && transport != "sse" && transport != "stdio" {
				err = fmt.Errorf("--transport must be http, sse or stdio")
			}
		case "-H", "--header":
			if v, err = value(); err == nil {
				name, val, ok := strings.Cut(v, ":")
				if !ok || strings.TrimSpace(name) == "" {
					err = fmt.Errorf(`--header wants "Name: value", got %q`, v)
					break
				}
				if req.server.Headers == nil {
					req.server.Headers = map[string]string{}
				}
				req.server.Headers[strings.TrimSpace(name)] = strings.TrimSpace(val)
			}
		case "-e", "--env":
			if v, err = value(); err == nil {
				key, val, ok := strings.Cut(v, "=")
				if !ok || key == "" {
					err = fmt.Errorf("--env wants KEY=VALUE, got %q", v)
					break
				}
				if req.server.Environment == nil {
					req.server.Environment = map[string]string{}
				}
				req.server.Environment[key] = val
			}
		case "--trust":
			req.server.Trust = true
		case "--ask":
			if v, err = value(); err == nil {
				req.server.Ask = append(req.server.Ask, v)
			}
		case "--no-oauth":
			oauth.Disabled, oauthSet = true, true
		case "--client-id":
			oauth.ClientID, err = value()
			oauthSet = true
		case "--client-secret":
			oauth.ClientSecret, err = value()
			oauthSet = true
		case "--scope":
			oauth.Scope, err = value()
			oauthSet = true
		case "--timeout":
			if v, err = value(); err == nil {
				if req.server.Timeout, err = strconv.Atoi(v); err != nil || req.server.Timeout <= 0 {
					err = fmt.Errorf("--timeout wants milliseconds, got %q", v)
				}
			}
		case "--project":
			req.project = true
		case "--force":
			req.force = true
		case "--config":
			req.path, err = value()
		default:
			err = fmt.Errorf("unknown flag %s", flag)
		}
		if err != nil {
			return req, err
		}
	}

	if len(positional) == 0 {
		return req, errors.New("missing server NAME")
	}
	req.name = positional[0]
	switch {
	case len(req.server.Command) > 0:
		if len(positional) > 1 {
			return req, errors.New("give either a URL or -- COMMAND, not both")
		}
		if transport == "http" || transport == "sse" {
			return req, fmt.Errorf("--transport %s needs a URL, not a command", transport)
		}
		req.server.Type = config.MCPLocal
		if oauthSet || len(req.server.Headers) > 0 {
			return req, errors.New("OAuth and headers apply to remote servers only")
		}
	case len(positional) == 2:
		req.server.Type = config.MCPRemote
		req.server.URL = positional[1]
		if transport == "http" || transport == "sse" {
			req.server.Transport = transport
		}
		if len(req.server.Environment) > 0 {
			return req, errors.New("--env applies to local servers only")
		}
		if oauthSet {
			req.server.OAuth = &oauth
		}
	default:
		return req, errors.New("give a URL or -- COMMAND after the NAME")
	}
	return req, nil
}

func configTarget(project bool, override string) (string, error) {
	switch {
	case override != "":
		return override, nil
	case project:
		return "yolo.json", nil
	}
	return config.DefaultPath()
}

func mcpAdd(args []string, out io.Writer) error {
	req, err := parseAdd(args)
	if err != nil {
		return err
	}
	path, err := configTarget(req.project, req.path)
	if err != nil {
		return err
	}
	if err := config.SetMCPServer(path, req.name, req.server, req.force); err != nil {
		return err
	}
	fmt.Fprintf(out, "added %s to %s\n", req.name, path)
	if req.server.Type == config.MCPRemote && (req.server.OAuth == nil || !req.server.OAuth.Disabled) {
		fmt.Fprintf(out, "if it needs a login, run: yolo mcp auth %s\n", req.name)
	}
	return nil
}

// mcpTrust handles `yolo mcp trust|untrust NAME`.
func mcpTrust(args []string, trust bool, out io.Writer) error {
	var name, path string
	var ask []string
	project := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--project":
			project = true
		case a == "--config" && i+1 < len(args):
			i++
			path = args[i]
		case a == "--ask" && i+1 < len(args) && trust:
			i++
			ask = append(ask, args[i])
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("unknown flag %s", a)
		case name == "":
			name = a
		default:
			return errors.New("usage: yolo mcp trust NAME [--ask TOOL]... | yolo mcp untrust NAME")
		}
	}
	if name == "" {
		return errors.New("usage: yolo mcp trust NAME [--ask TOOL]... | yolo mcp untrust NAME")
	}
	path, err := configTarget(project, path)
	if err != nil {
		return err
	}
	found, err := config.SetMCPTrust(path, name, trust, ask)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("no server named %q in %s (use --project or --config for another file)", name, path)
	}
	switch {
	case !trust:
		fmt.Fprintf(out, "%s asks before its tools run again (in %s)\n", name, path)
	case len(ask) > 0:
		fmt.Fprintf(out, "%s is trusted; still asks before: %s (in %s)\n", name, strings.Join(ask, ", "), path)
	default:
		fmt.Fprintf(out, "%s is trusted: its tools run without asking (in %s)\n", name, path)
	}
	fmt.Fprintln(out, "a running yolo picks this up with /mcp reload")
	return nil
}

func mcpRemove(args []string, out io.Writer) error {
	var path, name string
	project := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--project":
			project = true
		case a == "--config" && i+1 < len(args):
			i++
			path = args[i]
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("unknown flag %s", a)
		case name == "":
			name = a
		default:
			return errors.New("usage: yolo mcp remove [--project] NAME")
		}
	}
	if name == "" {
		return errors.New("usage: yolo mcp remove [--project] NAME")
	}
	path, err := configTarget(project, path)
	if err != nil {
		return err
	}
	removed, err := config.RemoveMCPServer(path, name)
	if err != nil {
		return err
	}
	if !removed {
		return fmt.Errorf("no server named %q in %s", name, path)
	}
	if store, err := authStore(); err == nil {
		_, _ = store.Delete(name)
	}
	fmt.Fprintf(out, "removed %s from %s\n", name, path)
	return nil
}

func authStore() (*mcp.AuthStore, error) {
	path, err := mcp.DefaultAuthPath()
	if err != nil {
		return nil, err
	}
	return mcp.NewAuthStore(path), nil
}

func loadMCPConfig() (*config.Config, error) {
	path, err := config.DefaultPath()
	if err != nil {
		return nil, err
	}
	return config.Load(path)
}

func mcpList(out io.Writer) error {
	cfg, err := loadMCPConfig()
	if err != nil {
		return err
	}
	if len(cfg.MCP) == 0 {
		fmt.Fprintln(out, "no MCP servers configured; add one with: yolo mcp add NAME URL")
		return nil
	}
	store, err := authStore()
	if err != nil {
		return err
	}
	mgr := mcp.NewManager(cfg.MCP, store, mcp.Options{})
	defer mgr.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	mgr.Start(ctx)
	mgr.Wait(ctx)

	for _, st := range mgr.Status() {
		fmt.Fprintf(out, "%-14s %-7s %-12s %3d tools   %s\n", st.Name, st.Type, st.State, st.Tools, describe(cfg.MCP[st.Name]))
		if st.State == mcp.StateFailed {
			fmt.Fprintf(out, "  %s\n", strings.ReplaceAll(strings.TrimSpace(st.Err), "\n", "\n  "))
		}
		if st.State == mcp.StateNeedsAuth {
			fmt.Fprintf(out, "  run: yolo mcp auth %s\n", st.Name)
		}
	}
	return nil
}

// describe shows where a server lives, without its headers or environment.
func describe(s config.MCPServer) string {
	if s.Type == config.MCPLocal {
		return strings.Join(s.Command, " ")
	}
	return s.URL
}

func mcpGet(args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: yolo mcp get NAME")
	}
	cfg, err := loadMCPConfig()
	if err != nil {
		return err
	}
	srv, ok := cfg.MCP[args[0]]
	if !ok {
		return fmt.Errorf("no server named %q; see: yolo mcp list", args[0])
	}
	store, err := authStore()
	if err != nil {
		return err
	}
	mgr := mcp.NewManager(map[string]config.MCPServer{args[0]: srv}, store, mcp.Options{})
	defer mgr.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	mgr.Start(ctx)
	mgr.Wait(ctx)
	fmt.Fprintln(out, mgr.Status()[0].Detail())
	return nil
}

func mcpAuth(args []string, out, errw io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: yolo mcp auth NAME")
	}
	name := args[0]
	cfg, err := loadMCPConfig()
	if err != nil {
		return err
	}
	srv, ok := cfg.MCP[name]
	switch {
	case !ok:
		return fmt.Errorf("no server named %q; see: yolo mcp list", name)
	case srv.Type != config.MCPRemote:
		return fmt.Errorf("%s is a local server; OAuth applies to remote servers", name)
	case srv.OAuth != nil && srv.OAuth.Disabled:
		return fmt.Errorf("%s has oauth turned off in the config", name)
	}
	store, err := authStore()
	if err != nil {
		return err
	}
	mgr := mcp.NewManager(map[string]config.MCPServer{name: srv}, store, mcp.Options{
		Interactive: true,
		Logf:        func(f string, a ...any) { fmt.Fprintf(errw, f+"\n", a...) },
	})
	defer mgr.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	mgr.Start(ctx)
	mgr.Wait(ctx)

	st := mgr.Status()[0]
	if st.State != mcp.StateConnected {
		return fmt.Errorf("%s", st.Summary())
	}
	fmt.Fprintf(out, "%s: connected, %d tools. Tokens are saved; yolo refreshes them automatically.\n", name, st.Tools)
	return nil
}

func mcpLogout(args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: yolo mcp logout NAME")
	}
	store, err := authStore()
	if err != nil {
		return err
	}
	had, err := store.Delete(args[0])
	if err != nil {
		return err
	}
	if !had {
		fmt.Fprintf(out, "no saved login for %s\n", args[0])
		return nil
	}
	fmt.Fprintf(out, "forgot the login for %s\n", args[0])
	return nil
}

// startMCP connects the configured servers in the background. source lets a
// running session pick up servers added later (see /mcp reload).
func startMCP(ctx context.Context, cfg *config.Config, source func() (map[string]config.MCPServer, error)) *mcp.Manager {
	var store *mcp.AuthStore
	if s, err := authStore(); err == nil {
		store = s
	}
	mgr := mcp.NewManager(cfg.MCP, store, mcp.Options{Source: source})
	mgr.Start(ctx)
	return mgr
}

// reportMCP waits for connections, then notes any that did not come up.
func reportMCP(mgr *mcp.Manager, status io.Writer) {
	if mgr == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	mgr.Wait(ctx)
	for _, st := range mgr.Status() {
		if st.State == mcp.StateFailed || st.State == mcp.StateNeedsAuth {
			fmt.Fprintf(status, "[note] mcp %s\n", st.Summary())
		}
	}
}
