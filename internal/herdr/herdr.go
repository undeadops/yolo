// Package herdr reports what yolo is doing to the herdr terminal multiplexer
// when it runs inside a herdr pane, so herdr can show the pane as working,
// blocked or idle, notify you, and reopen the same session after a restart.
//
// It follows herdr's published guide for agent authors ("Add Herdr support to
// your agent"): three reports made with the herdr binary named by
// HERDR_BIN_PATH. Outside herdr nothing happens, and a failing or missing herdr
// never slows or breaks yolo.
package herdr

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// States herdr understands.
const (
	StateIdle    = "idle"
	StateWorking = "working"
	StateBlocked = "blocked"
)

// reportTimeout bounds each call to herdr. A variable so tests can shorten it.
var reportTimeout = 3 * time.Second

const (
	source        = "yolo" // stable and unique; herdr's own integrations use "herdr:"
	agentName     = "yolo"
	maxResumeArgs = 64
	maxResumeSize = 8 << 10
)

// runFn runs the herdr binary with args. Tests replace it.
type runFn func(ctx context.Context, bin string, args []string) error

func execRun(ctx context.Context, bin string, args []string) error {
	return exec.CommandContext(ctx, bin, args...).Run()
}

// Options tune a Reporter.
type Options struct {
	// ResumeExtra holds flags that a resumed session needs to behave the same,
	// such as --config PATH or --yes.
	ResumeExtra []string

	// Test seams.
	getenv  func(string) string
	run     runFn
	lookup  func(string) (string, error)
	now     func() time.Time
	inTests *bool
}

// report is one message for herdr; the worker sends the latest one.
type report struct {
	release bool
	state   string
	message string
	session string
	resume  []string
	seq     uint64
}

// Reporter tells herdr what the agent is doing. A nil Reporter is valid and
// does nothing, so callers never check whether herdr is present.
type Reporter struct {
	bin, pane string
	extra     []string
	run       runFn
	lookup    func(string) (string, error)
	now       func() time.Time

	mu       sync.Mutex
	state    string
	message  string
	session  string
	model    string
	lastSig  string
	seq      uint64
	pending  *report
	closed   bool
	wake     chan struct{}
	done     chan struct{}
	released chan struct{}
}

// FromEnv returns a Reporter when running inside a herdr pane, else nil. It
// also returns nil under `go test`, so a developer's test run inside their own
// herdr pane never reports to it.
func FromEnv(opts Options) *Reporter {
	if opts.getenv == nil {
		opts.getenv = os.Getenv
	}
	underTest := testing.Testing()
	if opts.inTests != nil {
		underTest = *opts.inTests
	}
	if underTest || opts.getenv("HERDR_ENV") != "1" {
		return nil
	}
	bin, pane := opts.getenv("HERDR_BIN_PATH"), opts.getenv("HERDR_PANE_ID")
	if bin == "" || pane == "" {
		return nil
	}
	r := &Reporter{
		bin: bin, pane: pane, extra: opts.ResumeExtra,
		run: opts.run, lookup: opts.lookup, now: opts.now,
		wake: make(chan struct{}, 1), done: make(chan struct{}), released: make(chan struct{}),
	}
	if r.run == nil {
		r.run = execRun
	}
	if r.lookup == nil {
		r.lookup = exec.LookPath
	}
	if r.now == nil {
		r.now = time.Now
	}
	// A timestamp start keeps sequence numbers above any earlier run's in the
	// same pane, which herdr would otherwise ignore as stale.
	r.seq = uint64(r.now().UnixNano())
	go r.worker()
	r.set(StateIdle, "") // tell herdr an agent is here before the first turn
	return r
}

// Working reports that a turn (or another long job) is running.
func (r *Reporter) Working() { r.set(StateWorking, "") }

// Idle reports that yolo is waiting for the user.
func (r *Reporter) Idle() { r.set(StateIdle, "") }

// Blocked reports that yolo needs the user to decide something.
func (r *Reporter) Blocked(message string) { r.set(StateBlocked, message) }

// Session records the session that would be reopened after a herdr restart.
func (r *Reporter) Session(sessionID, modelRef string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.session, r.model = sessionID, modelRef
	state, message := r.state, r.message
	r.mu.Unlock()
	r.set(state, message)
}

func (r *Reporter) set(state, message string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.state, r.message = state, message
	resume := r.resumeArgvLocked()
	sig := state + "\x00" + message + "\x00" + r.session + "\x00" + strings.Join(resume, "\x00")
	if sig == r.lastSig {
		return // nothing new for herdr
	}
	r.lastSig = sig
	r.queueLocked(&report{state: state, message: message, session: r.session, resume: resume})
}

// resumeArgvLocked builds the command herdr should run to reopen this session,
// or nil when it cannot be expressed within herdr's rules.
func (r *Reporter) resumeArgvLocked() []string {
	if r.session == "" {
		return nil
	}
	if _, err := r.lookup("yolo"); err != nil {
		return nil // herdr runs a command found on PATH; ours is not there
	}
	argv := []string{"yolo", "--resume", r.session}
	if r.model != "" {
		argv = append(argv, "--model", r.model)
	}
	argv = append(argv, r.extra...)
	size := 0
	for _, a := range argv {
		size += len(a)
		if strings.ContainsAny(a, "'") || strings.IndexFunc(a, func(c rune) bool { return c < 0x20 || c == 0x7f }) >= 0 {
			return nil
		}
	}
	if len(argv) > maxResumeArgs || size > maxResumeSize {
		return nil
	}
	return argv
}

// queueLocked replaces whatever has not been sent yet: only the latest state
// matters, and a backlog of stale ones would only delay it.
func (r *Reporter) queueLocked(rep *report) {
	r.seq = max(r.seq+1, uint64(r.now().UnixNano()))
	rep.seq = r.seq
	r.pending = rep
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Reporter) worker() {
	defer close(r.done)
	for range r.wake {
		r.mu.Lock()
		rep := r.pending
		r.pending = nil
		r.mu.Unlock()
		if rep != nil {
			r.send(rep)
		}
	}
}

func (r *Reporter) send(rep *report) {
	ctx, cancel := context.WithTimeout(context.Background(), reportTimeout)
	defer cancel()
	_ = r.run(ctx, r.bin, r.args(rep)) // never let herdr trouble reach the user
}

func (r *Reporter) args(rep *report) []string {
	seq := strconv.FormatUint(rep.seq, 10)
	if rep.release {
		return []string{"pane", "release-agent", r.pane, "--source", source, "--agent", agentName, "--seq", seq}
	}
	args := []string{"pane", "report-agent", r.pane, "--source", source, "--agent", agentName, "--state", rep.state, "--seq", seq}
	if rep.message != "" {
		args = append(args, "--message", rep.message)
	}
	if rep.session != "" {
		args = append(args, "--agent-session-id", rep.session)
	}
	if len(rep.resume) > 0 {
		args = append(args, "--")
		args = append(args, rep.resume...)
	}
	return args
}

// Close releases the pane, as herdr asks when the user actually quits, and
// waits for it to be sent (or time out). Safe on nil and to call twice.
func (r *Reporter) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.seq = max(r.seq+1, uint64(r.now().UnixNano()))
	r.pending = &report{release: true, seq: r.seq}
	select { // make sure the worker wakes for the release before it sees the close
	case r.wake <- struct{}{}:
	default:
	}
	close(r.wake)
	r.mu.Unlock()
	select {
	case <-r.done:
	case <-time.After(reportTimeout + time.Second):
	}
}
