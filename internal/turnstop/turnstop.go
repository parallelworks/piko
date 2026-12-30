// Package turnstop says why a turn stopped before it finished, from the cause its context was canceled with, and cuts off one that stops making progress.
package turnstop

import (
	"context"
	"errors"

	"github.com/parallelworks/piko/serverapi"
)

// ErrCallWithdrawn cuts the rest of a run once one of its calls stops the turn, withdrawing a prompt one still waits at.
var ErrCallWithdrawn = errors.New("a call alongside this one stopped the turn")

// Reason is the cancel cause of a turn no person stopped; it completes "interrupted …".
type Reason string

func (r Reason) Error() string { return "interrupted " + string(r) }

// Because is the Reason ctx was canceled with, false when it has none.
func Because(ctx context.Context) (string, bool) {
	r, ok := errors.AsType[Reason](context.Cause(ctx))
	return string(r), ok
}

// Interrupted is the result of a question or a plan whose prompt was cut short for reason, which a person reads as its answer.
func Interrupted(reason string) string {
	return "Tool execution was interrupted " + reason + "."
}

// NotRun is the result of a call to tool that hadn't begun when ctx's turn ended. A replayed history has no error flag, so
// every client judges by the text: it knows the wording of a user's stop, and "Error:".
func NotRun(ctx context.Context, tool string) string {
	if reason, ok := Because(ctx); ok {
		return Reason(reason).NotRun(tool)
	}
	if !Stopped(ctx) {
		return "Error: " + tool + " did not run: the turn ran out of time."
	}
	return serverapi.UserInterruptedTool("the check of " + tool + ", which did not run,")
}

// Unfinished is the result of a call to tool still open when ctx's turn ended, which may have done part of its work or none.
func Unfinished(ctx context.Context, tool string) string {
	if reason, ok := Because(ctx); ok {
		return Reason(reason).Unfinished(tool)
	}
	if !Stopped(ctx) {
		return "Error: " + tool + " did not finish: the turn ran out of time."
	}
	return serverapi.UserInterruptedTool(tool)
}

// NotRun is the package's NotRun for a turn that ended for r.
func (r Reason) NotRun(tool string) string {
	return "Error: " + tool + " did not run: the turn was " + r.Error() + "."
}

// Unfinished is the package's Unfinished for a turn that ended for r.
func (r Reason) Unfinished(tool string) string {
	return "Error: " + tool + " did not finish: the turn was " + r.Error() + "."
}

// Stopped reports whether ctx was canceled by anything but the stall watchdog,
// which cancels with a DeadlineExceeded cause, so ctx.Err() alone reads every
// stall as a cancellation. It doesn't say that a person did it: Because names
// the Reason of a stop that has one, and a call can be withdrawn with
// ErrCallWithdrawn.
func Stopped(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled) && !errors.Is(context.Cause(ctx), context.DeadlineExceeded)
}
