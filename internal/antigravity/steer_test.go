package antigravity

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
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

// playedAgy is a Process whose agy the test plays, in a synctest bubble: asked holds what piko sent it.
type playedAgy struct {
	*Process
	t      *testing.T
	asked  chan agyRequest
	toPiko *io.PipeWriter
	exit   func()
}

func playAgy(t *testing.T) *playedAgy {
	t.Helper()
	fromPiko, toAgy := io.Pipe()
	fromAgy, toPiko := io.Pipe()
	p := &Process{client: newClient(), stdin: &input{WriteCloser: toAgy, broken: make(chan struct{})}, exited: make(chan struct{}), stderr: &tail{limit: 1 << 10}, turns: map[string]*turn{}}
	p.connect(fromAgy)
	agy := &playedAgy{Process: p, t: t, asked: make(chan agyRequest, 100), toPiko: toPiko, exit: sync.OnceFunc(func() { close(p.exited) })}
	go func() {
		requests := json.NewDecoder(fromPiko)
		for {
			var request agyRequest
			if requests.Decode(&request) != nil {
				return
			}
			agy.asked <- request
		}
	}()
	t.Cleanup(func() {
		agy.exit()
		_ = toAgy.Close()
		_ = toPiko.Close()
	})
	return agy
}

// write sends lines of agy's, returning once piko has nothing left to do with them.
func (a *playedAgy) write(lines ...string) {
	for _, line := range lines {
		_, err := io.WriteString(a.toPiko, line+"\n")
		require.NoError(a.t, err)
	}
	synctest.Wait()
}

// exitNow ends agy and with it its output, returning once piko has nothing left to do about it.
func (a *playedAgy) exitNow() {
	require.NoError(a.t, a.toPiko.Close())
	a.exit()
	synctest.Wait()
}

func agyAnswer(id json.RawMessage, stop acp.StopReason) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":%q}}`, id, stop)
}

func agyFails(id json.RawMessage, message string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":%q}}`, id, message)
}

func agySays(text string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}}`, text)
}

// A refusal answers a queued steer while the turn's first prompt still runs, so agy is no nearer the steer after it.
func TestSteerWaitsOutARefusedSteerBeforeIt(t *testing.T) {
	for name, refusedFirst := range map[string]bool{"refused as the next is sent": true, "refused once both are queued": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := playAgy(t)
				refuse := func(id json.RawMessage) { p.write(agyFails(id, "refused")) }
				done := make(chan error, 1)
				go func() {
					_, err := p.Prompt(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
					done <- err
				}()
				first := (<-p.asked).ID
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
					return (<-p.asked).ID, result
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
				p.write(agyAnswer(first, acp.StopReasonEndTurn))
				require.Equal(t, []string{"two"}, moved)
				p.write(agyAnswer(two, acp.StopReasonEndTurn))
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

// Whoever waits for an answer can run after the updates and the answers that follow it, which must not pass for ones that came before it.
func TestSteeredTurnTakesAnswersInTheOrderAgySentThem(t *testing.T) {
	const reason, earlier = "UNAVAILABLE (code 503): The model is overloaded.", "INTERNAL (code 500): Try again."
	fails := func(reason string) string { return agySays(failedRequestMark + reason + "\n") }
	const ended, cut = acp.StopReasonEndTurn, acp.StopReasonMaxTokens
	for name, tc := range map[string]struct {
		steers int
		// writes is what agy sends once it has the prompt and every steer. It answers what that leaves open when it's cancelled.
		writes func(ids []json.RawMessage) []string
		reply  []string
		// stop is how the turn ends, or failed why it fails.
		stop    acp.StopReason
		failed  string
		refused bool
	}{
		"a failure agy leaves the steer unanswered after": {
			steers: 1, failed: reason,
			writes: func(ids []json.RawMessage) []string { return []string{agyAnswer(ids[0], ended), fails(reason)} },
		},
		"a failure agy ends the turn after": {
			steers: 1, failed: reason,
			writes: func(ids []json.RawMessage) []string {
				return []string{agyAnswer(ids[0], ended), fails(reason), agyAnswer(ids[1], ended)}
			},
		},
		"a failure after a second steer": {
			steers: 2, failed: reason,
			writes: func(ids []json.RawMessage) []string {
				return []string{agyAnswer(ids[0], ended), agyAnswer(ids[1], ended), fails(reason)}
			},
		},
		"a failure that answers nothing until the cancel": {
			steers: 1, failed: reason,
			writes: func([]json.RawMessage) []string { return []string{fails(reason)} },
		},
		"a failure before the steer's reply": {
			steers: 1, reply: []string{"steered"}, stop: ended,
			writes: func(ids []json.RawMessage) []string {
				return []string{fails(earlier), agyAnswer(ids[0], ended), agySays("steered"), agyAnswer(ids[1], ended)}
			},
		},
		"a failure before the steer's own": {
			steers: 1, failed: reason,
			writes: func(ids []json.RawMessage) []string {
				return []string{fails(earlier), agyAnswer(ids[0], ended), fails(reason), agyAnswer(ids[1], ended)}
			},
		},
		"a reply on each side of the answer": {
			steers: 1, reply: []string{"before", "after"}, stop: ended,
			writes: func(ids []json.RawMessage) []string {
				return []string{agySays("before"), agyAnswer(ids[0], ended), agySays("after"), agyAnswer(ids[1], ended)}
			},
		},
		"an error that answers the steer": {
			steers: 1, failed: reason,
			writes: func(ids []json.RawMessage) []string {
				return []string{agyAnswer(ids[0], ended), agyFails(ids[1], reason)}
			},
		},
		"a steer cut at the model's limit": {
			steers: 1, stop: cut,
			writes: func(ids []json.RawMessage) []string {
				return []string{agyAnswer(ids[0], ended), agyAnswer(ids[1], cut)}
			},
		},
		"a steer refused before the turn ends": {
			steers: 1, stop: ended, refused: true,
			writes: func(ids []json.RawMessage) []string {
				return []string{agyFails(ids[1], "refused"), agyAnswer(ids[0], ended)}
			},
		},
		"a steer's answer that overtakes the first": {
			steers: 1, reply: []string{"steered"}, stop: cut,
			writes: func(ids []json.RawMessage) []string {
				return []string{agySays("steered"), agyAnswer(ids[1], cut), agyAnswer(ids[0], ended)}
			},
		},
		"a steer's failure, answered ahead of the first": {
			steers: 1, failed: reason,
			writes: func(ids []json.RawMessage) []string {
				return []string{fails(reason), agyAnswer(ids[1], ended), agyAnswer(ids[0], ended)}
			},
		},
		"a second steer's failure ahead of the first answer": {
			steers: 2, failed: reason,
			writes: func(ids []json.RawMessage) []string {
				return []string{agyAnswer(ids[1], ended), fails(reason), agyAnswer(ids[0], ended), agyAnswer(ids[2], ended)}
			},
		},
	} {
		for order, backward := range map[string]bool{"in order": false, "backward": true} {
			t.Run(name+", heard of "+order, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := playAgy(t)
					ctx := &lateToAnswers{Context: t.Context(), held: make(chan chan struct{})}
					ctx.calls.Store(int32(1 + tc.steers))
					var reply []string
					var stop acp.StopReason
					done, steered := make(chan error, 1), make(chan error, tc.steers)
					go func() {
						resp, err := p.Prompt(ctx, "s", []acp.ContentBlock{acp.TextBlock("go")}, func(u acp.SessionUpdate) {
							reply = append(reply, u.AgentMessageChunk.Content.Text.Text)
						})
						stop = resp.StopReason
						done <- err
					}()
					ids, held := []json.RawMessage{(<-p.asked).ID}, []chan struct{}{<-ctx.held}
					for range tc.steers {
						go func() {
							_, err := p.Steer(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("steer")}, func() {})
							steered <- err
						}()
						ids, held = append(ids, (<-p.asked).ID), append(held, <-ctx.held)
					}
					lines := tc.writes(ids)
					p.write(lines...)
					if backward {
						slices.Reverse(held)
					}
					for _, goOn := range held {
						close(goOn)
						synctest.Wait()
					}

					open := slices.DeleteFunc(ids, func(id json.RawMessage) bool {
						return slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, `"id":`+string(id)+`,`) })
					})
					limit := time.After(time.Minute)
					for over := false; !over; {
						select {
						case request := <-p.asked:
							require.Equal(t, acp.AgentMethodSessionCancel, request.Method)
							for _, id := range open {
								p.write(agyAnswer(id, acp.StopReasonCancelled))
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
					require.Equal(t, tc.stop, stop)
					require.Equal(t, tc.reply, reply)
					for range tc.steers {
						require.Equal(t, tc.refused, <-steered != nil, "whether agy refused the steer")
					}
				})
			})
		}
	}
}

// lateToWait is a context whose Done, which Steer reads as it starts to wait, returns once ready closes.
type lateToWait struct {
	context.Context
	ready chan struct{}
}

func (c lateToWait) Done() <-chan struct{} {
	<-c.ready
	return c.Context.Done()
}

// agy can have answered both prompts, and exited, by the time Steer starts to wait or piko gets to the answers, and only their order says whether it took the steer.
func TestSteerTellsATakenSteerFromARefusedOne(t *testing.T) {
	for name, tc := range map[string]struct {
		writes func(first, steer json.RawMessage) []string
		exits  bool
		// behind has piko still handle an update from before the answers as agy exits.
		behind  bool
		refused string
	}{
		"taken": {writes: func(first, steer json.RawMessage) []string {
			return []string{agyAnswer(first, acp.StopReasonEndTurn), agyAnswer(steer, acp.StopReasonEndTurn)}
		}},
		"taken by an agy that exits": {exits: true, writes: func(first, steer json.RawMessage) []string {
			return []string{agyAnswer(first, acp.StopReasonEndTurn), agyAnswer(steer, acp.StopReasonEndTurn)}
		}},
		"taken before piko gets to it": {exits: true, behind: true, writes: func(first, steer json.RawMessage) []string {
			return []string{agyAnswer(first, acp.StopReasonEndTurn), agyAnswer(steer, acp.StopReasonEndTurn)}
		}},
		"refused": {refused: "Antigravity: busy", writes: func(first, steer json.RawMessage) []string {
			return []string{agyFails(steer, "busy"), agyAnswer(first, acp.StopReasonEndTurn)}
		}},
		"taken, its answer ahead of the first": {writes: func(first, steer json.RawMessage) []string {
			return []string{agyAnswer(steer, acp.StopReasonEndTurn), agyAnswer(first, acp.StopReasonEndTurn)}
		}},
		"cancelled before agy took it": {refused: errSteerRefused.Error(), writes: func(first, steer json.RawMessage) []string {
			return []string{agyAnswer(steer, acp.StopReasonCancelled), agyAnswer(first, acp.StopReasonEndTurn)}
		}},
		"refused before piko gets to it": {exits: true, behind: true, refused: "Antigravity: busy", writes: func(first, steer json.RawMessage) []string {
			return []string{agyFails(steer, "busy"), agyAnswer(first, acp.StopReasonEndTurn)}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			// A wait with several ends ready picks one at random, so a single run could pass by luck.
			for range 30 {
				synctest.Test(t, func(t *testing.T) {
					p := playAgy(t)
					handling, done, steered := make(chan struct{}), make(chan error, 1), make(chan error, 1)
					if !tc.behind {
						close(handling)
					}
					go func() {
						_, err := p.Prompt(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) { <-handling })
						done <- err
					}()
					first := (<-p.asked).ID
					late := lateToWait{t.Context(), make(chan struct{})}
					go func() {
						_, err := p.Steer(late, "s", []acp.ContentBlock{acp.TextBlock("steer")}, func() {})
						steered <- err
					}()
					p.write(append([]string{agySays("hi")}, tc.writes(first, (<-p.asked).ID)...)...)
					if tc.exits {
						p.exitNow()
					}
					close(late.ready)
					synctest.Wait()
					if tc.behind {
						close(handling)
					}
					if err := <-steered; tc.refused == "" {
						require.NoError(t, err)
					} else {
						require.EqualError(t, err, tc.refused)
					}
					require.NoError(t, <-done)
				})
			}
		})
	}
}

// piko sends a queued steer again unless it hears that agy went on to it, however the steer's own turn ends.
func TestAQueuedSteerIsGoneOnToBeforeItsAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		answer func(id json.RawMessage) string
		after  func(p *playedAgy)
		failed string
	}{
		"it fails":           {func(id json.RawMessage) string { return agyFails(id, "busy") }, func(*playedAgy) {}, "Antigravity: busy"},
		"agy's output ends":  {func(id json.RawMessage) string { return agyAnswer(id, acp.StopReasonEndTurn) }, func(p *playedAgy) { _ = p.toPiko.Close(); synctest.Wait() }, ""},
		"agy exits after it": {func(id json.RawMessage) string { return agyAnswer(id, acp.StopReasonEndTurn) }, func(p *playedAgy) { p.exit() }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := playAgy(t)
				ctx := &lateToAnswers{Context: t.Context(), held: make(chan chan struct{})}
				ctx.calls.Store(2)
				done := make(chan error, 1)
				go func() {
					_, err := p.Prompt(ctx, "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
					done <- err
				}()
				first, firstHeld := (<-p.asked).ID, <-ctx.held
				moved, queued := false, make(chan bool, 1)
				go func() {
					held, err := p.Steer(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("steer")}, func() { moved = true })
					queued <- held && err == nil
				}()
				steer, steerHeld := (<-p.asked).ID, <-ctx.held
				require.True(t, <-queued)
				p.write(agyAnswer(first, acp.StopReasonEndTurn), tc.answer(steer))
				tc.after(p)
				close(firstHeld)
				close(steerHeld)
				synctest.Wait()
				p.exit()
				if err := <-done; tc.failed == "" {
					require.NoError(t, err)
				} else {
					require.EqualError(t, err, tc.failed)
				}
				require.True(t, moved, "agy went on to the steer unnoticed")
			})
		})
	}
}

func TestSteerIsTakenOnceAgyAnswersItAheadOfThePromptBeforeIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := playAgy(t)
		done, taken := make(chan error, 1), make(chan bool, 1)
		go func() {
			_, err := p.Prompt(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
			done <- err
		}()
		first := (<-p.asked).ID
		go func() {
			queued, err := p.Steer(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("steer")}, func() { t.Error("Steer said the steer was taken, and then moved ran") })
			taken <- !queued && err == nil
		}()
		p.write(agyAnswer((<-p.asked).ID, acp.StopReasonEndTurn))
		require.True(t, <-taken)
		p.write(agyAnswer(first, acp.StopReasonEndTurn))
		require.NoError(t, <-done)
	})
}

// An answer to a queued steer says that agy went on to it, and then to the next, even when it overtakes the answer before it.
func TestAQueuedSteersAnswerCanOvertakeTheOneBeforeIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := playAgy(t)
		done := make(chan error, 1)
		go func() {
			_, err := p.Prompt(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
			done <- err
		}()
		first := (<-p.asked).ID
		var moved []string
		steer := func(text string) json.RawMessage {
			queued := make(chan bool, 1)
			go func() {
				q, err := p.Steer(t.Context(), "s", []acp.ContentBlock{acp.TextBlock(text)}, func() { moved = append(moved, text) })
				queued <- q && err == nil
			}()
			id := (<-p.asked).ID
			require.True(t, <-queued)
			return id
		}
		one, two := steer("one"), steer("two")
		p.write(agyAnswer(one, acp.StopReasonEndTurn))
		require.Equal(t, []string{"one", "two"}, moved)
		p.write(agyAnswer(first, acp.StopReasonEndTurn), agyAnswer(two, acp.StopReasonEndTurn))
		require.NoError(t, <-done)
		require.Equal(t, []string{"one", "two"}, moved)
	})
}

// The steer's answer is the turn's last one, though agy exits before the answer it overtook.
func TestSteeredTurnEndsWithTheSteersAnswerWhenAgyExitsBeforeTheOneItOvertook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := playAgy(t)
		var stop acp.StopReason
		done, queued := make(chan error, 1), make(chan bool, 1)
		go func() {
			resp, err := p.Prompt(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
			stop = resp.StopReason
			done <- err
		}()
		<-p.asked
		go func() {
			held, err := p.Steer(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("steer")}, func() {})
			queued <- held && err == nil
		}()
		steer := (<-p.asked).ID
		require.True(t, <-queued)
		p.write(agyAnswer(steer, acp.StopReasonMaxTokens))
		p.exitNow()
		require.NoError(t, <-done)
		require.Equal(t, acp.StopReasonMaxTokens, stop)
	})
}

// The updates that follow are of requests that hold the steer, however late the prompts' own requests return.
func TestQueuedSteersAreGoneOnToAheadOfTheirUpdates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := playAgy(t)
		ctx := &lateToAnswers{Context: t.Context(), held: make(chan chan struct{})}
		ctx.calls.Store(3)
		var seen []string
		done := make(chan error, 1)
		go func() {
			_, err := p.Prompt(ctx, "s", []acp.ContentBlock{acp.TextBlock("go")}, func(u acp.SessionUpdate) {
				seen = append(seen, u.AgentMessageChunk.Content.Text.Text)
			})
			done <- err
		}()
		ids, held := []json.RawMessage{(<-p.asked).ID}, []chan struct{}{<-ctx.held}
		for _, text := range []string{"one", "two"} {
			queued := make(chan bool, 1)
			go func() {
				q, err := p.Steer(t.Context(), "s", []acp.ContentBlock{acp.TextBlock(text)}, func() { seen = append(seen, "on to "+text) })
				queued <- q && err == nil
			}()
			ids, held = append(ids, (<-p.asked).ID), append(held, <-ctx.held)
			require.True(t, <-queued)
		}
		p.write(
			agySays("rest"), agyAnswer(ids[0], acp.StopReasonEndTurn),
			agySays("one"), agyAnswer(ids[1], acp.StopReasonEndTurn),
			agySays("two"), agyAnswer(ids[2], acp.StopReasonEndTurn),
		)
		before := slices.Clone(seen)
		for _, goOn := range held {
			close(goOn)
		}
		require.NoError(t, <-done)
		require.Equal(t, []string{"rest", "on to one", "one", "on to two", "two"}, before)
	})
}

func TestPromptTakesAnAnswerTheConnectionLeavesOut(t *testing.T) {
	ends := func(id json.RawMessage) []string { return []string{agyAnswer(id, acp.StopReasonEndTurn)} }
	for name, tc := range map[string]struct {
		answer func(id json.RawMessage) []string
		// ends has agy's output end, and exits agy itself, while piko still handles the update before the answer.
		ends, exits bool
		failed      string
	}{
		"its output ends right after the answer": {answer: ends, ends: true},
		"its output ends right after an error": {
			answer: func(id json.RawMessage) []string { return []string{agyFails(id, "busy")} }, ends: true, failed: "Antigravity: busy",
		},
		"its output ends without one": {
			answer: func(json.RawMessage) []string { return nil }, ends: true, failed: "run the Antigravity turn: " + ErrExited.Error() + " (it exited)",
		},
		"it exits right after the answer": {answer: ends, exits: true},
		"it exits right after it says it's signed out": {
			answer: func(id json.RawMessage) []string {
				return []string{fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":"Authentication required"}}`, id, codeAuthRequired)}
			}, exits: true, failed: ErrSignInRequired.Error(),
		},
		"it writes the request's ID another way": {
			answer: func(id json.RawMessage) []string { return ends(append(id, ".0"...)) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := playAgy(t)
				handling, done := make(chan struct{}), make(chan error, 1)
				go func() {
					_, err := p.Prompt(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) { <-handling })
					done <- err
				}()
				p.write(append([]string{agySays("hi")}, tc.answer((<-p.asked).ID)...)...)
				if tc.ends {
					require.NoError(t, p.toPiko.Close())
					synctest.Wait()
				}
				if tc.exits {
					p.exitNow()
				}
				close(handling)
				synctest.Wait()
				if tc.ends {
					p.exit()
				}
				if err := <-done; tc.failed == "" {
					require.NoError(t, err)
				} else {
					require.EqualError(t, err, tc.failed)
				}
			})
		})
	}
}

// piko can still be busy with an earlier answer as agy sends its last one and exits.
func TestSteeredTurnTakesTheLastAnswerBeforeAgyExited(t *testing.T) {
	// As above, a single run could pass by luck.
	for range 30 {
		synctest.Test(t, func(t *testing.T) {
			p := playAgy(t)
			handling, recording := make(chan struct{}), make(chan struct{})
			var stop acp.StopReason
			done, queued := make(chan error, 1), make(chan bool, 1)
			go func() {
				resp, err := p.Prompt(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) { <-handling })
				stop = resp.StopReason
				done <- err
			}()
			first := (<-p.asked).ID
			go func() {
				held, err := p.Steer(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("steer")}, func() { <-recording })
				queued <- held && err == nil
			}()
			steer := (<-p.asked).ID
			require.True(t, <-queued)
			p.write(agyAnswer(first, acp.StopReasonEndTurn), agySays("steered"), agyAnswer(steer, acp.StopReasonMaxTokens))
			p.exitNow()
			close(recording)
			synctest.Wait()
			close(handling)
			require.NoError(t, <-done)
			require.Equal(t, acp.StopReasonMaxTokens, stop)
		})
	}
}

// The answer to the prompt before a steer doesn't stand in for the steer's.
func TestSteeredTurnFailsOnceAgyExitsWithoutAnsweringTheSteer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := playAgy(t)
		done, steered := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := p.Prompt(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
			done <- err
		}()
		first := (<-p.asked).ID
		go func() {
			_, err := p.Steer(t.Context(), "s", []acp.ContentBlock{acp.TextBlock("steer")}, func() {})
			steered <- err
		}()
		<-p.asked
		p.write(agyAnswer(first, acp.StopReasonEndTurn))
		require.NoError(t, <-steered)
		p.exitNow()
		require.ErrorIs(t, <-done, ErrExited)
	})
}

// piko can get to agy's answer only once agy exited, and the connection makes up an error for a request agy never answered.
func TestARequestFailsAsAgySaidBeforeItExited(t *testing.T) {
	start := func(ctx context.Context, p *playedAgy) error {
		_, err := p.New(ctx)
		return err
	}
	resume := func(ctx context.Context, p *playedAgy) error {
		_, err := p.Resume(ctx, "s")
		return err
	}
	for name, tc := range map[string]struct {
		request func(ctx context.Context, p *playedAgy) error
		// code is that of the error agy answers with, 0 when it exits without an answer.
		code int
		is   error
		says string
	}{
		"a new conversation while signed out":  {start, codeAuthRequired, ErrSignInRequired, ErrSignInRequired.Error()},
		"a conversation agy no longer has":     {resume, codeResourceNotFound, ErrNotFound, ErrNotFound.Error()},
		"a new conversation without an answer": {start, 0, ErrExited, "start an Antigravity session: the Antigravity CLI stopped (disk full)"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := playAgy(t)
				ctx := &lateToAnswers{Context: t.Context(), held: make(chan chan struct{})}
				ctx.calls.Store(1)
				done := make(chan error, 1)
				go func() { done <- tc.request(ctx, p) }()
				id, goOn := (<-p.asked).ID, <-ctx.held
				_, err := p.stderr.Write([]byte("disk full\n"))
				require.NoError(t, err)
				if tc.code == 0 {
					p.exitNow()
				} else {
					// Its output stays open, as the connection can drop an answer once that ends.
					p.write(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":"refused"}}`, id, tc.code))
					p.exit()
				}
				close(goOn)
				err = <-done
				require.ErrorIs(t, err, tc.is)
				require.EqualError(t, err, tc.says)
			})
		})
	}
}
