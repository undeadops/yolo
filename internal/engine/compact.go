package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/local"
	"github.com/undeadops/yolo/internal/session"
)

const (
	summaryMaxTokens   = 2048
	toolResultInSummed = 600  // characters of each tool result shown to the summarizer
	userTextInSummed   = 4000 // characters of each user message shown to the summarizer
	assistantInSummed  = 3000 // characters of each assistant message shown to the summarizer
	summaryTimeout     = 2 * time.Minute
)

// summaryRetries is small because a turn is waiting: better to fall back to
// trimming soon than to stall on a model that is down. Tests set it to 0.
var summaryRetries = 1

const summarizerPrompt = `You compress a conversation between a user and a coding assistant so the work can continue from your summary alone.

Write a dense, factual summary in markdown using only the sections that have content (omit a section entirely rather than writing "None"):
- Goal: what the user is trying to achieve and any constraints or preferences they stated.
- Done: what has been accomplished, including files read or changed (exact paths and what changed) and commands run with their key results.
- Findings: facts learned about the code or environment, errors met and how they were resolved.
- State: where things stand now.
- Next: what remains to be done.

Keep exact identifiers, paths, commands and numbers. Never invent anything. No preamble.`

const summaryFraming = "Earlier in this conversation (summarized now to save context):\n\n%s\n\nContinue from here."

// liveHistory is what the model should see: the newest summary, if any, then
// every message after the point it covers.
type liveHistory struct {
	summary    string
	rows       []session.Row
	lastTokens int // the provider's count at the session's last request; 0 if unknown

	prunedThrough int64     // tool results in rows up to this id are stubbed
	updatedAt     time.Time // when the session last changed, for telling whether a prompt cache has expired
}

// used estimates the size of the next request: the larger of our estimate of
// the messages and the provider's count from last time, plus the new prompt.
func (h liveHistory) used(prompt string) int {
	estimate := local.EstimateTokens(h.messages()) + requestOverhead
	return max(estimate, h.lastTokens) + len(prompt)/4
}

func (e *Engine) loadLive(sessionID string) (liveHistory, error) {
	var h liveHistory
	if sessionID == "" {
		return h, nil
	}
	if info, err := e.Store.Get(sessionID); err == nil {
		h.lastTokens = info.ContextTokens
		h.updatedAt = info.UpdatedAt
	}
	h.prunedThrough, _ = e.Store.PrunedThrough(sessionID)
	rows, err := e.Store.Rows(sessionID)
	if err != nil {
		return h, err
	}
	sum, ok, err := e.Store.LatestSummary(sessionID)
	if err != nil {
		return h, err
	}
	if !ok {
		h.rows = pruneLive(rows, h.prunedThrough)
		return h, nil
	}
	h.summary = sum.Body
	var live []session.Row
	for _, r := range rows {
		if r.ID > sum.ThroughID {
			live = append(live, r)
		}
	}
	h.rows = pruneLive(live, h.prunedThrough)
	return h, nil
}

// withoutImages swaps every image for a note, for a model that cannot see them.
func (h liveHistory) withoutImages() liveHistory {
	rows := make([]session.Row, len(h.rows))
	copy(rows, h.rows)
	for i, r := range rows {
		var content []fantasy.MessagePart
		for j, part := range r.Message.Content {
			if _, isImage := part.(fantasy.FilePart); !isImage {
				continue
			}
			if content == nil {
				content = append([]fantasy.MessagePart(nil), r.Message.Content...)
			}
			content[j] = fantasy.TextPart{Text: "[image omitted: this model cannot see images]"}
		}
		if content != nil {
			rows[i].Message.Content = content
		}
	}
	h.rows = rows
	return h
}

// messages builds the model's view: a summary exchange standing in for the
// compacted part, then the live messages.
func (h liveHistory) messages() []fantasy.Message {
	var out []fantasy.Message
	if h.summary != "" {
		out = append(out,
			fantasy.NewUserMessage(fmt.Sprintf(summaryFraming, h.summary)),
			fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
				fantasy.TextPart{Text: "Understood. I have the summary of our earlier work and will continue from it."},
			}},
		)
	}
	for _, r := range h.rows {
		out = append(out, r.Message)
	}
	return out
}

// CompactResult describes what a compaction did.
type CompactResult struct {
	Summarized    int // messages folded into the summary
	ContextTokens int // estimated size of the conversation afterwards
}

// shouldCompact reports whether the conversation is too full to send as it is.
func (e *Engine) shouldCompact(h liveHistory, prompt string, window int) bool {
	if window <= 0 || e.Config.Compact.Disabled {
		return false
	}
	at, _ := e.Config.Compact.Thresholds()
	return h.used(prompt)*100 > window*at
}

// Compact summarizes the older part of a session now, keeping only its newest
// turn as it is. It backs the /compact command.
func (e *Engine) Compact(ctx context.Context, sessionID, modelRef string, ev Events) (CompactResult, error) {
	defer e.begin()()
	live, err := e.loadLive(sessionID)
	if err != nil {
		return CompactResult{}, err
	}
	model, err := e.languageModel(ctx, modelRef)
	if err != nil {
		return CompactResult{}, err
	}
	res, did, err := e.compact(ctx, sessionID, live, model, e.ContextWindow(modelRef), 0)
	if err != nil {
		return CompactResult{}, err
	}
	if !did {
		return CompactResult{}, fmt.Errorf("nothing to compact: the conversation is a single turn")
	}
	notify(ev, fmt.Sprintf("summarized %d earlier messages; the conversation is now about %d tokens", res.Summarized, res.ContextTokens))
	return res, nil
}

// compact summarizes everything before the newest turns that fit in keepTokens
// and stores the summary. did is false when there is nothing older to fold in.
func (e *Engine) compact(ctx context.Context, sessionID string, live liveHistory, model fantasy.LanguageModel, window, keepTokens int) (CompactResult, bool, error) {
	cut := splitPoint(live.rows, keepTokens)
	if cut <= 0 {
		return CompactResult{}, false, nil
	}
	old := live.rows[:cut]
	summary, err := e.summarize(ctx, model, live.summary, old, window)
	if err != nil {
		return CompactResult{}, false, err
	}
	if err := e.Store.AddSummary(sessionID, old[len(old)-1].ID, summary); err != nil {
		return CompactResult{}, false, err
	}
	after := liveHistory{summary: summary, rows: live.rows[cut:]}
	tokens := local.EstimateTokens(after.messages())
	_ = e.Store.SetContextTokens(sessionID, tokens)
	return CompactResult{Summarized: len(old), ContextTokens: tokens}, true, nil
}

// splitPoint returns the index where the kept messages begin: the start of the
// oldest turn such that it and everything after fit in keepTokens, but never
// later than the start of the newest turn. 0 means there is nothing older to
// fold in.
func splitPoint(rows []session.Row, keepTokens int) int {
	starts := turnStartRows(rows)
	if len(starts) < 2 {
		return 0
	}
	newest := starts[len(starts)-1]
	for _, start := range starts[1:] { // starts[0] would keep everything
		if estimateRows(rows[start:]) <= keepTokens {
			return start
		}
	}
	return newest
}

// turnStartRows returns the indexes of the user messages that begin a turn.
func turnStartRows(rows []session.Row) []int {
	var starts []int
	for i, r := range rows {
		if r.Message.Role != fantasy.MessageRoleUser {
			continue
		}
		for _, part := range r.Message.Content {
			if _, ok := part.(fantasy.TextPart); ok {
				starts = append(starts, i)
				break
			}
		}
	}
	return starts
}

func estimateRows(rows []session.Row) int {
	msgs := make([]fantasy.Message, len(rows))
	for i, r := range rows {
		msgs[i] = r.Message
	}
	return local.EstimateTokens(msgs)
}

// summarize asks the model to condense earlier text plus the given messages.
func (e *Engine) summarize(ctx context.Context, model fantasy.LanguageModel, prior string, old []session.Row, window int) (string, error) {
	budget := 60000 // characters, when the window is unknown
	if window > 0 {
		budget = window * 60 / 100 * 4 // about 60% of the window, at 4 bytes a token
	}
	input := renderForSummary(prior, old, budget)
	ctx, cancel := context.WithTimeout(ctx, summaryTimeout)
	defer cancel()
	agent := fantasy.NewAgent(model,
		fantasy.WithSystemPrompt(summarizerPrompt),
		fantasy.WithMaxOutputTokens(summaryMaxTokens),
	)
	retries := summaryRetries
	res, err := agent.Generate(ctx, fantasy.AgentCall{Prompt: input, MaxRetries: &retries})
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(res.Response.Content.Text())
	if text == "" {
		return "", fmt.Errorf("the model returned an empty summary")
	}
	return text, nil
}

// renderForSummary lays a conversation out as plain text for the summarizer,
// shortening tool output. If it is longer than budget characters the oldest
// part is dropped, and the summarizer is told so.
func renderForSummary(prior string, old []session.Row, budget int) string {
	var parts []string
	for _, r := range old {
		for _, part := range r.Message.Content {
			switch p := part.(type) {
			case fantasy.TextPart:
				who := "User"
				if r.Message.Role == fantasy.MessageRoleAssistant {
					who = "Assistant"
				}
				text := p.Text
				limit := userTextInSummed
				if r.Message.Role == fantasy.MessageRoleAssistant {
					limit = assistantInSummed
				}
				if len(text) > limit {
					text = text[:limit] + " […]"
				}
				parts = append(parts, who+": "+text)
			case fantasy.FilePart:
				parts = append(parts, "User attached an image")
			case fantasy.ToolCallPart:
				parts = append(parts, fmt.Sprintf("Assistant called %s %s", p.ToolName, shorten(p.Input, 400)))
			case fantasy.ToolResultPart:
				parts = append(parts, "Tool result: "+shorten(toolOutputText(p), toolResultInSummed))
			}
		}
	}
	prefix := ""
	if prior != "" {
		prefix = "Summary of the conversation before this part:\n" + prior + "\n\nConversation to fold into it:\n"
	} else {
		prefix = "Conversation to summarize:\n"
	}
	body := strings.Join(parts, "\n\n")
	room := budget - len(prefix)
	if room < 1000 {
		room = 1000
	}
	if len(body) > room {
		body = "[earlier messages omitted]\n\n" + body[len(body)-room:]
	}
	return prefix + body
}

func toolOutputText(p fantasy.ToolResultPart) string {
	switch o := p.Output.(type) {
	case fantasy.ToolResultOutputContentText:
		return o.Text
	case fantasy.ToolResultOutputContentError:
		if o.Error != nil {
			return "error: " + o.Error.Error()
		}
	}
	return ""
}

func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + " […]"
	}
	return s
}
