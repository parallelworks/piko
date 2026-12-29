package antigravity

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

type agyRequest struct {
	ID     json.RawMessage
	Method string
}

// playAgy is a Process whose agy the test plays, in a synctest bubble: asked holds what piko sent it, and write sends lines of its own, returning once piko has nothing left to do with them.
func playAgy(t *testing.T) (p *Process, asked chan agyRequest, write func(lines ...string)) {
	t.Helper()
	fromPiko, toAgy := io.Pipe()
	fromAgy, toPiko := io.Pipe()
	p = &Process{client: newClient(), stdin: &input{WriteCloser: toAgy, broken: make(chan struct{})}, exited: make(chan struct{}), turns: map[string]*turn{}}
	p.connect(fromAgy)
	asked = make(chan agyRequest, 100)
	go func() {
		requests := json.NewDecoder(fromPiko)
		for {
			var request agyRequest
			if requests.Decode(&request) != nil {
				return
			}
			asked <- request
		}
	}()
	t.Cleanup(func() {
		close(p.exited)
		_ = toAgy.Close()
		_ = toPiko.Close()
	})
	return p, asked, func(lines ...string) {
		for _, line := range lines {
			_, err := io.WriteString(toPiko, line+"\n")
			require.NoError(t, err)
		}
		synctest.Wait()
	}
}

func agyAnswer(id json.RawMessage, stop acp.StopReason) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":%q}}`, id, stop)
}

func agySays(text string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}}`, text)
}

// A refusal answers a queued steer while the turn's first prompt still runs, so agy is no nearer the steer after it.
func TestSteerWaitsOutARefusedSteerBeforeIt(t *testing.T) {
	for name, refusedFirst := range map[string]bool{"refused as the next is sent": true, "refused once both are queued": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, asked, write := playAgy(t)
				refuse := func(id json.RawMessage) {
					write(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"refused"}}`, id))
				}
				done := make(chan error, 1)
				go func() {
					_, err := p.Prompt(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
					done <- err
				}()
				first := (<-asked).ID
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
					return (<-asked).ID, result
				}
				one, result := steer("one")
				require.Equal(t, taken{queued: true}, <-result)
				two, result := steer("two")
				if refusedFirst {
					refuse(one)
				}
				require.Equal(t, taken{queued: true}, <-result)
				if !refusedFirst {
					refuse(one)
				}
				require.Empty(t, moved, "agy went on to a steer while the first prompt ran")
				write(agyAnswer(first, acp.StopReasonEndTurn))
				require.Equal(t, []string{"two"}, moved)
				write(agyAnswer(two, acp.StopReasonEndTurn))
				require.NoError(t, <-done)
			})
		})
	}
}

// lateToAnswers holds up the first calls made with it, each once its request is written and before it waits for the answer, which is when the connection first reads a value of its own from it.
type lateToAnswers struct {
	context.Context
	calls atomic.Int32
	// held gets what lets each call go on, in the order their requests were written.
	held chan chan struct{}
}

func (c *lateToAnswers) Value(key any) any {
	if reflect.TypeOf(key).PkgPath() == reflect.TypeFor[acp.Connection]().PkgPath() && c.calls.Add(-1) >= 0 {
		goOn := make(chan struct{})
		c.held <- goOn
		<-goOn
	}
	return c.Context.Value(key)
}

// Whoever waits for an answer can run after the updates that follow it, which must not pass for updates that came before it.
func TestSteeredTurnTakesAnswersInTheOrderAgySentThem(t *testing.T) {
	const reason, earlier = "UNAVAILABLE (code 503): The model is overloaded.", "INTERNAL (code 500): Try again."
	fails := func(reason string) string { return agySays(failedRequestMark + reason + "\n") }
	const ended = acp.StopReasonEndTurn
	for name, tc := range map[string]struct {
		steers int
		// writes is what agy sends once it has the prompt and every steer. It answers what that leaves open when it's cancelled.
		writes func(ids []json.RawMessage) []string
		reply  []string
		failed string
	}{
		"a failure agy leaves the steer unanswered after": {
			1, func(ids []json.RawMessage) []string { return []string{agyAnswer(ids[0], ended), fails(reason)} }, nil, reason,
		},
		"a failure agy ends the turn after": {
			1, func(ids []json.RawMessage) []string {
				return []string{agyAnswer(ids[0], ended), fails(reason), agyAnswer(ids[1], ended)}
			}, nil, reason,
		},
		"a failure after a second steer": {
			2, func(ids []json.RawMessage) []string {
				return []string{agyAnswer(ids[0], ended), agyAnswer(ids[1], ended), fails(reason)}
			}, nil, reason,
		},
		"a failure that answers nothing until the cancel": {
			1, func([]json.RawMessage) []string { return []string{fails(reason)} }, nil, reason,
		},
		"a failure before the steer's reply": {
			1, func(ids []json.RawMessage) []string {
				return []string{fails(earlier), agyAnswer(ids[0], ended), agySays("steered"), agyAnswer(ids[1], ended)}
			}, []string{"steered"}, "",
		},
		"a failure before the steer's own": {
			1, func(ids []json.RawMessage) []string {
				return []string{fails(earlier), agyAnswer(ids[0], ended), fails(reason), agyAnswer(ids[1], ended)}
			}, nil, reason,
		},
		"a reply on each side of the answer": {
			1, func(ids []json.RawMessage) []string {
				return []string{agySays("before"), agyAnswer(ids[0], ended), agySays("after"), agyAnswer(ids[1], ended)}
			}, []string{"before", "after"}, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, asked, write := playAgy(t)
				ctx := &lateToAnswers{Context: t.Context(), held: make(chan chan struct{})}
				ctx.calls.Store(int32(1 + tc.steers))
				var reply []string
				done, steered := make(chan error, 1), make(chan error, tc.steers)
				go func() {
					_, err := p.Prompt(ctx, "s", []acp.ContentBlock{acp.TextBlock("go")}, func(u acp.SessionUpdate) {
						reply = append(reply, u.AgentMessageChunk.Content.Text.Text)
					})
					done <- err
				}()
				ids, held := []json.RawMessage{(<-asked).ID}, []chan struct{}{<-ctx.held}
				for range tc.steers {
					go func() {
						_, err := p.Steer(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("steer")}, func() {})
						steered <- err
					}()
					ids, held = append(ids, (<-asked).ID), append(held, <-ctx.held)
				}
				lines := tc.writes(ids)
				write(lines...)
				for _, goOn := range slices.Backward(held) {
					close(goOn)
					synctest.Wait()
				}

				open := slices.DeleteFunc(ids, func(id json.RawMessage) bool { return slices.Contains(lines, agyAnswer(id, ended)) })
				limit := time.After(time.Minute)
				for over := false; !over; {
					select {
					case request := <-asked:
						require.Equal(t, acp.AgentMethodSessionCancel, request.Method)
						for _, id := range open {
							write(agyAnswer(id, acp.StopReasonCancelled))
						}
						open = nil
					case err := <-done:
						if tc.failed == "" {
							require.NoError(t, err)
						} else {
							require.EqualError(t, err, "Antigravity: "+tc.failed)
						}
						over = true
					case <-limit:
						t.Fatal("the turn still runs, and nothing told agy to stop")
					}
				}
				require.Equal(t, tc.reply, reply)
				for range tc.steers {
					require.NoError(t, <-steered, "a steer agy took passed for one it refused")
				}
			})
		})
	}
}
