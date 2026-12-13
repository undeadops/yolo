package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/tools"
)

// consultRetries is small because the user is waiting; tests set it to 0.
var consultRetries = 1

const (
	consultTimeout   = 3 * time.Minute
	consultMaxOutput = 4096
	// consultHistoryChars caps how much conversation goes to a consultant
	// whose context window is not known (about 15K tokens).
	consultHistoryChars = 60000
)

const consultSystemPrompt = `You are being consulted by an AI coding assistant that is working with a user in a terminal. Answer the question directly and concisely, with specifics the assistant can act on: concrete causes, code, commands, trade-offs, a recommendation.

You cannot run tools or see the user's machine; you only know what is written below. If something you need is missing, say exactly what.`

const consultHint = "You can consult a stronger model with the consult tool when you are stuck or unsure about a hard design or debugging question. Put the relevant code, errors and facts in `context`: the consultant cannot see the user's files or run anything. Do not consult for things your own tools can find out, and weigh its advice instead of following it blindly."

// consultAgent returns the configured consultant, if there is one.
func (e *Engine) consultAgent() (config.Agent, bool) {
	a, ok := e.Config.Agents[config.ConsultAgent]
	return a, ok && a.Model != ""
}

// providerOf returns the provider id of a provider/model reference.
func providerOf(modelRef string) string {
	id, _, _ := strings.Cut(modelRef, "/")
	return id
}

// NeedsApproval says whether work for agent should ask the user first: when it
// goes to a different provider than the conversation is using, so the user
// decides what leaves for another endpoint, unless the agent is trusted.
func NeedsApproval(agent config.Agent, currentModelRef string) bool {
	return !agent.Trust && providerOf(agent.Model) != providerOf(currentModelRef)
}

type consultInput struct {
	Question       string `json:"question" description:"One focused question for the consultant."`
	Context        string `json:"context,omitempty" description:"The code, errors and facts the consultant needs. It cannot see files or run anything."`
	IncludeHistory bool   `json:"include_history,omitempty" description:"Also send the recent conversation. Use when the question depends on what has happened so far."`
}

// turnState is what a tool built for one turn needs to know about it.
type turnState struct {
	modelRef string
	prompt   string
	live     liveHistory
	ws       *tools.Workspace
}

// consultTool builds the consult tool for one turn.
func (e *Engine) consultTool(st turnState) fantasy.AgentTool {
	agent, _ := e.consultAgent()
	return fantasy.NewAgentTool("consult",
		"Ask a stronger model for advice and get its answer as text. It sees only what you send in question, context and (if asked) the conversation.",
		func(ctx context.Context, in consultInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			question := strings.TrimSpace(in.Question)
			if question == "" {
				return fantasy.NewTextErrorResponse("question must not be empty"), nil
			}
			history := ""
			if in.IncludeHistory {
				history = e.historyForConsult(st, agent.Model)
			}
			req := consultRequest{Question: question, Context: strings.TrimSpace(in.Context), History: history}

			if NeedsApproval(agent, st.modelRef) {
				detail := fmt.Sprintf("%s: %s (sends about %d tokens", agent.Model, shorten(question, 80), req.size()/4)
				if history != "" {
					detail += ", including the conversation"
				}
				ok, err := st.approve(ctx, "consult:"+agent.Model, detail+")")
				if err != nil {
					return fantasy.ToolResponse{}, err
				}
				if !ok {
					return fantasy.NewTextErrorResponse("permission denied by user"), nil
				}
			}
			answer, err := e.askConsultant(ctx, agent.Model, req, consultRetries)
			if err != nil {
				if ctx.Err() != nil {
					return fantasy.ToolResponse{}, ctx.Err()
				}
				return fantasy.NewTextErrorResponse(fmt.Sprintf("the consultant (%s) could not answer: %s", agent.Model, firstLine(err.Error()))), nil
			}
			return fantasy.NewTextResponse(st.ws.Truncate(fmt.Sprintf("Consultant (%s) says:\n\n%s", agent.Model, answer))), nil
		})
}

func (st turnState) approve(ctx context.Context, action, detail string) (bool, error) {
	if st.ws.Approver == nil {
		return false, nil
	}
	return st.ws.Approver.Approve(ctx, action, detail)
}

type consultRequest struct {
	Question string
	Context  string
	History  string
}

func (r consultRequest) size() int { return len(r.Question) + len(r.Context) + len(r.History) }

func (r consultRequest) prompt() string {
	var b strings.Builder
	b.WriteString("Question:\n" + r.Question)
	if r.Context != "" {
		b.WriteString("\n\nContext from the assistant:\n" + r.Context)
	}
	if r.History != "" {
		b.WriteString("\n\nThe conversation so far (most recent last):\n" + r.History)
	}
	return b.String()
}

// historyForConsult renders the conversation for a consultant, shortened to
// fit its window (or a default size when the window is unknown).
func (e *Engine) historyForConsult(st turnState, consultRef string) string {
	budget := consultHistoryChars
	if window := e.ContextWindow(consultRef); window > 0 {
		budget = min(window*40/100*4, 4*consultHistoryChars)
	}
	text := renderForSummary(st.live.summary, st.live.rows, budget)
	if st.prompt != "" {
		text += "\n\nCurrent request from the user: " + st.prompt
	}
	return text
}

// askConsultant puts one question to a model that has no tools.
func (e *Engine) askConsultant(ctx context.Context, modelRef string, req consultRequest, retries int) (string, error) {
	model, err := e.languageModel(ctx, modelRef)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, consultTimeout)
	defer cancel()
	agent := fantasy.NewAgent(model,
		fantasy.WithSystemPrompt(consultSystemPrompt),
		fantasy.WithMaxOutputTokens(consultMaxOutput),
	)
	res, err := agent.Generate(ctx, fantasy.AgentCall{Prompt: req.prompt(), MaxRetries: &retries})
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(res.Response.Content.Text())
	if text == "" {
		return "", fmt.Errorf("the model returned an empty answer")
	}
	return text, nil
}

// ConsultResult is the outcome of a user-initiated consultation.
type ConsultResult struct {
	SessionID     string
	Model         string
	Answer        string
	ContextTokens int
}

// Consult asks consultRef a question on the user's behalf (the /consult
// command), with the conversation so far as context, and records the exchange
// in the session so the model in use sees it on its next turn.
func (e *Engine) Consult(ctx context.Context, sessionID, currentRef, consultRef, question string) (ConsultResult, error) {
	defer e.begin()()
	question = strings.TrimSpace(question)
	if question == "" {
		return ConsultResult{}, fmt.Errorf("give a question to ask")
	}
	live, err := e.loadLive(sessionID)
	if err != nil {
		return ConsultResult{}, err
	}
	st := turnState{live: live, ws: e.Workspace}
	req := consultRequest{Question: question, History: e.historyForConsult(st, consultRef)}
	if len(live.rows) == 0 && live.summary == "" {
		req.History = ""
	}
	answer, err := e.askConsultant(ctx, consultRef, req, consultRetries)
	if err != nil {
		return ConsultResult{}, err
	}

	id := sessionID
	if id == "" {
		if id, err = e.Store.Create(firstNonEmpty(currentRef, consultRef), e.Workspace.Root, "Consult: "+question); err != nil {
			return ConsultResult{}, err
		}
	}
	note := fmt.Sprintf("I consulted %s about: %s\n\nIts answer:\n%s\n\nTreat this as advice from another model; you may disagree with it.", consultRef, question, answer)
	msgs := []fantasy.Message{
		fantasy.NewUserMessage(note),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: "Understood. I will take that into account."}}},
	}
	if err := e.Store.Append(id, firstNonEmpty(currentRef, consultRef), msgs); err != nil {
		return ConsultResult{}, err
	}
	tokens := e.EstimateSessionTokens(id)
	_ = e.Store.SetContextTokens(id, tokens)
	e.noteSession(id, firstNonEmpty(currentRef, consultRef))
	return ConsultResult{SessionID: id, Model: consultRef, Answer: answer, ContextTokens: tokens}, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
