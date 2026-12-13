package tools

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"charm.land/fantasy"
)

const bashTimeout = 2 * time.Minute

type bashInput struct {
	Command string `json:"command" description:"Shell command to run with sh -c."`
}

func (w *Workspace) bash(ctx context.Context, in bashInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	ok, err := w.approve(ctx, "bash", in.Command)
	if err != nil {
		return fantasy.ToolResponse{}, err
	}
	if !ok {
		return denied(), nil
	}
	if w.Changes != nil {
		w.Changes.Shell()
	}
	runCtx, cancel := context.WithTimeout(ctx, bashTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "sh", "-c", in.Command)
	cmd.Dir = w.Root
	out, err := cmd.CombinedOutput()
	text := w.Truncate(string(out))
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return fantasy.NewTextResponse(text), nil
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return fantasy.NewTextErrorResponse(text + "\n[timed out after " + bashTimeout.String() + "]"), nil
	case errors.As(err, &exitErr):
		return fantasy.NewTextErrorResponse(fmt.Sprintf("%s\n[exit status %d]", text, exitErr.ExitCode())), nil
	}
	return fantasy.NewTextErrorResponse(err.Error()), nil
}
