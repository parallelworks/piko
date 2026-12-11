// Package testwait waits for things to happen in tests without sleeping on a guess.
//
// A fixed delay encodes how long the author's machine took. On a loaded CI runner the same
// delay is too short and the test flakes; on an idle one it is mostly waste. Waiting for the
// condition itself is right in both directions, and it says what it was waiting for when the
// condition never arrives instead of leaving the caller to fail somewhere less obvious.
package testwait

import (
	"testing"
	"time"
)

const (
	// Long enough that only a genuine hang reaches it. The wait ends as soon as the condition
	// holds, so a generous budget costs nothing when things are quick.
	DefaultTimeout = 10 * time.Second
	defaultTick    = 5 * time.Millisecond
)

// For blocks until cond returns true, and fails the test if it never does.
//
// It ends the test on failure, so it must be called from the goroutine running the test. Use
// Reached from any other goroutine.
func For(t *testing.T, what string, cond func() bool) {
	t.Helper()
	if !poll(t, DefaultTimeout, cond) {
		t.Fatalf("timed out after %s waiting for %s", DefaultTimeout, what)
	}
}

// Within is For with an explicit timeout, for a condition that is legitimately slow.
func Within(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	Every(t, defaultTick, timeout, what, cond)
}

// Every is Within for a condition that costs something to evaluate. The default tick suits a
// field read; a condition that calls an API wants a slower one, or the wait becomes a load test.
func Every(t *testing.T, tick, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	if !pollEvery(t, tick, timeout, cond) {
		t.Fatalf("timed out after %s waiting for %s", timeout, what)
	}
}

// Reached is For for a goroutine the test does not own, which is where these waits often live:
// it reports the timeout without ending the test, because t.Fatal is only defined on the test's
// own goroutine, and returns whether the condition held so the caller can stop on its own.
func Reached(t *testing.T, what string, cond func() bool) bool {
	t.Helper()
	return ReachedWithin(t, DefaultTimeout, what, cond)
}

// ReachedWithin is Reached with an explicit timeout.
func ReachedWithin(t *testing.T, timeout time.Duration, what string, cond func() bool) bool {
	t.Helper()
	if poll(t, timeout, cond) {
		return true
	}
	t.Errorf("timed out after %s waiting for %s", timeout, what)
	return false
}

// Never reports whether cond stayed false for the whole window, failing the test if it did not.
//
// Unlike the others there is nothing to wait for, so this really does cost its window. Use it
// only when the claim is that something does not happen, and prefer a fence (doing something
// that must be observed after the thing that must not be) when the channel involved keeps order.
func Never(t *testing.T, window time.Duration, what string, cond func() bool) bool {
	t.Helper()

	timer := time.NewTimer(window)
	defer timer.Stop()
	ticker := time.NewTicker(defaultTick)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if cond() {
				t.Errorf("%s happened, and should not have", what)
				return false
			}
		case <-timer.C:
			return true
		}
	}
}

// poll runs cond on the caller's goroutine, so it may touch the test's own state without a race
// and without the caller having to reason about who is calling it.
func poll(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	return pollEvery(t, defaultTick, timeout, cond)
}

func pollEvery(t *testing.T, tick, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	if cond() {
		return true
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if cond() {
				return true
			}
		case <-timer.C:
			return false
		}
	}
}
