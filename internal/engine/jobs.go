package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"charm.land/fantasy"
)

// job is one sub-agent running in the background. report and failed are set
// before done is closed.
type job struct {
	id     string
	agent  string
	task   string
	done   chan struct{}
	cancel context.CancelFunc
	report string
	failed bool
	// delivered is set, under the board's lock, once the model has been given
	// the report (by await_agents or as a follow-up message).
	delivered bool
}

// jobBoard tracks the background sub-agents of an engine. The zero value works.
type jobBoard struct {
	mu   sync.Mutex
	seq  int
	jobs []*job
}

func (b *jobBoard) add(agent, task string, cancel context.CancelFunc) *job {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	j := &job{id: fmt.Sprintf("job%d", b.seq), agent: agent, task: task, done: make(chan struct{}), cancel: cancel}
	b.jobs = append(b.jobs, j)
	return j
}

func (j *job) finished() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// undelivered returns the jobs whose reports the model has not seen, running
// or not, restricted to ids when any are given.
func (b *jobBoard) undelivered(ids []string) []*job {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*job
	for _, j := range b.jobs {
		if j.delivered {
			continue
		}
		if len(ids) > 0 && !contains(ids, j.id) {
			continue
		}
		out = append(out, j)
	}
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// take marks the finished jobs among js as delivered and returns them.
func (b *jobBoard) take(js []*job) []*job {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*job
	for _, j := range js {
		if j.finished() && !j.delivered {
			j.delivered = true
			out = append(out, j)
		}
	}
	return out
}

// unfinished returns the jobs still working, delivered or not.
func (b *jobBoard) unfinished() []*job {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*job
	for _, j := range b.jobs {
		if !j.finished() {
			out = append(out, j)
		}
	}
	return out
}

// running is how many background agents have not finished.
func (b *jobBoard) running() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, j := range b.jobs {
		if !j.finished() {
			n++
		}
	}
	return n
}

// cancelAll stops every running job. Their reports are dropped: the user
// stopped them, so there is nothing to tell the model.
func (b *jobBoard) cancelAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, j := range b.jobs {
		if !j.finished() {
			j.delivered = true
			j.cancel()
		}
	}
}

// formatJob is one job's report as the model reads it.
func formatJob(j *job) string {
	state := ""
	if j.failed {
		state = ", failed"
	}
	return fmt.Sprintf("[%s: %s%s]\n%s", j.id, j.agent, state, j.report)
}

// waitFor blocks until every job in js has finished or ctx ends.
func waitFor(ctx context.Context, js []*job) error {
	for _, j := range js {
		select {
		case <-j.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// RunningAgents is how many background sub-agents are still working.
func (e *Engine) RunningAgents() int { return e.board.running() }

// CancelAgents stops every background sub-agent.
func (e *Engine) CancelAgents() { e.board.cancelAll() }

// WaitAgents blocks until every background sub-agent has finished or ctx ends.
func (e *Engine) WaitAgents(ctx context.Context) error {
	return waitFor(ctx, e.board.unfinished())
}

// TakeReports returns the finished background reports the model has not seen,
// as one message, and marks them seen. ok is false when there are none.
func (e *Engine) TakeReports() (message string, ok bool) {
	taken := e.board.take(e.board.undelivered(nil))
	if len(taken) == 0 {
		return "", false
	}
	parts := make([]string, len(taken))
	for i, j := range taken {
		parts[i] = formatJob(j)
	}
	return "Background agents finished while you were working:\n\n" + strings.Join(parts, "\n\n"), true
}

type awaitInput struct {
	Jobs []string `json:"jobs,omitempty" description:"Job ids to collect, such as job1. Default: every job whose report you have not read."`
	Wait *bool    `json:"wait,omitempty" description:"Wait for the jobs to finish (default true). With false, return only the reports that are ready."`
}

// awaitTool lets the model collect background reports.
func (e *Engine) awaitTool() fantasy.AgentTool {
	return fantasy.NewAgentTool("await_agents",
		"Collect the reports of background sub-agents started with delegate. By default it waits for them to finish.",
		func(ctx context.Context, in awaitInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			js := e.board.undelivered(in.Jobs)
			if len(js) == 0 {
				return fantasy.NewTextResponse("No background agents are waiting to be collected."), nil
			}
			if in.Wait == nil || *in.Wait {
				if err := waitFor(ctx, js); err != nil {
					return fantasy.ToolResponse{}, err
				}
			}
			var parts []string
			for _, j := range e.board.take(js) {
				parts = append(parts, formatJob(j))
			}
			for _, j := range js {
				if !j.finished() {
					parts = append(parts, fmt.Sprintf("[%s: %s] still working", j.id, j.agent))
				}
			}
			return fantasy.NewTextResponse(strings.Join(parts, "\n\n")), nil
		})
}
