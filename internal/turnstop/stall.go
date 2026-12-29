package turnstop

import (
	"context"
	"sync"
	"time"
)

// WithStallTimeout cancels the returned context once d passes with no call to
// touch, so only a child that has genuinely stopped making progress is cut off.
// A wall-clock deadline would instead kill a child that is still working, which
// is the common case for a long delegated task. The cancel cause carries
// DeadlineExceeded so the outcome reads as a stall rather than a user stop.
// HoldStall stops the clock while a person is asked something or a nested turn, which keeps a clock of its own, is queued or runs.
// stop ends the clock and cancels the context, once the child is done with it.
func WithStallTimeout(parent context.Context, d time.Duration) (_ context.Context, touch, stop func()) {
	ctx, cancel := context.WithCancelCause(parent)
	var mu sync.Mutex
	holds := 0
	timer := time.AfterFunc(d, func() { cancel(context.DeadlineExceeded) })
	touch = func() {
		mu.Lock()
		defer mu.Unlock()
		if timer != nil && holds == 0 && ctx.Err() == nil {
			timer.Reset(d)
		}
	}
	hold := func() (release func()) {
		mu.Lock()
		defer mu.Unlock()
		holds++
		if timer != nil {
			timer.Stop()
		}
		return func() {
			mu.Lock()
			holds--
			mu.Unlock()
			touch()
		}
	}
	stop = func() {
		mu.Lock()
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		mu.Unlock()
		cancel(context.Canceled)
	}
	return context.WithValue(ctx, stallHoldKey{}, hold), touch, stop
}

type stallHoldKey struct{}

// HoldStall stops the stall watchdog ctx runs under. Released, it starts over with its whole budget, so a child that
// hangs after its answer is still cut off.
func HoldStall(ctx context.Context) (release func()) {
	if hold, ok := ctx.Value(stallHoldKey{}).(func() func()); ok {
		return hold()
	}
	return func() {}
}
