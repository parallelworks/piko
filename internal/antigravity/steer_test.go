package antigravity

import (
	"encoding/json"
	"fmt"
	"io"
	"testing"
	"testing/synctest"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

// A refusal answers a queued steer while the turn's first prompt still runs, so agy is no nearer the steer after it.
func TestSteerWaitsOutARefusedSteerBeforeIt(t *testing.T) {
	for name, refusedFirst := range map[string]bool{"refused as the next is sent": true, "refused once both are queued": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fromPiko, toAgy := io.Pipe()
				fromAgy, toPiko := io.Pipe()
				p := &Process{client: newClient(), stdin: &input{broken: make(chan struct{})}, exited: make(chan struct{}), turns: map[string]*turn{}}
				p.conn = acp.NewClientSideConnection(p.client, toAgy, fromAgy)
				asked := make(chan json.RawMessage)
				go func() {
					defer close(asked)
					requests := json.NewDecoder(fromPiko)
					for {
						var request struct{ ID json.RawMessage }
						if requests.Decode(&request) != nil {
							return
						}
						asked <- request.ID
					}
				}()
				answer := func(id json.RawMessage, answer string) {
					_, err := fmt.Fprintf(toPiko, `{"jsonrpc":"2.0","id":%s,%s}`+"\n", id, answer)
					require.NoError(t, err)
					synctest.Wait()
				}
				const ended, refused = `"result":{"stopReason":"end_turn"}`, `"error":{"code":-32602,"message":"refused"}`

				done := make(chan error, 1)
				go func() {
					_, err := p.Prompt(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
					done <- err
				}()
				first := <-asked
				type taken struct {
					queued bool
					err    error
				}
				var moved []string
				steer := func(text string) (id json.RawMessage, result chan taken) {
					result = make(chan taken, 1)
					go func() {
						queued, err := p.Steer(t.Context(), "s", []acp.ContentBlock{acp.TextBlock(text)}, func() { moved = append(moved, text) })
						result <- taken{queued, err}
					}()
					return <-asked, result
				}
				one, result := steer("one")
				require.Equal(t, taken{queued: true}, <-result)
				two, result := steer("two")
				if refusedFirst {
					answer(one, refused)
				}
				require.Equal(t, taken{queued: true}, <-result)
				if !refusedFirst {
					answer(one, refused)
				}
				require.Empty(t, moved, "agy went on to a steer while the first prompt ran")
				answer(first, ended)
				require.Equal(t, []string{"two"}, moved)
				answer(two, ended)
				require.NoError(t, <-done)
				require.NoError(t, toAgy.Close())
				require.NoError(t, toPiko.Close())
			})
		})
	}
}
