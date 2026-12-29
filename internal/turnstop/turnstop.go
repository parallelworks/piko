// Package turnstop says why a turn stopped before it finished, from the cause its context was canceled with, and cuts off one that stops making progress.
package turnstop

import (
	"context"
	"errors"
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

// Interrupted is the result of a tool call cut short for reason.
func Interrupted(reason string) string {
	return "Tool execution was interrupted " + reason + "."
}

// Stopped reports whether ctx was canceled by anything but the stall watchdog,
// which cancels with a DeadlineExceeded cause, so ctx.Err() alone reads every
// stall as a cancellation. It doesn't say that a person did it: Because names
// the Reason of a stop that has one, and a call can be withdrawn with
// ErrCallWithdrawn.
func Stopped(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled) && !errors.Is(context.Cause(ctx), context.DeadlineExceeded)
}
