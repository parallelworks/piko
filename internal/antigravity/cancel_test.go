package antigravity

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

// stoppedAtCheck ends as its error is read for the last of checks times, which still finds none.
type stoppedAtCheck struct {
	context.Context
	stop   func()
	checks atomic.Int32
}

func stopAtCheck(ctx context.Context, checks int32) *stoppedAtCheck {
	c := &stoppedAtCheck{}
	c.Context, c.stop = context.WithCancel(ctx)
	c.checks.Store(checks)
	return c
}

func (c *stoppedAtCheck) Err() error {
	err := c.Context.Err()
	if c.checks.Add(-1) == 0 {
		c.stop()
		time.Sleep(time.Nanosecond) //nolint:forbidigo // synctest's fake clock: it moves on only once whatever the stop starts has nothing left to do
	}
	return err
}

// A turn stopped before its prompt is sent has its first cancel go out beside the prompt, where it can reach agy ahead of the turn and stop nothing.
func TestCancelReachesATurnTheFirstOneMissed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := playAgy(t)
		start, done := time.Now(), make(chan error, 1)
		go func() {
			_, err := p.Prompt(stopAtCheck(t.Context(), 1), "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
			done <- err
		}()
		read := func() (r agyRequest) {
			select {
			case r = <-p.asked:
			case err := <-done:
				t.Fatalf("piko gave up on the turn: %v", err)
			}
			return r
		}
		prompt, missed := read(), read()
		if prompt.Method != acp.AgentMethodSessionPrompt {
			prompt, missed = missed, prompt
		}
		require.Equal(t, []string{acp.AgentMethodSessionPrompt, acp.AgentMethodSessionCancel}, []string{prompt.Method, missed.Method})
		require.Equal(t, acp.AgentMethodSessionCancel, read().Method)
		p.write(agyAnswer(prompt.ID, acp.StopReasonCancelled))
		select {
		case err := <-done:
			require.ErrorIs(t, err, context.Canceled)
		default:
			t.Fatal("the turn goes on after agy's answer")
		}
		require.Less(t, time.Since(start), cancelGrace)
	})
}

// The conversation of a turn that counts as finished goes on with the next one, which a cancel that starts by then can stop.
func TestNoCancelStartsForATurnThatCountsAsFinished(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := playAgy(t)
		// Prompt checks for a stop before it sends the prompt, and once agy answered.
		ctx, done := stopAtCheck(t.Context(), 2), make(chan error, 1)
		go func() {
			_, err := p.Prompt(ctx, "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
			done <- err
		}()
		p.write(agyAnswer((<-p.asked).ID, acp.StopReasonEndTurn))
		require.NoError(t, <-done)
		require.Error(t, ctx.Context.Err(), "nothing stopped the turn")
		require.Empty(t, p.asked, "a cancel started for the turn")
	})
}
