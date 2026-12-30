package antigravity

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

// stoppedAtCheck ends as soon as its error is first read, which finds none.
type stoppedAtCheck struct {
	context.Context
	stop func()
}

func (c stoppedAtCheck) Err() error {
	err := c.Context.Err()
	c.stop()
	return err
}

// A turn stopped before its prompt is sent has its first cancel go out beside the prompt, where it can reach agy ahead of the turn and stop nothing.
func TestCancelReachesATurnTheFirstOneMissed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := playAgy(t)
		ctx, stop := context.WithCancel(t.Context())
		start, done := time.Now(), make(chan error, 1)
		go func() {
			_, err := p.Prompt(stoppedAtCheck{ctx, stop}, "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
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
