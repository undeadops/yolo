// Package permission implements the Approver used to gate mutating tools.
package permission

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/undeadops/yolo/internal/tools"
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

// Ask puts a question on the terminal. The reply is a number to pick an
// option, any other text as a typed answer, or nothing to skip.
func (p *Prompter) Ask(_ context.Context, question string, options []string) (tools.Answer, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Fprintf(p.out, "\n? %s\n", question)
	for i, o := range options {
		fmt.Fprintf(p.out, "  %d) %s\n", i+1, o)
	}
	if len(options) > 0 {
		fmt.Fprint(p.out, "Answer (a number, or type your own; empty to skip): ")
	} else {
		fmt.Fprint(p.out, "Answer (empty to skip): ")
	}
	line, err := p.in.ReadString('\n')
	reply := strings.TrimSpace(line)
	if err != nil && reply == "" {
		return tools.Answer{Dismissed: true}, nil
	}
	if reply == "" {
		return tools.Answer{Dismissed: true}, nil
	}
	if n, convErr := strconv.Atoi(reply); convErr == nil && n >= 1 && n <= len(options) {
		return tools.Answer{Text: options[n-1]}, nil
	}
	return tools.Answer{Text: reply}, nil
}
