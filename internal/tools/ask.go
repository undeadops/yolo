package tools

import (
	"context"
	"strings"

	"charm.land/fantasy"
)

const maxAskOptions = 8

// Answer is the user's reply to a question.
type Answer struct {
	Text      string
	Dismissed bool // the user chose not to answer
}

// Asker puts a question to the user and waits. Options may be empty, in which
// case the answer is free text.
type Asker interface {
	Ask(ctx context.Context, question string, options []string) (Answer, error)
}

type askInput struct {
	Question string   `json:"question" description:"One clear question for the user."`
	Options  []string `json:"options,omitempty" description:"Short choices, 2 to 6, when the likely answers are known. The user can always type their own answer instead."`
}

func (w *Workspace) askUser(ctx context.Context, in askInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	question := strings.TrimSpace(in.Question)
	if question == "" {
		return fantasy.NewTextErrorResponse("question must not be empty"), nil
	}
	answer, err := w.Asker.Ask(ctx, question, cleanOptions(in.Options))
	if err != nil {
		if ctx.Err() != nil {
			return fantasy.ToolResponse{}, ctx.Err()
		}
		return fantasy.NewTextErrorResponse("could not ask the user: " + err.Error()), nil
	}
	if answer.Dismissed || strings.TrimSpace(answer.Text) == "" {
		return fantasy.NewTextResponse("The user skipped the question. Make your best assumption and say what you assumed, or stop and explain what you still need."), nil
	}
	return fantasy.NewTextResponse("The user answered: " + strings.TrimSpace(answer.Text)), nil
}

// cleanOptions trims, drops blanks and duplicates, and caps the list.
func cleanOptions(options []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, o := range options {
		o = strings.Join(strings.Fields(o), " ")
		if o == "" || seen[strings.ToLower(o)] {
			continue
		}
		seen[strings.ToLower(o)] = true
		out = append(out, o)
		if len(out) == maxAskOptions {
			break
		}
	}
	return out
}
