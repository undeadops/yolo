package herdr

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadops/yolo/internal/tools"
)

// fakeHerdr records every call the reporter makes to the herdr binary.
type fakeHerdr struct {
	mu    sync.Mutex
	bins  []string
	calls [][]string
	block chan struct{} // when set, each call waits for it to be closed
	err   error
	hang  bool // wait for the context instead of returning
}

func (f *fakeHerdr) run(ctx context.Context, bin string, args []string) error {
	f.mu.Lock()
	f.bins = append(f.bins, bin)
	f.calls = append(f.calls, args)
	block, err, hang := f.block, f.err, f.hang
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if block != nil {
		<-block
	}
	return err
}

func (f *fakeHerdr) snapshot() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.calls...)
}

func (f *fakeHerdr) waitFor(t *testing.T, n int) [][]string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c := f.snapshot(); len(c) >= n {
			return c
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("expected %d calls to herdr, got %d: %v", n, len(f.snapshot()), f.snapshot())
	return nil
}

func env(extra map[string]string) func(string) string {
	vars := map[string]string{"HERDR_ENV": "1", "HERDR_PANE_ID": "w1:p1", "HERDR_BIN_PATH": "/opt/herdr"}
	for k, v := range extra {
		vars[k] = v
	}
	return func(k string) string { return vars[k] }
}

var notUnderTest = false

func onPath(string) (string, error)  { return "/usr/local/bin/yolo", nil }
func offPath(string) (string, error) { return "", errors.New("not found") }

func newReporter(t *testing.T, f *fakeHerdr, opts Options) *Reporter {
	t.Helper()
	if opts.getenv == nil {
		opts.getenv = env(nil)
	}
	opts.run = f.run
	opts.inTests = &notUnderTest
	if opts.lookup == nil {
		opts.lookup = onPath
	}
	if opts.now == nil {
		opts.now = func() time.Time { return time.Unix(1_000_000, 0) } // a frozen clock
	}
	r := FromEnv(opts)
	if r == nil {
		t.Fatal("expected a reporter")
	}
	t.Cleanup(r.Close)
	return r
}

func flag(args []string, name string) (string, bool) {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

func TestOnlyReportsInsideAHerdrPane(t *testing.T) {
	f := &fakeHerdr{}
	for name, getenv := range map[string]func(string) string{
		"no herdr":  env(map[string]string{"HERDR_ENV": ""}),
		"env not 1": env(map[string]string{"HERDR_ENV": "0"}),
		"no pane":   env(map[string]string{"HERDR_PANE_ID": ""}),
		"no binary": env(map[string]string{"HERDR_BIN_PATH": ""}),
	} {
		if r := FromEnv(Options{getenv: getenv, run: f.run, inTests: &notUnderTest}); r != nil {
			t.Errorf("%s: should not report", name)
		}
	}
	// A test run inside someone's own herdr pane must never report to it.
	if r := FromEnv(Options{getenv: env(nil), run: f.run}); r != nil {
		t.Fatal("under go test the reporter must stay off")
	}
	time.Sleep(20 * time.Millisecond)
	if len(f.snapshot()) != 0 {
		t.Fatal("nothing should have been sent")
	}
}

func TestNilReporterIsHarmless(t *testing.T) {
	var r *Reporter
	r.Working()
	r.Idle()
	r.Blocked("x")
	r.Session("id", "m")
	r.Close()
	inner := approverFunc(func() (bool, error) { return true, nil })
	if r.Approver(inner) == nil {
		t.Fatal("a nil reporter hands the approver back unchanged")
	}
}

type approverFunc func() (bool, error)

func (f approverFunc) Approve(context.Context, string, string) (bool, error) { return f() }

func TestFirstReportIsIdleWithTheDocumentedArguments(t *testing.T) {
	f := &fakeHerdr{}
	newReporter(t, f, Options{})
	call := f.waitFor(t, 1)[0]
	if f.bins[0] != "/opt/herdr" {
		t.Fatalf("binary = %s", f.bins[0])
	}
	want := []string{"pane", "report-agent", "w1:p1", "--source", "yolo", "--agent", "yolo", "--state", "idle"}
	if strings.Join(call[:9], " ") != strings.Join(want, " ") {
		t.Fatalf("args = %v", call)
	}
	if _, err := strconv.ParseUint(mustFlag(t, call, "--seq"), 10, 64); err != nil {
		t.Fatalf("--seq must be a number: %v", err)
	}
	for _, absent := range []string{"--message", "--agent-session-id", "--"} {
		if _, ok := flag(call, absent); ok {
			t.Errorf("%s should be absent from the first report", absent)
		}
	}
}

func mustFlag(t *testing.T, args []string, name string) string {
	t.Helper()
	v, ok := flag(args, name)
	if !ok {
		t.Fatalf("%s missing from %v", name, args)
	}
	return v
}

func TestStateChangesAreReportedOnceEach(t *testing.T) {
	f := &fakeHerdr{}
	r := newReporter(t, f, Options{})
	f.waitFor(t, 1)
	steps := []struct {
		do    func()
		state string
		msg   string
	}{
		{r.Working, "working", ""},
		{func() { r.Blocked("approve bash") }, "blocked", "approve bash"},
		{r.Idle, "idle", ""},
	}
	for i, s := range steps {
		s.do()
		calls := f.waitFor(t, i+2)
		call := calls[i+1]
		if mustFlag(t, call, "--state") != s.state {
			t.Fatalf("step %d: %v", i, call)
		}
		got, has := flag(call, "--message")
		if s.msg == "" && has || s.msg != "" && got != s.msg {
			t.Fatalf("step %d message = %q %v", i, got, has)
		}
	}
	// Repeating the current state sends nothing.
	r.Idle()
	r.Idle()
	time.Sleep(30 * time.Millisecond)
	if n := len(f.snapshot()); n != 4 {
		t.Fatalf("calls = %d, want 4 (idle, working, blocked, idle)", n)
	}
}

func TestSequenceNumbersOnlyGoUp(t *testing.T) {
	f := &fakeHerdr{}
	r := newReporter(t, f, Options{}) // the clock never moves
	f.waitFor(t, 1)
	for i, fn := range []func(){r.Working, r.Idle, r.Working, r.Idle} {
		fn()
		f.waitFor(t, i+2)
	}
	r.Close()
	var last uint64
	for i, call := range f.snapshot() {
		seq, err := strconv.ParseUint(mustFlag(t, call, "--seq"), 10, 64)
		if err != nil || seq <= last {
			t.Fatalf("call %d: seq %d after %d (%v)", i, seq, last, call)
		}
		last = seq
	}
}

func TestOnlyTheLatestStateIsSentWhenHerdrIsSlow(t *testing.T) {
	f := &fakeHerdr{block: make(chan struct{})}
	r := newReporter(t, f, Options{})
	f.waitFor(t, 1) // the first report is now stuck inside herdr
	r.Working()
	r.Blocked("a")
	r.Idle()
	r.Working() // the one that matters
	close(f.block)

	calls := f.waitFor(t, 2)
	time.Sleep(50 * time.Millisecond)
	calls = f.snapshot()
	if len(calls) != 2 || mustFlag(t, calls[1], "--state") != "working" {
		t.Fatalf("stale states must be dropped, got %v", calls)
	}
}

func TestSessionAddsAResumeCommand(t *testing.T) {
	f := &fakeHerdr{}
	r := newReporter(t, f, Options{ResumeExtra: []string{"--config", "/x/yolo.json", "--yes"}})
	f.waitFor(t, 1)
	r.Working()
	f.waitFor(t, 2)
	r.Session("ab12cd34", "omlx/Qwen3-Coder")
	call := f.waitFor(t, 3)[2]

	if mustFlag(t, call, "--state") != "working" {
		t.Fatalf("a session report keeps the current state: %v", call)
	}
	if mustFlag(t, call, "--agent-session-id") != "ab12cd34" {
		t.Fatalf("args = %v", call)
	}
	idx := -1
	for i, a := range call {
		if a == "--" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("resume command missing: %v", call)
	}
	got := strings.Join(call[idx+1:], " ")
	if got != "yolo --resume ab12cd34 --model omlx/Qwen3-Coder --config /x/yolo.json --yes" {
		t.Fatalf("resume command = %q", got)
	}

	// A new model is a new resume command; the same one again is not re-sent.
	r.Session("ab12cd34", "claude/opus")
	call = f.waitFor(t, 4)[3]
	if !strings.Contains(strings.Join(call, " "), "--model claude/opus") {
		t.Fatalf("args = %v", call)
	}
	r.Session("ab12cd34", "claude/opus")
	time.Sleep(30 * time.Millisecond)
	if len(f.snapshot()) != 4 {
		t.Fatal("an unchanged session must not be re-sent")
	}
}

func TestResumeIsOmittedWhenHerdrWouldRejectIt(t *testing.T) {
	for name, c := range map[string]struct {
		model  string
		lookup func(string) (string, error)
	}{
		"apostrophe in an argument": {"o'neil/model", onPath},
		"control character":         {"a\nb/model", onPath},
		"yolo not on PATH":          {"omlx/m", offPath},
	} {
		f := &fakeHerdr{}
		r := newReporter(t, f, Options{lookup: c.lookup})
		f.waitFor(t, 1)
		r.Session("abc", c.model)
		call := f.waitFor(t, 2)[1]
		if _, has := flag(call, "--"); has || containsArg(call, "--") {
			t.Errorf("%s: no resume command should be sent: %v", name, call)
		}
		if mustFlag(t, call, "--agent-session-id") != "abc" {
			t.Errorf("%s: the session id is still useful: %v", name, call)
		}
	}
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func TestCloseReleasesThePane(t *testing.T) {
	f := &fakeHerdr{}
	r := newReporter(t, f, Options{})
	f.waitFor(t, 1)
	r.Working()
	f.waitFor(t, 2)
	r.Close()
	calls := f.snapshot()
	last := calls[len(calls)-1]
	if last[1] != "release-agent" || last[2] != "w1:p1" || mustFlag(t, last, "--source") != "yolo" || mustFlag(t, last, "--agent") != "yolo" {
		t.Fatalf("release = %v", last)
	}
	if _, has := flag(last, "--state"); has {
		t.Fatal("a release carries no state")
	}
	prev, _ := strconv.ParseUint(mustFlag(t, calls[len(calls)-2], "--seq"), 10, 64)
	if seq, _ := strconv.ParseUint(mustFlag(t, last, "--seq"), 10, 64); seq <= prev {
		t.Fatalf("release seq %d must be above %d", seq, prev)
	}

	r.Close() // twice is fine
	r.Working()
	time.Sleep(30 * time.Millisecond)
	if len(f.snapshot()) != len(calls) {
		t.Fatal("nothing is reported after the release")
	}
}

func TestHerdrFailuresNeverReachTheCaller(t *testing.T) {
	f := &fakeHerdr{err: errors.New("herdr is gone")}
	r := newReporter(t, f, Options{})
	r.Working()
	r.Idle()
	f.waitFor(t, 1)
	r.Close()

	defer func(d time.Duration) { reportTimeout = d }(reportTimeout)
	reportTimeout = 40 * time.Millisecond
	hung := &fakeHerdr{hang: true}
	r2 := newReporter(t, hung, Options{})
	hung.waitFor(t, 1)
	start := time.Now()
	r2.Close() // the stuck call is cut off by its timeout
	if time.Since(start) > 2*time.Second {
		t.Fatal("Close must not wait on a hung herdr")
	}
}

type fixedAsker struct{ answer tools.Answer }

func (a fixedAsker) Ask(context.Context, string, []string) (tools.Answer, error) {
	return a.answer, nil
}

func TestPromptsMarkThePaneBlockedUntilAnswered(t *testing.T) {
	f := &fakeHerdr{}
	r := newReporter(t, f, Options{})
	f.waitFor(t, 1)
	r.Working()
	f.waitFor(t, 2)

	var duringState string
	inner := approverFunc(func() (bool, error) {
		time.Sleep(60 * time.Millisecond) // let the report go out
		calls := f.snapshot()
		duringState = mustFlag(t, calls[len(calls)-1], "--state")
		return false, nil
	})
	ok, err := r.Approver(inner).Approve(context.Background(), "bash", "ls")
	if ok || err != nil {
		t.Fatalf("the answer must pass through: %v %v", ok, err)
	}
	if duringState != "blocked" {
		t.Fatalf("while the prompt was open the pane was %q", duringState)
	}
	calls := f.waitFor(t, 4)
	if mustFlag(t, calls[2], "--message") != "approve bash" {
		t.Fatalf("blocked report = %v", calls[2])
	}
	if mustFlag(t, calls[3], "--state") != "working" {
		t.Fatalf("answered: %v", calls[3])
	}

	// A denied or failed prompt also returns to working, and questions work the same.
	if _, err := r.Approver(approverFunc(func() (bool, error) { return false, errors.New("cancelled") })).Approve(context.Background(), "write_file", ""); err == nil {
		t.Fatal("the error must pass through")
	}
	ans, _ := r.Asker(fixedAsker{tools.Answer{Text: "blue"}}).Ask(context.Background(), "colour?", nil)
	if ans.Text != "blue" {
		t.Fatalf("answer = %+v", ans)
	}
	time.Sleep(60 * time.Millisecond)
	calls = f.snapshot()
	if mustFlag(t, calls[len(calls)-1], "--state") != "working" {
		t.Fatalf("after the question the pane should be working: %v", calls[len(calls)-1])
	}
}

func TestConcurrentUseIsSafe(t *testing.T) {
	f := &fakeHerdr{}
	r := newReporter(t, f, Options{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				r.Working()
				r.Blocked("x")
				r.Session("s"+strconv.Itoa(i), "m")
				r.Idle()
			}
		}(i)
	}
	wg.Wait()
	r.Close()
}
