package herdr

import (
	"context"

	"github.com/undeadops/yolo/internal/tools"
)

// approver marks the pane blocked while the user is asked to approve something.
type approver struct {
	inner tools.Approver
	rep   *Reporter
}

// Approver wraps inner so herdr sees the pane as blocked while a prompt is
// open and working again once it is answered. With no Reporter it returns inner.
func (r *Reporter) Approver(inner tools.Approver) tools.Approver {
	if r == nil || inner == nil {
		return inner
	}
	return approver{inner: inner, rep: r}
}

func (a approver) Approve(ctx context.Context, action, detail string) (bool, error) {
	a.rep.Blocked("approve " + action)
	defer a.rep.Working()
	return a.inner.Approve(ctx, action, detail)
}

// asker marks the pane blocked while a question waits for the user.
type asker struct {
	inner tools.Asker
	rep   *Reporter
}

// Asker wraps inner like Approver does, for questions the model asks.
func (r *Reporter) Asker(inner tools.Asker) tools.Asker {
	if r == nil || inner == nil {
		return inner
	}
	return asker{inner: inner, rep: r}
}

func (a asker) Ask(ctx context.Context, question string, options []string) (tools.Answer, error) {
	a.rep.Blocked("question for you")
	defer a.rep.Working()
	return a.inner.Ask(ctx, question, options)
}
