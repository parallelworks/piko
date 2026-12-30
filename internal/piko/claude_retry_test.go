package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestClaudeRequestRetrySettings(t *testing.T) {
	for _, kind := range []string{"conversation", "reviewer", "helper", "naming", "compaction"} {
		t.Run(kind, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			t.Setenv("CLAUDE_CODE_MAX_RETRIES", "300")
			t.Setenv("CLAUDE_CODE_RETRY_WATCHDOG", "1")
			path := filepath.Join(t.TempDir(), "policies.jsonl")
			t.Setenv("PW_CLAUDE_POLICY_LOG", path)
			want := "10"
			switch kind {
			case "reviewer":
				t.Setenv("PW_CLAUDE_REVIEW_TEST", "allow")
				_, err := a.runReviewer(t.Context(), approval.Request{Tool: "Bash", Args: json.RawMessage(`{"command":"echo test"}`)})
				require.NoError(t, err)
				want = "1"
			case "helper":
				_, err := (promptCompleter{agent: a}).Complete(t.Context(), "", "verify")
				require.NoError(t, err)
				want = "0"
			case "naming":
				_, err := a.generateName(t.Context(), "inspect", a.usageRecorder(t.Context(), "naming"))
				require.NoError(t, err)
				want = strconv.Itoa(helperConnectionRetries)
			case "compaction":
				for range 6 {
					a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: strings.Repeat("old conversation ", 50)})
					a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "some work"})
				}
				_, compacted, err := a.compactConversation(t.Context(), "manual", "")
				require.NoError(t, err)
				require.True(t, compacted)
				want = strconv.Itoa(helperConnectionRetries)
			default:
				_, err := a.RunTurn(t.Context(), "inspect")
				require.NoError(t, err)
			}
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var settings struct {
				Env map[string]string `json:"env"`
			}
			require.NoError(t, json.Unmarshal(data, &settings))
			require.Equal(t, want, settings.Env["CLAUDE_CODE_MAX_RETRIES"])
			require.Equal(t, "0", settings.Env["CLAUDE_CODE_RETRY_WATCHDOG"])
			require.Equal(t, "1", settings.Env["DISABLE_COMPACT"])
		})
	}
}

func TestClaudeRejectsRetryPolicyOverride(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	a.maxRetries = 1
	t.Setenv("PW_CLAUDE_STREAM_EVENTS", `[{"type":"system","subtype":"api_retry","attempt":1,"max_retries":300,"retry_delay_ms":1,"error_status":500}]`)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Bash","input":{"command":"touch forbidden"}}]`)
	_, err := a.RunTurn(t.Context(), "inspect")
	require.ErrorContains(t, err, "request retry policy")
	_, err = os.Stat(filepath.Join(a.workspace, "forbidden"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestNativeClaudeAgentRetryPolicy(t *testing.T) {
	for _, scenario := range []string{"exhausted", "recovered", "after tools", "rate limit", "authentication", "permission", "cancel", "helper", "helper authentication", "disconnect", "disconnect recovered"} {
		t.Run(scenario, func(t *testing.T) {
			var requests atomic.Int32
			a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
					return
				}
				n := requests.Add(1)
				if scenario == "after tools" && n == 1 {
					writeClaudeModelResponse(t, w, map[string]any{"type": "tool_use", "id": "retry_action", "name": "mcp__pw__Bash", "input": map[string]any{"command": "printf x >> actions"}}, "tool_use", n, nil)
					return
				}
				if (scenario == "recovered" || scenario == "disconnect recovered") && n == 2 || scenario == "after tools" && n == 3 {
					writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "done"}, "end_turn", n, nil)
					return
				}
				if strings.HasPrefix(scenario, "disconnect") {
					connection, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = connection.Close()
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "0")
				status, kind := http.StatusInternalServerError, "api_error"
				if scenario == "rate limit" {
					status, kind = http.StatusTooManyRequests, "rate_limit_error"
				}
				if scenario == "authentication" || scenario == "helper authentication" {
					status, kind = http.StatusUnauthorized, "authentication_error"
				}
				if scenario == "permission" {
					status, kind = http.StatusForbidden, "permission_error"
				}
				if scenario == "cancel" {
					w.Header().Set("Retry-After", "20")
				}
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"type":"error","error":{"type":%q,"message":"synthetic provider failure"}}`, kind)
			})
			t.Setenv("CLAUDE_CODE_MAX_RETRIES", "300")
			t.Setenv("CLAUDE_CODE_RETRY_WATCHDOG", "1")
			a.maxRetries = 1
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var notices []string
			a.onNotice = func(text string) {
				notices = append(notices, text)
				if scenario == "cancel" && strings.Contains(text, "Retrying") {
					cancel()
				}
			}
			var reply string
			var err error
			if strings.HasPrefix(scenario, "helper") {
				reply, err = (promptCompleter{agent: a}).Complete(ctx, "", "verify")
			} else {
				reply, err = a.RunTurn(ctx, "inspect")
			}
			if scenario == "recovered" || scenario == "after tools" || scenario == "disconnect recovered" {
				require.NoError(t, err)
				require.Equal(t, "done", reply)
				if scenario == "after tools" {
					require.EqualValues(t, 3, requests.Load())
					data, readErr := os.ReadFile(filepath.Join(a.workspace, "actions"))
					require.NoError(t, readErr)
					require.Equal(t, "x", string(data))
					require.Len(t, a.snapshotMessages(), 4)
					require.Equal(t, 2, a.Iterations())
				} else {
					require.EqualValues(t, 2, requests.Load())
				}
				if !strings.HasPrefix(scenario, "helper") {
					require.Contains(t, strings.Join(notices, ""), "attempt 1/1")
				}
			} else {
				require.Error(t, err)
				if scenario == "cancel" {
					require.ErrorIs(t, err, context.Canceled)
				}
				if scenario == "permission" || scenario == "cancel" || strings.HasPrefix(scenario, "helper") {
					require.EqualValues(t, 1, requests.Load())
				} else {
					require.EqualValues(t, 2, requests.Load())
				}
				require.Empty(t, reply)
				input, output := a.UsageTokens()
				require.Zero(t, input)
				require.Zero(t, output)
				require.Empty(t, a.snapshotMessages())
			}
		})
	}
}

func claudeRetried(status int) string {
	return fmt.Sprintf(`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":1,"retry_delay_ms":1,"error_status":%d}`, status)
}

// failClaudeOnce makes the next Claude Code run send frames and then fail, and returns its exchange log.
func failClaudeOnce(t *testing.T, frames ...string) string {
	t.Helper()
	t.Setenv("PW_CLAUDE_STREAM_EVENTS", "["+strings.Join(frames, ",")+"]")
	t.Setenv("PW_CLAUDE_STREAM_ONCE", filepath.Join(t.TempDir(), "retry-once"))
	t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "API Error: the request failed")
	t.Setenv("PW_CLAUDE_CONTEXT_ONCE", filepath.Join(t.TempDir(), "error-once"))
	exchanges := filepath.Join(t.TempDir(), "exchanges.jsonl")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchanges)
	return exchanges
}

func exchangeLog(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// stubOutageWait records each outage wait's end and runs during, if set, as the wait starts.
func stubOutageWait(t *testing.T, during func(n int, keepWaiting func() bool)) *[]time.Time {
	t.Helper()
	var waits []time.Time
	stub := waitForOutage
	waitForOutage = func(_ context.Context, at time.Time, keepWaiting func() bool) error {
		waits = append(waits, at)
		if during != nil {
			during(len(waits), keepWaiting)
		}
		return nil
	}
	t.Cleanup(func() { waitForOutage = stub })
	return &waits
}

func TestClaudeTurnWaitsOutAnOutage(t *testing.T) {
	retried := claudeRetried
	for _, test := range []struct {
		name       string
		frames     []string
		maxRetries int
		unattended bool
		// failure is the outage the turn waits out; empty fails the turn.
		failure string
	}{
		{name: "overloaded", frames: []string{retried(529)}, failure: "Claude request failed (HTTP 529)"},
		{name: "server error", frames: []string{retried(http.StatusInternalServerError)}, failure: "Claude request failed (HTTP 500)"},
		{name: "dropped connection", frames: []string{retried(0)}, failure: "Claude connection failed"},
		{name: "authentication retried", frames: []string{retried(http.StatusUnauthorized)}},
		{name: "retried, then refused", frames: []string{`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"retry_delay_ms":1,"error_status":529}`}},
		{name: "not retried", frames: nil},
		{name: "retried request answered", frames: []string{retried(529), `{"type":"stream_event","event":{"type":"message_start","message":{"id":"answered"}}}`}},
		{name: "caller caps its retries", frames: []string{retried(529)}, maxRetries: 1},
		{name: "unattended turn", frames: []string{retried(529)}, unattended: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			a.maxRetries = test.maxRetries
			var notices []string
			a.onNotice = func(text string) { notices = append(notices, text) }
			progressed := 0
			a.onStreamProgress = func() { progressed++ }
			started := time.Now()
			waits := stubOutageWait(t, func(_ int, keepWaiting func() bool) {
				before := progressed
				require.True(t, keepWaiting())
				require.Equal(t, before+1, progressed, "the wait does not feed a delegated turn's stall watchdog")
			})
			exchanges := failClaudeOnce(t, test.frames...)

			_, err := a.RunTurn(withUnattendedTurn(t.Context(), test.unattended), "keep working")
			runs := len(exchangeLog(t, exchanges))
			if test.failure == "" {
				require.ErrorContains(t, err, "API Error: the request failed")
				require.Empty(t, *waits)
				require.Equal(t, 1, runs)
				return
			}
			require.NoError(t, err)
			require.Len(t, *waits, 1)
			require.InDelta(t, firstOutageRetryDelay, (*waits)[0].Sub(started), float64(firstOutageRetryDelay)/4)
			require.Equal(t, 2, runs, "the turn did not run Claude Code again after the wait")
			require.Contains(t, strings.Join(notices, ""), test.failure+", and Claude Code stopped retrying.\nTrying again in about 1m.")
			require.Equal(t, 1, promptCount(a, "keep working"), "the refused prompt was lost or repeated")
		})
	}
}

// An outage after Claude answered again is a new one: its first try comes after the shortest wait, and the hours the
// turn spent working since the last one don't count against how long it waits.
func TestClaudeOutageAfterARecoveryStartsItsOwnWait(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	var started []time.Time
	var exchanges string
	waits := stubOutageWait(t, func(n int, _ func() bool) {
		started = append(started, time.Now())
		if n == 1 {
			exchanges = failClaudeOnce(t, `{"type":"stream_event","event":{"type":"message_start","message":{"id":"recovered"}}}`, claudeRetried(529))
		}
	})
	failClaudeOnce(t, claudeRetried(529))

	_, err := a.RunTurn(t.Context(), "keep working")
	require.NoError(t, err)
	require.Len(t, *waits, 2)
	for i, at := range *waits {
		require.InDelta(t, firstOutageRetryDelay, at.Sub(started[i]), float64(firstOutageRetryDelay)/4, "wait %d did not start from the shortest delay", i+1)
	}
	require.Len(t, exchangeLog(t, exchanges), 2, "the turn did not run Claude Code again after the second wait")
}

func TestClaudeOutageWaitTakesAModelPickedDuringIt(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	_, finish := a.beginTurn()
	defer finish()
	waits := stubOutageWait(t, func(_ int, keepWaiting func() bool) {
		require.True(t, keepWaiting(), "the wait ended with no switch")
		require.Equal(t, " (applies now)", a.heldSettingTiming(), "a pick during the outage wait says it waits for the turn")
		require.True(t, a.changeTurnSettings(serverapi.SessionSettingsPatch{Model: new("claude-code/opus")}), "the pick did not wait on the running turn")
		require.False(t, keepWaiting(), "picking another model did not end the wait")
	})
	exchanges := failClaudeOnce(t, claudeRetried(529))

	_, err := a.RunTurn(t.Context(), "keep working marker")
	require.NoError(t, err)
	require.Len(t, *waits, 1)
	require.Equal(t, "claude-code/opus", a.Model())
	require.Equal(t, serverapi.SessionSettingsPatch{}, a.heldTurnSettings())
	require.Len(t, exchangeLog(t, exchanges), 2, "the turn did not go on on the model picked")
	require.Equal(t, 1, promptCount(a, "keep working marker"), "the switch lost or repeated the prompt")
	require.False(t, a.outageWaiting.Load(), "the turn still reads as waiting after the wait")
	require.Equal(t, " (applies after this turn)", a.heldSettingTiming())
}

// A daemon handing its sessions over ends a turn waiting out an outage with its prompt kept, and the turn the successor
// starts waits on until the same next try, as an outage rather than a usage limit, then goes on with the task.
func TestClaudeOutageWaitMovesToTheNextDaemon(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	usageWaits := stubUsageLimitWait(t)
	waits := stubOutageWait(t, func(n int, keepWaiting func() bool) {
		if n > 1 {
			return
		}
		require.True(t, a.outageWaiting.Load(), "the daemon cannot tell the main turn waits out an outage")
		require.True(t, keepWaiting(), "the wait ended with no handoff")
		a.limitWaitHandoff.Store(true)
		require.False(t, keepWaiting(), "the handoff did not end the wait")
	})
	exchanges := failClaudeOnce(t, claudeRetried(529))

	end := terminalEvent(a.runTurnStreaming(t.Context(), "keep working marker", nil, nil))
	require.Equal(t, "done", end.Type, "the handed-over turn ended with %q", end.Content)
	handedOff := a.handedOffWait.Load()
	require.NotNil(t, handedOff, "the turn did not say when its wait resumes")
	require.True(t, handedOff.outage, "the outage wait was handed over as a usage limit")
	require.True(t, handedOff.resumeAt.Equal((*waits)[0]), "handed over a wait until %v, want %v", handedOff.resumeAt, (*waits)[0])
	require.Len(t, exchangeLog(t, exchanges), 1)
	_, saved, _, err := LoadSession(a.sessionId)
	require.NoError(t, err)
	require.Equal(t, 1, promptCountIn(saved, "keep working marker"), "the handoff did not save the prompt for the next daemon")

	a.limitWaitHandoff.Store(false)
	end = terminalEvent(a.runTurnStreaming(withResumedLimitWait(t.Context(), handedOff.resumeAt, true), "", nil, nil))
	require.Equal(t, "done", end.Type, "the resumed turn ended with %q", end.Content)
	require.Len(t, *waits, 2)
	require.True(t, (*waits)[1].Equal(handedOff.resumeAt), "the resumed turn waited until %v, want %v", (*waits)[1], handedOff.resumeAt)
	require.Empty(t, usageWaits.at, "the resumed outage waited as a usage limit")
	lines := exchangeLog(t, exchanges)
	require.Len(t, lines, 2, "the resumed turn did not go on after the wait")
	require.Contains(t, lines[1], "PW waited for Claude's API to recover")
	require.Equal(t, 1, promptCount(a, "keep working marker"), "the move lost or repeated the prompt")
	require.Nil(t, a.handedOffWait.Load(), "a turn that finished left a wait to hand over")
}

// Through the installed Claude Code, a request it gave up on after retrying an overload waits, and one it retried after
// an overload and then had refused for another reason fails at once.
func TestNativeClaudeOutageWait(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(map[bool]string{false: "overloaded throughout", true: "overloaded, then refused"}[refused], func(t *testing.T) {
			var requests atomic.Int32
			a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
					return
				}
				status, kind := 529, "overloaded_error"
				if n := requests.Add(1); refused && n > 1 {
					status, kind = http.StatusBadRequest, "invalid_request_error"
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"type":"error","error":{"type":%q,"message":"synthetic failure"}}`, kind)
			})
			// Claude Code backs off from a 529 on its own schedule, whatever Retry-After says, so using up its retries takes about three minutes.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			var notices []string
			a.onNotice = func(text string) { notices = append(notices, text) }
			waits := stubOutageWait(t, func(int, func() bool) { cancel() })

			_, err := a.RunTurn(ctx, "inspect")
			t.Logf("%d requests, ended with %v:%s", requests.Load(), err, strings.Join(notices, ""))
			require.Error(t, err)
			if refused {
				require.Empty(t, *waits, "a refusal after an overload was waited out as an outage")
				require.ErrorContains(t, err, "API Error: 400")
				return
			}
			require.Len(t, *waits, 1, "the overload was not waited out")
			require.Greater(t, requests.Load(), int32(1), "Claude Code did not retry the overload")
			require.Contains(t, strings.Join(notices, ""), "Claude request failed (HTTP 529), and Claude Code stopped retrying.")
		})
	}
}

// Through the installed Claude Code, a review Claude's overload fails refuses the call, the exchange ends after that
// batch, and the turn waits before the next one, where the model asks for the call again and it runs once reviewed.
func TestNativeClaudeReviewerOutageIsWaitedOutBetweenExchanges(t *testing.T) {
	var turns, reviews atomic.Int32
	var ws atomic.Pointer[string]
	ran := func() bool {
		dir := ws.Load()
		if dir == nil {
			return false
		}
		_, err := os.Stat(filepath.Join(*dir, "actions"))
		return err == nil
	}
	a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), autoReviewMarker) {
			// The reviewer retries a failed request once, so two failures fail one review.
			if n := reviews.Add(1); n <= 2 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(529)
				_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"overloaded_error","message":"synthetic overload"}}`)
				return
			}
			writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": `{"outcome":"allow"}`}, "end_turn", 100+reviews.Load(), nil)
			return
		}
		n := turns.Add(1)
		if !ran() {
			writeClaudeModelResponse(t, w, map[string]any{"type": "tool_use", "id": fmt.Sprintf("held_action_%d", n), "name": "mcp__pw__Bash", "input": map[string]any{"command": "printf x >> actions"}}, "tool_use", n, nil)
			return
		}
		writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "done"}, "end_turn", n, nil)
	}, func(cfg *AgentConfig) { cfg.Mode = permissions.ModeAuto })
	ws.Store(&a.workspace)
	waits := stubOutageWait(t, func(int, func() bool) {
		require.EqualValues(t, 1, turns.Load(), "Claude Code sent another request before the turn waited")
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	reply, err := a.RunTurn(ctx, "append x to actions")
	require.NoError(t, err)
	require.Equal(t, "done", reply)
	require.Len(t, *waits, 1, "the turn did not wait out the reviewer's overload")
	require.EqualValues(t, 3, reviews.Load())
	data, err := os.ReadFile(filepath.Join(a.workspace, "actions"))
	require.NoError(t, err, "the call did not run once the model asked again and a review got through")
	require.Equal(t, "x", string(data))
}

func TestNativeClaudeNamingRetriesOnlyConnections(t *testing.T) {
	for _, scenario := range []string{"disconnect", "server error"} {
		t.Run(scenario, func(t *testing.T) {
			var requests atomic.Int32
			a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
					return
				}
				n := requests.Add(1)
				if n == 2 {
					writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "done"}, "end_turn", n, nil)
					return
				}
				if scenario == "disconnect" {
					connection, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = connection.Close()
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"api_error","message":"synthetic provider failure"}}`)
			})
			name, err := a.generateName(t.Context(), "inspect", a.usageRecorder(t.Context(), "naming"))
			if scenario == "disconnect" {
				require.NoError(t, err)
				require.Equal(t, "done", name)
				require.EqualValues(t, 2, requests.Load())
				return
			}
			require.ErrorContains(t, err, "HTTP 500")
			require.EqualValues(t, 1, requests.Load())
		})
	}
}

func TestRecordInterruptionClosesPartiallyCompletedBatch(t *testing.T) {
	for completed := 0; completed <= 2; completed++ {
		t.Run(strconv.Itoa(completed), func(t *testing.T) {
			setTestHome(t)
			a := NewAgent(AgentConfig{Workspace: t.TempDir(), SessionId: NewSessionId()})
			t.Cleanup(func() { a.Close(t.Context()) })
			a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "inspect"})
			a.appendMessage(parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new("one")}, {ID: new("two")}}})
			ids := []string{"one", "two"}
			for _, id := range ids[:completed] {
				a.appendMessage(parallelworks.ChatMessage{Role: "tool", ToolCallID: new(id), Content: "completed"})
			}
			a.recordInterruptionReason("because its deadline expired", "")
			_, messages, _, err := LoadSession(a.SessionId())
			require.NoError(t, err)
			require.Len(t, messages, 5)
			for i, id := range ids {
				message := messages[i+2]
				require.Equal(t, id, *message.ToolCallID)
				if i < completed {
					require.Equal(t, "completed", message.Content)
				} else {
					require.Contains(t, chatcontent.Text(message.Content), "deadline expired")
					require.Equal(t, true, message.AdditionalProperties["claude_tool_error"])
				}
			}
		})
	}
}

func TestNativeClaudeAgentStopTextBlocks(t *testing.T) {
	parts := []string{"\uFEFF \tfirst block \n", "second block \u00A0\uFEFF"}
	a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(name string, value any) {
			data, err := json.Marshal(value)
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
		}
		send("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg-blocks", "type": "message", "role": "assistant", "model": "claude-haiku-4-5-20251001", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 10, "output_tokens": 0}}})
		for i, part := range parts {
			send("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "text", "text": ""}})
			send("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "text_delta", "text": part}})
			send("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
		}
		send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 10}})
		send("message_stop", map[string]any{"type": "message_stop"})
	})
	a.maxTurns = 1
	log := filepath.Join(t.TempDir(), "hooks.jsonl")
	t.Setenv("PW_CLAUDE_PROTOCOL_HOOK_LOG", log)
	config, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{"Stop": {json.RawMessage(`{"hooks":[{"command":"cat > stop.json"}]}`)}}}})
	require.Empty(t, warnings)
	engine := hooks.NewEngine(t.Context(), config, hooks.Deps{Workspace: a.workspace, SessionID: a.SessionId()})
	a.AttachHooks(engine)
	t.Cleanup(func() { engine.Shutdown(0) })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	reply, err := a.RunTurn(ctx, "inspect")
	require.NoError(t, err)
	require.Equal(t, strings.Join(parts, ""), reply)
	require.Equal(t, 1, a.Iterations())
	data, err := os.ReadFile(filepath.Join(a.workspace, "stop.json"))
	require.NoError(t, err)
	var input struct {
		LastAssistantMessage string `json:"last_assistant_message"`
	}
	require.NoError(t, json.Unmarshal(data, &input))
	require.Equal(t, strings.Join(parts, ""), input.LastAssistantMessage)
	data, err = os.ReadFile(log)
	require.NoError(t, err)
	require.Contains(t, string(data), `"last_assistant_message":"second block"`)
}
