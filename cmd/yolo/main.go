package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/engine"
	"github.com/undeadops/yolo/internal/mcp"
	"github.com/undeadops/yolo/internal/permission"
	"github.com/undeadops/yolo/internal/provider"
	"github.com/undeadops/yolo/internal/session"
	"github.com/undeadops/yolo/internal/tools"
	"github.com/undeadops/yolo/internal/tui"
	"github.com/undeadops/yolo/internal/update"
)

type options struct {
	configPath string
	modelRef   string
	listModels bool
	listSess   bool
	resume     bool
	sessionID  string
	yes        bool
	prompt     string
}

func main() {
	if len(os.Args) == 2 {
		switch os.Args[1] {
		case "update", "upgrade":
			exitOn(cmdUpdate(context.Background()))
			return
		case "version", "--version", "-v":
			fmt.Println("yolo", update.Version)
			return
		}
	}
	if len(os.Args) >= 2 && os.Args[1] == "mcp" {
		exitOn(runMCP(os.Args[2:], os.Stdout, os.Stderr))
		return
	}
	update.CheckForUpdate(func(f string, a ...any) { fmt.Fprintf(os.Stderr, "⚠ "+f+"\n", a...) })

	var o options
	flag.StringVar(&o.configPath, "config", "", "config file (default ~/.config/yolo/yolo.json)")
	flag.StringVar(&o.modelRef, "model", "", "provider/model (default: session's last model, then config's model)")
	flag.BoolVar(&o.listModels, "models", false, "list models for the chosen provider and exit")
	flag.BoolVar(&o.listSess, "sessions", false, "list recent sessions and exit")
	flag.BoolVar(&o.resume, "continue", false, "continue the latest session started in this directory")
	flag.BoolVar(&o.resume, "c", false, "shorthand for --continue")
	flag.StringVar(&o.sessionID, "resume", "", "resume the session with this id")
	flag.BoolVar(&o.yes, "yes", false, "approve every write and shell command without asking")
	flag.Parse()
	o.prompt = flag.Arg(0)

	exitOn(execute(o))
}

func exitOn(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "yolo:", err)
		os.Exit(1)
	}
}

// cmdUpdate installs the latest release over the running binary.
func cmdUpdate(parent context.Context) error {
	if !update.IsRelease() {
		return fmt.Errorf("this is a source build; run 'make install-src', or install a release first")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	dir := filepath.Dir(exe)
	fmt.Printf("updating yolo in %s ...\n", dir)
	logf := func(f string, a ...any) { fmt.Printf(f+"\n", a...) }
	if err := update.SelfUpdate(ctx, dir, logf); err != nil {
		return err
	}
	fmt.Println("done")
	return nil
}

func execute(o options) error {
	if o.configPath == "" {
		var err error
		if o.configPath, err = config.DefaultPath(); err != nil {
			return err
		}
	}
	cfg, err := config.Load(o.configPath)
	if err != nil {
		return err
	}
	if o.listModels {
		return printModels(os.Stdout, cfg, firstNonEmpty(o.modelRef, cfg.Model))
	}

	dbPath, err := session.DefaultPath()
	if err != nil {
		return err
	}
	store, err := session.Open(dbPath)
	if err != nil {
		return err
	}
	defer store.Close()

	if o.listSess {
		return printSessions(os.Stdout, store)
	}
	interactive := o.prompt == ""
	if interactive && !isTerminal(os.Stdin) {
		return fmt.Errorf(`no prompt given and stdin is not a terminal; usage: yolo [--continue | --resume ID] [--model provider/model] ["prompt"]`)
	}

	root, err := os.Getwd()
	if err != nil {
		return err
	}
	extra, err := cfg.ExpandRoots()
	if err != nil {
		return err
	}
	ws := &tools.Workspace{Root: root, ExtraRoots: extra}
	mgr := startMCP(context.Background(), cfg, func() (map[string]config.MCPServer, error) {
		fresh, err := config.Load(o.configPath)
		if err != nil {
			return nil, err
		}
		return fresh.MCP, nil
	})
	if mgr != nil {
		defer mgr.Close()
	}
	if interactive {
		appr := tui.NewApprover()
		ws.Approver, ws.Asker = appr, appr
		if o.yes {
			ws.Approver = permission.AllowAll{}
		}
		return runTUI(cfg, ws, store, mgr, o, appr)
	}
	prompter := permission.NewPrompter(os.Stdin, os.Stderr)
	ws.Approver = prompter
	if o.yes {
		ws.Approver = permission.AllowAll{}
	}
	if isTerminal(os.Stdin) {
		ws.Asker = prompter // with piped input there is nobody to ask
	}
	reportMCP(mgr, os.Stderr)
	return run(os.Stdout, os.Stderr, cfg, ws, store, mgr, o)
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func runTUI(cfg *config.Config, ws *tools.Workspace, store *session.Store, mgr *mcp.Manager, o options, appr *tui.Approver) error {
	prev, err := engine.FindSession(store, o.sessionID, o.resume, ws.Root)
	if err != nil {
		return err
	}
	modelRef := firstNonEmpty(o.modelRef, prev.Model, cfg.Model)
	eng := &engine.Engine{Config: cfg, Workspace: ws, Store: store, MCP: mgr}
	return tui.Run(eng, appr, prev.ID, modelRef)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func printModels(w io.Writer, cfg *config.Config, modelRef string) error {
	providerID, _, _ := config.ParseModelRef(modelRef + "/x")
	p, ok := cfg.Provider[providerID]
	if !ok {
		return fmt.Errorf("unknown provider %q", providerID)
	}
	if p.Type != config.TypeOpenAICompat {
		return fmt.Errorf("provider %q does not support model discovery", providerID)
	}
	ids, err := provider.DiscoverModels(context.Background(), p)
	if err != nil {
		return err
	}
	for _, id := range ids {
		fmt.Fprintf(w, "%s/%s\n", providerID, id)
	}
	return nil
}

func printSessions(w io.Writer, store *session.Store) error {
	infos, err := store.List(20)
	if err != nil {
		return err
	}
	for _, s := range infos {
		fmt.Fprintf(w, "%s  %s  %-28s  %s\n", s.ID, s.UpdatedAt.Format("2006-01-02 15:04"), s.Model, s.Title)
	}
	return nil
}

// run answers one prompt, streaming to out and reporting tool calls on status.
func run(out, status io.Writer, cfg *config.Config, ws *tools.Workspace, store *session.Store, mgr *mcp.Manager, o options) error {
	prev, err := engine.FindSession(store, o.sessionID, o.resume, ws.Root)
	if err != nil {
		return err
	}
	eng := &engine.Engine{Config: cfg, Workspace: ws, Store: store, MCP: mgr}
	turn := engine.Turn{
		SessionID: prev.ID,
		ModelRef:  firstNonEmpty(o.modelRef, prev.Model, cfg.Model),
		Prompt:    o.prompt,
	}
	_, err = eng.Run(context.Background(), turn, engine.PrintEvents(out, status))
	fmt.Fprintln(out)
	return err
}
