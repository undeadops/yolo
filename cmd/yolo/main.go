package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/fantasy"
	"charm.land/lipgloss/v2"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/engine"
	"github.com/undeadops/yolo/internal/formatter"
	"github.com/undeadops/yolo/internal/herdr"
	"github.com/undeadops/yolo/internal/imageprep"
	"github.com/undeadops/yolo/internal/lsp"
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
	noFormat   bool
	noLSP      bool
	explicit   string // --config as given, for the resume command
	images     stringList
	prompt     string
}

// stringList is a flag that can be given more than once.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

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
	flag.BoolVar(&o.noFormat, "no-format", false, "do not run formatters on files yolo writes")
	flag.BoolVar(&o.noLSP, "no-lsp", false, "do not ask language servers for errors after edits")
	flag.Var(&o.images, "image", "attach an image file to the prompt (repeatable; needs a prompt and a vision model)")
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
	explicitConfig := o.configPath
	o.explicit = explicitConfig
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
	if interactive && len(o.images) > 0 {
		return fmt.Errorf("--image needs a prompt: yolo --image shot.png \"what is wrong here?\" (in the UI, use ctrl+v or /image)")
	}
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
	if !o.noFormat {
		if f := formatter.New(cfg.Formatter, root); f != nil { // nil when "formatter": false
			ws.Formatter = f
		}
	}
	if !o.noLSP {
		if l := lsp.New(cfg.LSP, root); l != nil { // nil when "lsp": false
			ws.Diagnostics = l
			defer l.Close()
		}
	}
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

	// Inside a herdr pane, report what yolo is doing; nil anywhere else.
	rep := herdr.FromEnv(herdr.Options{ResumeExtra: resumeFlags(explicitConfig, o.yes)})
	defer rep.Close()
	var activity engine.Activity
	if rep != nil {
		activity = rep
	}

	if interactive {
		appr := tui.NewApprover()
		ws.Approver, ws.Asker = appr, appr
		if o.yes {
			ws.Approver = permission.AllowAll{}
		}
		ws.Approver, ws.Asker = rep.Approver(ws.Approver), rep.Asker(ws.Asker)
		return runTUI(cfg, ws, store, mgr, activity, o, appr)
	}
	prompter := permission.NewPrompter(os.Stdin, os.Stderr)
	ws.Approver = prompter
	if o.yes {
		ws.Approver = permission.AllowAll{}
	}
	if isTerminal(os.Stdin) {
		ws.Asker = prompter // with piped input there is nobody to ask
	}
	ws.Approver, ws.Asker = rep.Approver(ws.Approver), rep.Asker(ws.Asker)
	reportMCP(mgr, os.Stderr)
	return run(os.Stdout, os.Stderr, cfg, ws, store, mgr, activity, o)
}

// resumeFlags are the options herdr should repeat when it reopens a session,
// so the resumed one behaves as this one does.
func resumeFlags(configPath string, yes bool) []string {
	var flags []string
	if configPath != "" {
		flags = append(flags, "--config", configPath)
	}
	if yes {
		flags = append(flags, "--yes")
	}
	return flags
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func runTUI(cfg *config.Config, ws *tools.Workspace, store *session.Store, mgr *mcp.Manager, act engine.Activity, o options, appr *tui.Approver) error {
	prev, err := engine.FindSession(store, o.sessionID, o.resume, ws.Root)
	if err != nil {
		return err
	}
	modelRef := resolveModel(cfg, o.modelRef, prev.Model)
	eng := &engine.Engine{Config: cfg, Workspace: ws, Store: store, MCP: mgr, Activity: act}
	if act != nil && prev.ID != "" {
		act.Session(prev.ID, modelRef) // a resumed session is the one to reopen
	}
	exit, err := tui.Run(eng, appr, prev.ID, modelRef)
	if err == nil && !cfg.QuietExit {
		printFarewell(os.Stdout, store, exit, o.explicit)
	}
	return err
}

// printFarewell shows the exit banner, with the session and how to resume it
// when there was one.
func printFarewell(w io.Writer, store *session.Store, exit tui.Exit, explicitConfig string) {
	info := tui.FarewellInfo{Tagline: int(time.Now().UnixNano() / 1000), Styled: isTerminal(os.Stdout)}
	if exit.SessionID != "" {
		if s, err := store.Get(exit.SessionID); err == nil {
			info.Title = s.Title
			info.ResumeCommand = resumeCommand(exit.SessionID, explicitConfig)
		}
	}
	banner := tui.Farewell(info)
	if info.Styled {
		lipgloss.Fprint(w, banner) // lowers colours to what the terminal supports
		return
	}
	fmt.Fprint(w, banner)
}

// resumeCommand is what to type to continue a session.
func resumeCommand(sessionID, explicitConfig string) string {
	parts := append([]string{"yolo", "--resume", sessionID}, resumeFlags(explicitConfig, false)...)
	return strings.Join(parts, " ")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// resolveModel picks the model for a new turn. An explicit -model wins, since
// that is intent rather than a guess. Otherwise the session's and config's
// models form the fallback chain; when that provider prefers loaded models, a
// model already in memory wins over both, so yolo joins the server's hot
// model instead of forcing a slow unload/reload. Any failure falls back to the
// chain quietly, and a dead server costs at most a few seconds.
func resolveModel(cfg *config.Config, flagModel, sessModel string) string {
	if flagModel != "" {
		return flagModel
	}
	fallback := firstNonEmpty(sessModel, cfg.Model)
	if fallback == "" {
		return ""
	}
	providerID, _, err := config.ParseModelRef(fallback)
	if err != nil { // validate leaves well-formed refs alone; be quiet either way
		return fallback
	}
	p, ok := cfg.Provider[providerID]
	if !ok || p.Type != config.TypeOpenAICompat || !p.Options.PreferLoaded {
		return fallback
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if id, ok := provider.LoadedModel(ctx, p); ok {
		return providerID + "/" + id
	}
	return fallback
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
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	loaded, _ := provider.LoadedModels(ctx, p) // no marker when the server does not say
	loadedSet := make(map[string]bool, len(loaded))
	for _, id := range loaded {
		loadedSet[id] = true
	}
	for _, id := range ids {
		marker := ""
		if loadedSet[id] {
			marker = "  (loaded)"
		}
		fmt.Fprintf(w, "%s/%s%s\n", providerID, id, marker)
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

// loadImages reads and prepares the files named by --image.
func loadImages(paths []string) ([]fantasy.FilePart, error) {
	var parts []fantasy.FilePart
	for _, path := range paths {
		if rest, ok := strings.CutPrefix(path, "~/"); ok {
			if home, err := os.UserHomeDir(); err == nil {
				path = filepath.Join(home, rest)
			}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		img, err := imageprep.Prepare(data, filepath.Base(path))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		parts = append(parts, fantasy.FilePart{Filename: img.Name, MediaType: img.MediaType, Data: img.Data})
	}
	return parts, nil
}

// run answers one prompt, streaming to out and reporting tool calls on status.
func run(out, status io.Writer, cfg *config.Config, ws *tools.Workspace, store *session.Store, mgr *mcp.Manager, act engine.Activity, o options) error {
	prev, err := engine.FindSession(store, o.sessionID, o.resume, ws.Root)
	if err != nil {
		return err
	}
	eng := &engine.Engine{Config: cfg, Workspace: ws, Store: store, MCP: mgr, Activity: act}
	images, err := loadImages(o.images)
	if err != nil {
		return err
	}
	turn := engine.Turn{
		SessionID: prev.ID,
		ModelRef:  resolveModel(cfg, o.modelRef, prev.Model),
		Prompt:    o.prompt,
		Images:    images,
	}
	events := engine.PrintEvents(out, status)
	res, err := eng.Run(context.Background(), turn, events)
	for i := 0; err == nil && i < maxFollowUps; i++ {
		report, ok := finishedReports(eng)
		if !ok {
			break
		}
		fmt.Fprintln(status, "[note] background agents finished: sending their reports to the model")
		fmt.Fprintln(out)
		turn = engine.Turn{SessionID: res.SessionID, ModelRef: turn.ModelRef, Prompt: report}
		res, err = eng.Run(context.Background(), turn, events)
	}
	fmt.Fprintln(out)
	return err
}

// maxFollowUps bounds how many times a one-shot run goes back to the model with
// background reports, so agents that start more agents cannot run forever.
const maxFollowUps = 5

// finishedReports waits for background sub-agents and returns their reports.
func finishedReports(eng *engine.Engine) (string, bool) {
	if err := eng.WaitAgents(context.Background()); err != nil {
		return "", false
	}
	return eng.TakeReports()
}
