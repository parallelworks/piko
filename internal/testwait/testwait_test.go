package testwait

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestForReturnsAsSoonAsTheConditionHolds(t *testing.T) {
	var flipped atomic.Bool
	time.AfterFunc(20*time.Millisecond, func() { flipped.Store(true) })

	start := time.Now()
	For(t, "the flag to flip", flipped.Load)
	// Well under DefaultTimeout: the point is that it does not wait out the budget.
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("For took %s, so it is not returning when the condition holds", elapsed)
	}
}

func TestForChecksBeforeWaiting(t *testing.T) {
	calls := 0
	For(t, "an already-true condition", func() bool { calls++; return true })
	if calls != 1 {
		t.Errorf("condition evaluated %d times, want 1: a condition already true must not wait a tick", calls)
	}
}

// The timeout has to be reported, because the whole point is that callers stop trusting a
// silent return. A stand-in T catches the failure so this test still passes.
func TestWithinReportsATimeout(t *testing.T) {
	fake := &testing.T{}
	done := make(chan struct{})
	// Within ends the test via runtime.Goexit, so it needs a goroutine to end.
	go func() {
		defer close(done)
		Within(fake, 20*time.Millisecond, "something that never happens", func() bool { return false })
	}()
	<-done

	if !fake.Failed() {
		t.Error("a timeout must fail the test rather than return quietly")
	}
}

func TestReachedReportsWithoutEndingTheTest(t *testing.T) {
	fake := &testing.T{}
	returned := ReachedWithin(fake, 20*time.Millisecond, "something that never happens", func() bool { return false })

	if returned {
		t.Error("Reached should report that the condition never held")
	}
	if !fake.Failed() {
		t.Error("Reached must still fail the test it was given")
	}
}

func TestReachedIsTrueWhenTheConditionHolds(t *testing.T) {
	if !Reached(t, "an already-true condition", func() bool { return true }) {
		t.Error("Reached should be true when the condition holds")
	}
}

func TestNeverPassesWhenNothingHappens(t *testing.T) {
	if !Never(t, 20*time.Millisecond, "the flag setting itself", func() bool { return false }) {
		t.Error("Never should pass when the condition stays false")
	}
}

func TestNeverFailsWhenItHappens(t *testing.T) {
	fake := &testing.T{}
	if Never(fake, time.Second, "the flag setting itself", func() bool { return true }) {
		t.Fatal("Never should have reported failure")
	}
	if !fake.Failed() {
		t.Error("Never must fail the test when the condition becomes true")
	}
}
