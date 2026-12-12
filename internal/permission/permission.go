// Package permission implements the Approver used to gate mutating tools.
package permission

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
)

// AllowAll approves everything (the -yes flag).
type AllowAll struct{}

func (AllowAll) Approve(context.Context, string, string) (bool, error) { return true, nil }

// Prompter asks on a terminal. Answering "a" approves that action name for
// the rest of the session.
type Prompter struct {
	mu      sync.Mutex
	in      *bufio.Reader
	out     io.Writer
	allowed map[string]bool
}

func NewPrompter(in io.Reader, out io.Writer) *Prompter {
	return &Prompter{in: bufio.NewReader(in), out: out, allowed: map[string]bool{}}
}

func (p *Prompter) Approve(_ context.Context, action, detail string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.allowed[action] {
		return true, nil
	}
	fmt.Fprintf(p.out, "\nallow %s?\n%s\n[y]es / [n]o / [a]lways this session: ", action, detail)
	line, err := p.in.ReadString('\n')
	if err != nil && line == "" {
		return false, nil
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	case "a", "always":
		p.allowed[action] = true
		return true, nil
	}
	return false, nil
}
