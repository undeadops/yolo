package engine

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/instructions"
	"github.com/undeadops/yolo/internal/local"
	"github.com/undeadops/yolo/internal/tools"
)

// delegateRetries is small because the model is waiting on the report; tests
// set it to 0.
var delegateRetries = 1

const (
	delegateDefaultSteps = 20
	delegateTimeout      = 10 * time.Minute
)

// delegates returns the configured sub-agents: every agent except the consultant.
func (e *Engine) delegates() map[string]config.Agent {
	out := map[string]config.Agent{}
	for name, a := range e.Config.Agents {
		if name != config.ConsultAgent && a.Model != "" {
			out[name] = a
		}
	}
	return out
}

func sortedNames(agents map[string]config.Agent) []string {
	names := make([]string, 0, len(agents))
	for name := range agents {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func toolsLabel(a config.Agent) string {
	if a.Tools == config.ToolsAll {
		return "read, write and shell tools"
	}
	return "read-only tools"
}

// delegateHint tells the model what sub-agents exist and when to use them.
func (e *Engine) delegateHint() string {
	agents := e.delegates()
	var b strings.Builder
	b.WriteString("You can hand self-contained tasks to sub-agents with the delegate tool. They work in a fresh context, with their own model and tools, and return a report, which keeps your own context small. Good for exploring or searching many files. They run in the background: start several, keep working, then call await_agents to collect their reports. Give a complete task: they know nothing of this conversation and cannot ask the user questions.\nAgents:")
	for _, name := range sortedNames(agents) {
		a := agents[name]
		fmt.Fprintf(&b, "\n- %s (%s, %s)", name, a.Model, toolsLabel(a))
		if a.Description != "" {
			b.WriteString(": " + a.Description)
		}
	}
	return b.String()
}

type delegateInput struct {
	Agent   string `json:"agent,omitempty" description:"Which agent to use. Required when more than one is configured."`
	Task    string `json:"task" description:"A complete, self-contained task. The agent knows nothing about this conversation."`
	Context string `json:"context,omitempty" description:"Facts, file paths or constraints the agent needs."`
}

// prefixApprover forwards approvals to the parent's approver, marking which
// sub-agent is asking. A nil inner approver denies.
type prefixApprover struct {
	inner  tools.Approver
	prefix string
}

func (p prefixApprover) Approve(ctx context.Context, action, detail string) (bool, error) {
	if p.inner == nil {
		return false, nil
	}
	return p.inner.Approve(ctx, action, p.prefix+detail)
}

// delegateTool builds the delegate tool for one turn.
func (e *Engine) delegateTool(st turnState, ev Events) fantasy.AgentTool {
	agents := e.delegates()
	names := sortedNames(agents)
	desc := "Hand a self-contained task to a sub-agent. It works in the background in a fresh context, so give it everything it needs. This returns at once with a job id; collect the report with await_agents."
	return fantasy.NewAgentTool("delegate", desc, func(ctx context.Context, in delegateInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		name := strings.TrimSpace(in.Agent)
		switch {
		case name == "" && len(names) == 1:
			name = names[0]
		case name == "":
			return fantasy.NewTextErrorResponse("agent is required; choose one of: " + strings.Join(names, ", ")), nil
		}
		agent, ok := agents[name]
		if !ok {
			return fantasy.NewTextErrorResponse(fmt.Sprintf("no agent named %q; choose one of: %s", name, strings.Join(names, ", "))), nil
		}
		task := strings.TrimSpace(in.Task)
		if task == "" {
			return fantasy.NewTextErrorResponse("task must not be empty"), nil
		}

		if NeedsApproval(agent, st.modelRef) {
			detail := fmt.Sprintf("%s (%s, %s): %s", name, agent.Model, toolsLabel(agent), shorten(task, 80))
			ok, err := st.approve(ctx, "delegate:"+name, detail)
			if err != nil {
				return fantasy.ToolResponse{}, err
			}
			if !ok {
				return fantasy.NewTextErrorResponse("permission denied by user"), nil
			}
		}
		j := e.startJob(name, agent, st, task, strings.TrimSpace(in.Context), ev)
		return fantasy.NewTextResponse(fmt.Sprintf("Started %s (%s) in the background as %s. Keep working, then call await_agents to collect its report.", name, agent.Model, j.id)), nil
	})
}

// startJob runs a sub-agent in the background. It outlives the turn that
// started it, so it is cancelled by CancelAgents or its own timeout, not by
// the turn's context.
func (e *Engine) startJob(name string, agent config.Agent, st turnState, task, extra string, ev Events) *job {
	ctx, cancel := context.WithCancel(context.Background())
	j := e.board.add(name, task, cancel)
	go func() {
		defer cancel()
		report, err := e.runSubAgent(ctx, name, agent, st, task, extra, ev)
		switch {
		case err != nil:
			j.failed = true
			j.report = fmt.Sprintf("the %s agent failed: %s", name, firstLine(err.Error()))
		default:
			j.report = st.ws.Truncate(report)
		}
		close(j.done)
		if e.AgentDone != nil {
			e.AgentDone()
		}
	}()
	return j
}

func subAgentHint(name string, a config.Agent) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are a sub-agent named %s, working for another assistant, not directly for the user. Complete the task you are given with your tools, then reply with a concise report: what you found or did, with exact file paths and line numbers. The reader cannot see your tool calls or the files you read, so state every fact they need. You cannot ask questions: make reasonable assumptions and say what you assumed.", name)
	if a.Tools != config.ToolsAll {
		b.WriteString(" Your tools only read; you cannot change anything.")
	}
	if a.Prompt != "" {
		b.WriteString("\n\n" + a.Prompt)
	}
	return b.String()
}

// runSubAgent runs a nested agent to completion and returns its report. The
// sub-agent has no history, no ask_user, and none of the consult, delegate or
// MCP tools, so it cannot recurse or reach the user directly.
func (e *Engine) runSubAgent(ctx context.Context, name string, agent config.Agent, st turnState, task, extra string, ev Events) (string, error) {
	model, err := e.languageModel(ctx, agent.Model)
	if err != nil {
		return "", err
	}
	providerID, modelID, _ := config.ParseModelRef(agent.Model)
	hints := e.Config.ModelHints(providerID, modelID)

	sub := *st.ws
	sub.Asker = nil
	sub.Seen = tools.NewSeenFiles() // the sub-agent must read what it overwrites
	sub.MaxOutput = hints.ToolOutputBytes
	sub.Approver = prefixApprover{inner: st.ws.Approver, prefix: "[" + name + "] "}
	subTools := sub.ReadOnly()
	if agent.Tools == config.ToolsAll {
		subTools = append(subTools, sub.Mutating()...)
	}
	steps := agent.MaxSteps
	if steps <= 0 {
		steps = hints.MaxSteps
	}
	if steps <= 0 {
		steps = delegateDefaultSteps
	}

	prompt := task
	if extra != "" {
		prompt += "\n\nContext from the assistant:\n" + extra
	}
	ctx, cancel := context.WithTimeout(ctx, delegateTimeout)
	defer cancel()
	a := fantasy.NewAgent(model, append([]fantasy.AgentOption{
		fantasy.WithSystemPrompt(SystemPrompt(&sub, time.Now(), instructions.Format(e.Instructions()), subAgentHint(name, agent))),
		fantasy.WithTools(subTools...),
		fantasy.WithRepairToolCall(local.RepairToolCall),
		fantasy.WithStopConditions(fantasy.StepCountIs(steps)),
	}, e.stepOptions(providerID, nil, nil)...)...)
	calls := 0
	retries := delegateRetries
	res, err := a.Stream(ctx, fantasy.AgentStreamCall{
		Prompt:     prompt,
		MaxRetries: &retries,
		OnToolCall: func(tc fantasy.ToolCallContent) error {
			calls++
			if ev.ToolCall != nil {
				ev.ToolCall(name+" › "+tc.ToolName, tc.Input)
			}
			return nil
		},
	})
	if err != nil {
		return "", err
	}
	notify(ev, fmt.Sprintf("%s finished: %d tool calls", name, calls))

	text := strings.TrimSpace(res.Response.Content.Text())
	switch {
	case len(res.Steps) >= steps && endedOnToolCalls(res):
		if text == "" {
			text = "(no report)"
		}
		text = fmt.Sprintf("[stopped after %d steps before finishing] %s", steps, text)
	case text == "":
		text = "(the sub-agent finished without a report)"
	}
	return fmt.Sprintf("Report from %s (%s):\n\n%s", name, agent.Model, text), nil
}
