package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/session"
	"github.com/undeadops/yolo/internal/tools"
	"github.com/undeadops/yolo/internal/tui"
)

func sse(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, c := range chunks {
		fmt.Fprintf(w, "data: %s\n\n", c)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// fakeLocal streams a read_file tool call first, then streams "done" once the
// tool result shows up in the request.
func fakeLocal(sawResult *bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "hello-from-file") {
			*sawResult = true
			sse(w,
				`{"id":"2","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"do"}}]}`,
				`{"id":"2","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"ne"},"finish_reason":"stop"}]}`,
			)
			return
		}
		sse(w,
			`{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"testdata/hello.txt\"}"}}]}}]}`,
			`{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		)
	}))
}

func newEnv(t *testing.T, srvURL string) (*config.Config, *tools.Workspace, *session.Store) {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // keep the real ~/.claude and ~/.config out of tests
	cfg := &config.Config{Provider: map[string]config.Provider{
		"fake": {Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srvURL}},
	}}
	store, err := session.Open(filepath.Join(t.TempDir(), "yolo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return cfg, &tools.Workspace{Root: "."}, store
}

func TestStreamingToolLoop(t *testing.T) {
	var sawResult bool
	srv := fakeLocal(&sawResult)
	defer srv.Close()
	cfg, ws, store := newEnv(t, srv.URL)

	var out, status bytes.Buffer
	o := options{modelRef: "fake/m", prompt: "read the file"}
	if err := run(&out, &status, cfg, ws, store, nil, nil, o); err != nil {
		t.Fatal(err)
	}
	if !sawResult {
		t.Fatal("tool result never reached the model")
	}
	if got := strings.TrimSpace(out.String()); got != "done" {
		t.Fatalf("streamed output = %q", got)
	}
	if !strings.Contains(status.String(), "[tool] read_file") {
		t.Fatalf("status = %q", status.String())
	}
}

// echoServer streams a fixed answer and records every request body.
func echoServer(bodies *[]string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet { // the model-info lookup
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		*bodies = append(*bodies, string(body))
		sse(w,
			`{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`,
		)
	}))
}

func TestContinueSendsHistoryAndSwitchesModel(t *testing.T) {
	var bodies []string
	srv := echoServer(&bodies)
	defer srv.Close()
	cfg, ws, store := newEnv(t, srv.URL)
	var out, status bytes.Buffer

	if err := run(&out, &status, cfg, ws, store, nil, nil, options{modelRef: "fake/first", prompt: "remember-the-walrus"}); err != nil {
		t.Fatal(err)
	}
	status.Reset()
	if err := run(&out, &status, cfg, ws, store, nil, nil, options{resume: true, modelRef: "fake/second", prompt: "what now"}); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[1], "remember-the-walrus") || !strings.Contains(bodies[1], `"model":"second"`) {
		t.Fatalf("second request did not carry history and new model: %q", bodies)
	}
	if !strings.Contains(status.String(), "fake/first -> fake/second") {
		t.Fatalf("status = %q", status.String())
	}
	infos, _ := store.List(10)
	if len(infos) != 1 || infos[0].Model != "fake/second" {
		t.Fatalf("expected one session on the new model, got %+v", infos)
	}
}

func TestResumeWithoutFlagUsesSessionModelAndFreshWhenNone(t *testing.T) {
	var bodies []string
	srv := echoServer(&bodies)
	defer srv.Close()
	cfg, ws, store := newEnv(t, srv.URL)
	cfg.Model = "fake/default"
	var out, status bytes.Buffer

	// -c with nothing to resume starts a new session on the config default.
	if err := run(&out, &status, cfg, ws, store, nil, nil, options{resume: true, prompt: "one"}); err != nil {
		t.Fatal(err)
	}
	if err := run(&out, &status, cfg, ws, store, nil, nil, options{modelRef: "fake/other", prompt: "two"}); err != nil {
		t.Fatal(err)
	}
	// A new run without -c is a new session and must not see earlier history.
	if strings.Contains(bodies[1], `"one"`) {
		t.Fatalf("fresh run leaked history: %s", bodies[1])
	}
	if infos, _ := store.List(10); len(infos) != 2 {
		t.Fatalf("want 2 sessions, got %d", len(infos))
	}
}

func TestLoadImages(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "a.png")
	var buf bytes.Buffer
	png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 4, 4)))
	os.WriteFile(good, buf.Bytes(), 0o644)
	bad := filepath.Join(dir, "b.png")
	os.WriteFile(bad, []byte("not an image"), 0o644)

	parts, err := loadImages([]string{good})
	if err != nil || len(parts) != 1 || parts[0].MediaType != "image/png" || parts[0].Filename != "a.png" {
		t.Fatalf("parts = %+v %v", parts, err)
	}
	if _, err := loadImages([]string{bad}); err == nil || !strings.Contains(err.Error(), "b.png") {
		t.Fatalf("a bad file should be named in the error: %v", err)
	}
	if _, err := loadImages([]string{filepath.Join(dir, "missing.png")}); err == nil {
		t.Fatal("missing file")
	}
	if parts, err := loadImages(nil); err != nil || parts != nil {
		t.Fatalf("no images: %v %v", parts, err)
	}
}

func TestImageFlagNeedsAPrompt(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "yolo.json")
	os.WriteFile(cfgPath, []byte(`{}`), 0o600)
	t.Setenv("XDG_DATA_HOME", dir)
	if err := execute(options{configPath: cfgPath, images: stringList{"x.png"}}); err == nil || !strings.Contains(err.Error(), "--image needs a prompt") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveModelPrefersWhatTheServerAlreadyLoaded(t *testing.T) {
	statusSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models/status" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"models":[{"id":"cold","loaded":false},` +
			`{"id":"warm","loaded":true,"last_access":10},` +
			`{"id":"hot","loaded":true,"last_access":20}]}`))
	}))
	defer statusSrv.Close()

	cfg := &config.Config{Provider: map[string]config.Provider{
		"fake": {Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: statusSrv.URL + "/v1"}},
	}}
	cfg.Model = "fake/default"

	// -model is intent: it wins even when the server already has another model.
	if got := resolveModel(cfg, "fake/asked", ""); got != "fake/asked" {
		t.Fatalf("flag model = %q", got)
	}

	p := cfg.Provider["fake"]
	p.Options.PreferLoaded = true
	cfg.Provider["fake"] = p
	if got := resolveModel(cfg, "", ""); got != "fake/hot" { // most recently used wins over the default
		t.Fatalf("prefer-loaded = %q, want fake/hot", got)
	}
	if got := resolveModel(cfg, "", "fake/session"); got != "fake/hot" { // and the session's
		t.Fatalf("prefer-loaded vs session = %q", got)
	}

	// A server that does not answer falls back quietly.
	p.Options.BaseURL += "/nope"
	cfg.Provider["fake"] = p
	if got := resolveModel(cfg, "", ""); got != "fake/default" {
		t.Fatalf("quiet server = %q", got)
	}
	p.Options.BaseURL = statusSrv.URL + "/v1"
	cfg.Provider["fake"] = p

	p.Options.PreferLoaded = false
	cfg.Provider["fake"] = p
	if got := resolveModel(cfg, "", ""); got != "fake/default" {
		t.Fatalf("without prefer-loaded = %q", got)
	}

	// Nothing at all stays empty.
	if got := resolveModel(&config.Config{}, "", ""); got != "" {
		t.Fatalf("no config, no session: %q", got)
	}
}

func TestResumeFlagsCarryOptionsThatShapeTheSession(t *testing.T) {
	for _, c := range []struct {
		config string
		yes    bool
		want   string
	}{
		{"", false, ""},
		{"/x/yolo.json", false, "--config /x/yolo.json"},
		{"", true, "--yes"},
		{"/x/yolo.json", true, "--config /x/yolo.json --yes"},
	} {
		if got := strings.Join(resumeFlags(c.config, c.yes), " "); got != c.want {
			t.Errorf("resumeFlags(%q, %v) = %q, want %q", c.config, c.yes, got, c.want)
		}
	}
}

func TestResumeCommandAndFarewell(t *testing.T) {
	if got := resumeCommand("ab12cd34", ""); got != "yolo --resume ab12cd34" {
		t.Fatalf("got %q", got)
	}
	if got := resumeCommand("ab12cd34", "/x/yolo.json"); got != "yolo --resume ab12cd34 --config /x/yolo.json" {
		t.Fatalf("a custom config must be carried over, got %q", got)
	}

	store, err := session.Open(filepath.Join(t.TempDir(), "yolo.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, _ := store.Create("fake/m", "/w", "Fix the flaky test")

	var out bytes.Buffer
	printFarewell(&out, store, tui.Exit{SessionID: id, ModelRef: "fake/m"}, "")
	for _, want := range []string{"Fix the flaky test", "yolo --resume " + id, "▄▄▄█ ▀▀▀▀ ▀▀▀▀ ▀▀▀▀"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("banner missing %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "\x1b[") {
		t.Fatal("not a terminal, so no colour")
	}

	out.Reset()
	printFarewell(&out, store, tui.Exit{}, "")
	if strings.Contains(out.String(), "Session") || !strings.Contains(out.String(), "▄▄▄█") {
		t.Fatalf("with no session only the art shows:\n%s", out.String())
	}
	out.Reset()
	printFarewell(&out, store, tui.Exit{SessionID: "gone"}, "")
	if strings.Contains(out.String(), "Session") {
		t.Fatal("an unknown session shows no session line")
	}
}

// A one-shot run that delegates and ends its turn without waiting still gets
// the sub-agent's report: yolo waits for it and sends it back as a follow-up.
func TestOneShotSendsBackgroundReportsBackToTheModel(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		say := func(s string) {
			sse(w, fmt.Sprintf(`{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, s))
		}
		switch {
		case strings.Contains(body, "sub-agent named"):
			time.Sleep(150 * time.Millisecond)
			say("the answer is 42")
		case strings.Contains(body, "Background agents finished"):
			say("the sub-agent says 42")
		case strings.Contains(body, `"role":"tool"`):
			say("started, will report later")
		default:
			sse(w,
				`{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"delegate","arguments":"{\"task\":\"find it\"}"}}]}}]}`,
				`{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
			)
		}
	}))
	defer srv.Close()
	cfg, ws, store := newEnv(t, srv.URL)
	cfg.Agents = map[string]config.Agent{"finder": {Model: "fake/other", Trust: true}}
	ws.Approver = allowAll{}

	var out, status bytes.Buffer
	if err := run(&out, &status, cfg, ws, store, nil, nil, options{modelRef: "fake/m", prompt: "find it"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "started, will report later") || !strings.Contains(got, "the sub-agent says 42") {
		t.Fatalf("both turns should be printed: %q", got)
	}
	if !strings.Contains(status.String(), "background agents finished") {
		t.Fatalf("status = %q", status.String())
	}
	mu.Lock()
	defer mu.Unlock()
	last := bodies[len(bodies)-1]
	if !strings.Contains(last, "the answer is 42") || !strings.Contains(last, "find it") {
		t.Fatalf("the follow-up carries the report and keeps the session: %.400s", last)
	}
}

type allowAll struct{}

func (allowAll) Approve(context.Context, string, string) (bool, error) { return true, nil }
