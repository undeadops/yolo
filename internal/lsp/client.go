package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// diagnostic is one problem a server reported.
type diagnostic struct {
	Range struct {
		Start struct {
			Line      int `json:"line"`
			Character int `json:"character"`
		} `json:"start"`
	} `json:"range"`
	Severity int    `json:"severity"` // 1 error, 2 warning, 3 info, 4 hint
	Message  string `json:"message"`
	Source   string `json:"source"`
}

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// published is the latest diagnostics for a document and how many times the
// server has published for it.
type published struct {
	items []diagnostic
	count int
}

// client talks to one language server over stdio. It supports just what
// diagnostics need: initialize, document sync, and publishDiagnostics.
type client struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	wmu  sync.Mutex
	done chan struct{} // closed when the server's output ends

	mu      sync.Mutex
	nextID  int
	pending map[string]chan message
	diags   map[string]*published
	changed chan struct{} // closed and replaced whenever diagnostics arrive

	docMu sync.Mutex // one document change and wait at a time
	docs  map[string]int
}

func startClient(command []string, dir string) (*client, error) {
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = dir
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &client{
		cmd: cmd, in: in, done: make(chan struct{}),
		pending: map[string]chan message{}, diags: map[string]*published{},
		changed: make(chan struct{}), docs: map[string]int{},
	}
	go c.read(bufio.NewReader(out))
	go func() { _ = cmd.Wait() }()
	return c, nil
}

func (c *client) read(r *bufio.Reader) {
	defer close(c.done)
	for {
		msg, err := readMessage(r)
		if err != nil {
			return
		}
		switch {
		case msg.Method != "" && len(msg.ID) > 0:
			c.answer(msg)
		case msg.Method == "textDocument/publishDiagnostics":
			c.publish(msg.Params)
		case msg.Method == "":
			c.mu.Lock()
			ch := c.pending[string(msg.ID)]
			delete(c.pending, string(msg.ID))
			c.mu.Unlock()
			if ch != nil {
				ch <- msg
			}
		}
	}
}

func readMessage(r *bufio.Reader) (message, error) {
	length := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return message{}, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(k, "Content-Length") {
			length, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	if length < 0 {
		return message{}, errors.New("lsp: message without Content-Length")
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return message{}, err
	}
	var msg message
	return msg, json.Unmarshal(body, &msg)
}

// answer replies to a request the server sent us. We have no settings to give
// and nothing to register, so every answer is empty.
func (c *client) answer(msg message) {
	var result any
	if msg.Method == "workspace/configuration" {
		var p struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		result = make([]any, len(p.Items))
	}
	_ = c.write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
}

func (c *client) publish(params json.RawMessage) {
	var p struct {
		URI         string       `json:"uri"`
		Diagnostics []diagnostic `json:"diagnostics"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	c.mu.Lock()
	d := c.diags[p.URI]
	if d == nil {
		d = &published{}
		c.diags[p.URI] = d
	}
	d.items = p.Diagnostics
	d.count++
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
}

func (c *client) write(v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = fmt.Fprintf(c.in, "Content-Length: %d\r\n\r\n%s", len(body), body)
	return err
}

func (c *client) notify(method string, params any) error {
	return c.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := strconv.Itoa(c.nextID)
	ch := make(chan message, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	req := map[string]any{"jsonrpc": "2.0", "id": json.Number(id), "method": method, "params": params}
	if err := c.write(req); err != nil {
		return nil, err
	}
	select {
	case msg := <-ch:
		if msg.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, msg.Error.Message)
		}
		return msg.Result, nil
	case <-c.done:
		return nil, fmt.Errorf("%s: server exited", method)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *client) initialize(ctx context.Context, rootURI string) error {
	_, err := c.call(ctx, "initialize", map[string]any{
		"processId": nil,
		"rootUri":   rootURI,
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"synchronization":    map[string]any{"didSave": true},
				"publishDiagnostics": map[string]any{},
			},
			"workspace": map[string]any{"configuration": true, "workspaceFolders": true},
		},
		"workspaceFolders": []map[string]string{{"uri": rootURI, "name": "root"}},
	})
	if err != nil {
		return err
	}
	return c.notify("initialized", map[string]any{})
}

// check sends the document's text and returns what the server reports for it.
// It returns nil when the server publishes nothing new within wait: stale
// diagnostics are worse than none. After the first report it waits a moment
// for more, because servers often publish a quick pass and then the full one.
func (c *client) check(ctx context.Context, uri, languageID, text string, wait time.Duration) []diagnostic {
	c.docMu.Lock()
	defer c.docMu.Unlock()

	c.mu.Lock()
	before := 0
	if d := c.diags[uri]; d != nil {
		before = d.count
	}
	c.mu.Unlock()

	version, open := c.docs[uri]
	version++
	c.docs[uri] = version
	var err error
	if !open {
		err = c.notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
			"uri": uri, "languageId": languageID, "version": version, "text": text}})
	} else {
		err = c.notify("textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": version},
			"contentChanges": []map[string]string{{"text": text}}})
	}
	if err == nil {
		err = c.notify("textDocument/didSave", map[string]any{"textDocument": map[string]any{"uri": uri}})
	}
	if err != nil {
		return nil
	}

	deadline := time.After(wait)
	for { // wait for the server to publish something new for this document
		c.mu.Lock()
		count, changed := 0, c.changed
		if d := c.diags[uri]; d != nil {
			count = d.count
		}
		c.mu.Unlock()
		if count > before {
			break
		}
		select {
		case <-changed:
		case <-deadline:
			return nil
		case <-ctx.Done():
			return nil
		case <-c.done:
			return nil
		}
	}
	for { // then let a fuller report replace a quick first pass
		c.mu.Lock()
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
			continue
		case <-time.After(settleTime):
		case <-deadline:
		case <-ctx.Done():
		}
		break
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]diagnostic(nil), c.diags[uri].items...)
}

// settleTime is how long a first report waits for a better one.
var settleTime = 250 * time.Millisecond

func (c *client) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = c.call(ctx, "shutdown", nil)
	_ = c.notify("exit", nil)
	_ = c.in.Close()
	select {
	case <-c.done:
	case <-time.After(time.Second):
		_ = c.cmd.Process.Kill()
	}
}
