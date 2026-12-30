package antigravity

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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
		fromPiko, toAgy := io.Pipe()
		fromAgy, toPiko := io.Pipe()
		p := &Process{client: newClient(), stdin: &input{WriteCloser: toAgy, broken: make(chan struct{})}, exited: make(chan struct{}), turns: map[string]*turn{}}
		p.conn = acp.NewClientSideConnection(p.client, p.stdin, fromAgy)
		p.conn.SetLogger(slog.New(slog.DiscardHandler))
		t.Cleanup(func() {
			close(p.exited)
			_ = fromPiko.Close()
			_ = toPiko.Close()
		})
		type request struct {
			ID     json.RawMessage
			Method string
		}
		requests := json.NewDecoder(fromPiko)
		read := func() (r request) {
			require.NoError(t, requests.Decode(&r), "piko shut agy down")
			return r
		}

		ctx, stop := context.WithCancel(t.Context())
		start, done := time.Now(), make(chan error, 1)
		go func() {
			_, err := p.Prompt(stoppedAtCheck{ctx, stop}, "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
			done <- err
		}()
		prompt, missed := read(), read()
		if prompt.Method != acp.AgentMethodSessionPrompt {
			prompt, missed = missed, prompt
		}
		require.Equal(t, []string{acp.AgentMethodSessionPrompt, acp.AgentMethodSessionCancel}, []string{prompt.Method, missed.Method})
		require.Equal(t, acp.AgentMethodSessionCancel, read().Method, "piko gave up on the turn")
		_, err := fmt.Fprintf(toPiko, `{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"cancelled"}}`+"\n", prompt.ID)
		require.NoError(t, err)
		synctest.Wait()
		select {
		case err := <-done:
			require.ErrorIs(t, err, context.Canceled)
		default:
			t.Fatal("the turn goes on after agy's answer")
		}
		require.Less(t, time.Since(start), cancelGrace)
	})
}
