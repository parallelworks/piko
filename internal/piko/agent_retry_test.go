package piko

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func goAwayError(lastStreamID uint32) error {
	return inference.MarkTransportError(fmt.Errorf("http2: server sent GOAWAY and closed the connection; LastStreamID=%d, ErrCode=NO_ERROR, debug=%q", lastStreamID, ""))
}

func TestIsTransientStreamError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"context canceled", context.Canceled, false},
		{"context deadline", context.DeadlineExceeded, false},
		{"opaque context cancel", inference.MarkTransportError(&net.OpError{Op: "read", Err: errors.New("context canceled")}), false},
		{"opaque context deadline", inference.MarkTransportError(&net.OpError{Op: "read", Err: errors.New("context deadline exceeded")}), false},
		{"goaway", goAwayError(63), true},
		{"wrapped goaway", fmt.Errorf("stream: %w", goAwayError(63)), true},
		{"unexpected eof", inference.MarkTransportError(io.ErrUnexpectedEOF), true},
		{"wrapped unexpected eof", fmt.Errorf("read response body: %w", inference.MarkTransportError(io.ErrUnexpectedEOF)), true},
		{"connection reset", inference.MarkTransportError(&net.OpError{Op: "read", Err: errors.New("connection reset by peer")}), true},
		{"unmarked eof", io.ErrUnexpectedEOF, false},
		{"api error is not marked", inference.MarkTransportError(&parallelworks.APIError{StatusCode: http.StatusBadGateway}), false},
		{"sse error event is not marked", inference.MarkTransportError(&parallelworks.SSEStreamError{Code: "server_error", Message: "upstream is unreachable"}), false},
		{"bad request", errors.New("400 invalid model"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isTransientStreamError(tt.err))
		})
	}
}

func withoutRetryDelay(t *testing.T) {
	t.Helper()
	oldWait := waitForStreamRetry
	waitForStreamRetry = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { waitForStreamRetry = oldWait })
}

func TestIsContextError(t *testing.T) {
	assert.True(t, isContextError(context.Canceled))
	assert.True(t, isContextError(fmt.Errorf("request failed: %w", context.DeadlineExceeded)))
	assert.True(t, isContextError(errors.New("request failed: context canceled")))
	assert.False(t, isContextError(io.ErrUnexpectedEOF))
}

func TestStreamRetryDelay(t *testing.T) {
	assert.Equal(t, 800*time.Millisecond, streamRetryDelay(0, 0))
	assert.Equal(t, time.Second, streamRetryDelay(0, 0.5))
	assert.Equal(t, 1200*time.Millisecond, streamRetryDelay(0, 1))
	assert.Equal(t, 4*time.Second, streamRetryDelay(2, 0.5))
	assert.Equal(t, maxStreamRetryDelay, streamRetryDelay(maxStreamRetries-1, 0.5))
}

func TestCollectStreamWithRetry(t *testing.T) {
	withoutRetryDelay(t)

	retryState := streamRetryState{}
	attempts := 0
	var notices []string
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 2)
		if attempts < 3 {
			ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
		} else {
			ch <- inference.Event{Content: "done"}
			ch <- inference.Event{Done: true}
		}
		close(ch)
		return ch
	}, turnEmitter{onNotice: func(s string) { notices = append(notices, s) }}, &retryState)

	require.NoError(t, result.Err)
	assert.Equal(t, "done", result.Content)
	assert.Equal(t, 3, attempts)
	require.Len(t, notices, 2)
	assert.Equal(t, "\nConnection interrupted (unexpected EOF).\nRetrying in about 1s… (attempt 1/10)\n\n", notices[0])
	assert.Equal(t, "\nConnection interrupted (unexpected EOF).\nRetrying in about 2s… (attempt 2/10)\n\n", notices[1])
}

func TestCollectStreamWithRetryReplaysRetractedPartialText(t *testing.T) {
	withoutRetryDelay(t)

	retryState := streamRetryState{}
	var completed []inference.Result
	retryState.onResult = func(r inference.Result) { completed = append(completed, r) }
	attempts := 0
	var chunks, retracted, notices []string
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 3)
		if attempts == 1 {
			ch <- inference.Event{Content: "partial"}
			ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
		} else {
			ch <- inference.Event{Content: "the whole answer"}
			ch <- inference.Event{Done: true}
		}
		close(ch)
		return ch
	}, turnEmitter{
		onChunk:   func(s string) { chunks = append(chunks, s) },
		onNotice:  func(s string) { notices = append(notices, s) },
		onRetract: func(s string) bool { retracted = append(retracted, s); return true },
	}, &retryState)

	require.NoError(t, result.Err)
	assert.Equal(t, "the whole answer", result.Content)
	assert.Equal(t, 2, attempts)
	assert.Equal(t, []string{"partial", "the whole answer"}, chunks)
	assert.Equal(t, []string{"partial"}, retracted)
	require.Len(t, notices, 1)
	assert.Contains(t, notices[0], "Discarding the partial response and retrying")
	require.Len(t, completed, 2)
	assert.Equal(t, "partial", completed[0].Content)
	assert.Equal(t, "the whole answer", completed[1].Content)
}

// A stop while waiting to retry hands back none of the partial reply the retry already took off the screen.
func TestCollectStreamWithRetryStoppedWhileWaitingKeepsNoRetractedText(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	oldWait := waitForStreamRetry
	waitForStreamRetry = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	t.Cleanup(func() { waitForStreamRetry = oldWait })

	retryState := streamRetryState{}
	result := collectStreamWithRetry(ctx, func() <-chan inference.Event {
		ch := make(chan inference.Event, 2)
		ch <- inference.Event{Content: "partial"}
		ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
		close(ch)
		return ch
	}, turnEmitter{onRetract: func(string) bool { return true }}, &retryState)

	require.ErrorIs(t, result.Err, context.Canceled)
	assert.Empty(t, result.Content)
}

func TestCollectStreamWithRetryReplaysRetractedPartialToolCall(t *testing.T) {
	withoutRetryDelay(t)

	retryState := streamRetryState{}
	attempts := 0
	idx := int64(0)
	retracted := 0
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 2)
		if attempts == 1 {
			ch <- inference.Event{ToolCallDeltas: []parallelworks.ToolCall{{
				Index:    &idx,
				Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":`},
			}}}
			ch <- inference.Event{Err: goAwayError(271)}
		} else {
			ch <- inference.Event{Content: "recovered"}
			ch <- inference.Event{Done: true}
		}
		close(ch)
		return ch
	}, turnEmitter{onRetract: func(string) bool { retracted++; return true }}, &retryState)

	require.NoError(t, result.Err)
	assert.Equal(t, "recovered", result.Content)
	assert.Empty(t, result.ToolCalls)
	assert.Equal(t, 2, attempts)
	assert.Equal(t, 1, retracted)
}

// A surface that cannot take back what it showed — piped stdout — keeps the
// partial response instead of streaming a replacement on top of it.
func TestCollectStreamWithRetryStopsAfterPartialText(t *testing.T) {
	retryState := streamRetryState{}
	attempts := 0
	var chunks []string
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 2)
		ch <- inference.Event{Content: "partial"}
		ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
		close(ch)
		return ch
	}, turnEmitter{onChunk: func(s string) { chunks = append(chunks, s) }}, &retryState)

	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
	assert.Equal(t, "partial", result.Content)
	assert.Equal(t, 1, attempts)
	assert.Equal(t, []string{"partial"}, chunks)
}

func TestCollectStreamWithRetryStopsAfterPartialToolCall(t *testing.T) {
	retryState := streamRetryState{}
	attempts := 0
	idx := int64(0)
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 2)
		ch <- inference.Event{ToolCallDeltas: []parallelworks.ToolCall{{
			Index:    &idx,
			Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":`},
		}}}
		ch <- inference.Event{Err: goAwayError(271)}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)

	require.Error(t, result.Err)
	require.Len(t, result.ToolCalls, 1)
	assert.Equal(t, 1, attempts)
}

func TestCollectStreamWithRetryStopsWhenRetractRefused(t *testing.T) {
	withoutRetryDelay(t)

	retryState := streamRetryState{}
	attempts := 0
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 2)
		ch <- inference.Event{Content: "partial"}
		ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
		close(ch)
		return ch
	}, turnEmitter{onRetract: func(string) bool { return false }}, &retryState)

	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
	assert.Equal(t, "partial", result.Content)
	assert.Equal(t, 1, attempts)
	assert.Equal(t, 0, retryState.retries)
}

func TestCollectStreamWithRetryUsesContextErrorAfterStreamCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	retryState := streamRetryState{}
	result := collectStreamWithRetry(ctx, func() <-chan inference.Event {
		cancel()
		ch := make(chan inference.Event, 1)
		ch <- inference.Event{Err: errors.New("request failed: context canceled")}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)

	require.ErrorIs(t, result.Err, context.Canceled)
}

func TestCollectStreamWithRetryCancellationDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	retryState := streamRetryState{}
	attempts := 0
	noticed := make(chan struct{})
	done := make(chan inference.Result, 1)
	go func() {
		done <- collectStreamWithRetry(ctx, func() <-chan inference.Event {
			attempts++
			ch := make(chan inference.Event, 1)
			ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
			close(ch)
			return ch
		}, turnEmitter{onNotice: func(string) { close(noticed) }}, &retryState)
	}()

	<-noticed
	cancel()
	result := <-done
	require.ErrorIs(t, result.Err, context.Canceled)
	assert.Equal(t, 1, attempts)
}

func rateLimited(retryAfterSeconds int) error {
	return &parallelworks.APIError{
		StatusCode: http.StatusTooManyRequests,
		Body:       fmt.Appendf(nil, `{"error":{"message":"rate limited","code":"rate_limit_exceeded","retry_after_seconds":%d}}`, retryAfterSeconds),
	}
}

func TestCollectStreamWithRetryWaitsForProviderRetryAfter(t *testing.T) {
	oldWait := waitForStreamRetry
	var waits []time.Duration
	waitForStreamRetry = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	t.Cleanup(func() { waitForStreamRetry = oldWait })

	attempts := 0
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 2)
		if attempts == 1 {
			ch <- inference.Event{Err: rateLimited(42)}
		} else {
			ch <- inference.Event{Content: "done"}
			ch <- inference.Event{Done: true}
		}
		close(ch)
		return ch
	}, turnEmitter{onNotice: func(string) {}}, &streamRetryState{})

	require.NoError(t, result.Err)
	assert.Equal(t, []time.Duration{42 * time.Second}, waits)
}

func TestCollectStreamWithRetryEndsRateLimitsOfOversizedRequest(t *testing.T) {
	oldWait := waitForStreamRetry
	waitForStreamRetry = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { waitForStreamRetry = oldWait })

	for _, tt := range []struct {
		name       string
		oversized  bool
		retryAfter int
		overflow   bool
		attempts   int
	}{
		{name: "oversized request stops after the streak", oversized: true, retryAfter: 60, overflow: true, attempts: rateWindowOverflowStreak},
		{name: "other requests keep retrying", oversized: false, retryAfter: 60, attempts: rateWindowOverflowStreak + 2},
		{name: "a streak shorter than the window keeps retrying", oversized: true, retryAfter: 1, attempts: rateWindowOverflowStreak + 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			attempts := 0
			result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
				attempts++
				ch := make(chan inference.Event, 2)
				if attempts <= rateWindowOverflowStreak+1 {
					ch <- inference.Event{Err: rateLimited(tt.retryAfter)}
				} else {
					ch <- inference.Event{Content: "done"}
					ch <- inference.Event{Done: true}
				}
				close(ch)
				return ch
			}, turnEmitter{onNotice: func(string) {}}, &streamRetryState{oversized: func() bool { return tt.oversized }})

			assert.Equal(t, tt.attempts, attempts)
			assert.Equal(t, tt.overflow, isRateWindowOverflow(result.Err))
		})
	}
}

func TestOutgrewAcceptedRequests(t *testing.T) {
	a := &Agent{}
	assert.False(t, a.outgrewAcceptedRequests("m", rateWindowOverflowMinTokens-1))
	assert.True(t, a.outgrewAcceptedRequests("m", rateWindowOverflowMinTokens))

	a.noteAcceptedRequest("m", 300_000)
	assert.False(t, a.outgrewAcceptedRequests("m", 300_000))
	assert.True(t, a.outgrewAcceptedRequests("m", 300_001))
	assert.True(t, a.outgrewAcceptedRequests("other", 250_000))
}

func TestProviderRetryAfter(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		want   time.Duration
		wantOk bool
	}{
		{name: "json body", err: rateLimited(42), want: 42 * time.Second, wantOk: true},
		{
			// A streaming request the gateway rejects before its first chunk, as
			// emulated tool calling does, carries the error as an SSE frame.
			name: "sse-framed body",
			err: &parallelworks.APIError{
				StatusCode: http.StatusTooManyRequests,
				Body:       []byte("event: error\ndata: {\"error\":{\"message\":\"rate limited\",\"code\":\"rate_limit_exceeded\",\"retry_after_seconds\":3600}}\n\n"),
			},
			want:   time.Hour,
			wantOk: true,
		},
		{name: "codex usage limit", err: codexUsageLimit, want: 10013 * time.Second, wantOk: true},
		{name: "no hint", err: &parallelworks.APIError{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"error":{"message":"slow down"}}`)}},
		{name: "not an api error", err: errors.New("boom")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := providerRetryAfter(tt.err)
			assert.Equal(t, tt.wantOk, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

var codexUsageLimit = codexUsageLimitResetsIn(10013)

func codexUsageLimitResetsIn(seconds int) *parallelworks.APIError {
	return &parallelworks.APIError{
		StatusCode: http.StatusTooManyRequests,
		Status:     "429 Too Many Requests",
		Body:       fmt.Appendf(nil, `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","plan_type":"pro","resets_at":1794015893,"eligible_promo":null,"limit_window_minutes":10080,"resets_in_seconds":%d}}`, seconds),
	}
}

func TestStreamFailureDetail(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "provider message", err: codexUsageLimit, want: "429 Too Many Requests: The usage limit has been reached"},
		{
			name: "status from the code",
			err:  fmt.Errorf("stream: %w", &parallelworks.APIError{StatusCode: http.StatusBadGateway, Body: []byte(`{"error":{"message":"The AI provider could not be reached"}}`)}),
			want: "502 Bad Gateway: The AI provider could not be reached",
		},
		{name: "unstructured body", err: &parallelworks.APIError{StatusCode: http.StatusBadGateway, Status: "502 Bad Gateway", Body: []byte("Bad Gateway")}, want: "API error 502 Bad Gateway: Bad Gateway"},
		{name: "not an api error", err: io.ErrUnexpectedEOF, want: "unexpected EOF"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, streamFailureDetail(tt.err))
		})
	}
}

func TestCollectStreamWithRetryWaitsOutACodexUsageLimit(t *testing.T) {
	for _, tt := range []struct {
		name     string
		resetsIn int
		about    string
	}{
		{name: "resets within hours", resetsIn: 10013, about: "2h47m"},
		{name: "weekly window resets more than a day later", resetsIn: 104037, about: "1d5h"},
		{name: "weekly window resets days later", resetsIn: 6*24*3600 + 7200, about: "6d2h"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			withoutRetryDelay(t)
			waits := stubUsageLimitWait(t)

			attempts := 0
			var warnings, notices []string
			result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
				attempts++
				ch := make(chan inference.Event, 2)
				if attempts == 1 {
					ch <- inference.Event{Err: codexUsageLimitResetsIn(tt.resetsIn)}
				} else {
					ch <- inference.Event{Content: "done"}
					ch <- inference.Event{Done: true}
				}
				close(ch)
				return ch
			}, turnEmitter{
				onWarning: func(s string) { warnings = append(warnings, s) },
				onNotice:  func(s string) { notices = append(notices, s) },
			}, &streamRetryState{moved: func() bool { return false }})

			require.NoError(t, result.Err)
			assert.Equal(t, 2, attempts)
			assert.Empty(t, notices, "a usage limit is waited out, not retried")
			require.Len(t, waits.at, 1)
			assert.WithinDuration(t, time.Now().Add(time.Duration(tt.resetsIn)*time.Second), waits.at[0], time.Minute)
			require.Len(t, warnings, 1)
			assert.True(t, strings.HasPrefix(warnings[0], "\nThe usage limit has been reached.\nResuming at "), warnings[0])
			assert.Contains(t, warnings[0], "(in about "+tt.about+")")
		})
	}
}

type usageLimitWaits struct {
	at          []time.Time
	keepWaiting []func() bool
}

func stubUsageLimitWait(t *testing.T) *usageLimitWaits {
	t.Helper()
	oldWait := waitForUsageLimit
	waits := &usageLimitWaits{}
	waitForUsageLimit = func(_ context.Context, at time.Time, keepWaiting func() bool) error {
		waits.at = append(waits.at, at)
		waits.keepWaiting = append(waits.keepWaiting, keepWaiting)
		return nil
	}
	t.Cleanup(func() { waitForUsageLimit = oldWait })
	return waits
}

func TestCollectStreamWithRetryWaitsOutAUsageLimit(t *testing.T) {
	withoutRetryDelay(t)
	waits := stubUsageLimitWait(t)

	retryState := streamRetryState{}
	attempts := 0
	progressed := 0
	var warnings []string
	var usageLimitStates []time.Time
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		if attempts == 2 {
			require.Len(t, usageLimitStates, 2)
			assert.True(t, usageLimitStates[1].IsZero(), "waiting clears before the next request")
		}
		ch := make(chan inference.Event, 2)
		if attempts == 1 {
			ch <- inference.Event{Err: rateLimited(3600)}
		} else {
			ch <- inference.Event{Content: "done"}
			ch <- inference.Event{Done: true}
		}
		close(ch)
		return ch
	}, turnEmitter{
		onWarning:    func(s string) { warnings = append(warnings, s) },
		onProgress:   func() { progressed++ },
		onUsageLimit: func(at time.Time) { usageLimitStates = append(usageLimitStates, at) },
	}, &retryState)

	require.NoError(t, result.Err)
	assert.Equal(t, 2, attempts)
	require.Len(t, waits.at, 1)
	assert.WithinDuration(t, time.Now().Add(time.Hour), waits.at[0], time.Minute)
	assert.Equal(t, []time.Time{waits.at[0], {}}, usageLimitStates)
	require.Len(t, warnings, 1)
	assert.True(t, strings.HasPrefix(warnings[0], "\nrate limited.\nResuming at "), warnings[0])
	assert.Contains(t, warnings[0], "(in about 1h)")
	assert.Zero(t, retryState.retries, "waiting out a limit spends none of the retry budget")

	before := progressed
	assert.True(t, waits.keepWaiting[0]())
	assert.Equal(t, before+1, progressed, "the wait feeds a delegated turn's stall watchdog")
}

func TestUsageLimitWaitClearsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var states []time.Time
	at := time.Now().Add(time.Hour)
	retried, err := waitOutUsageLimit(ctx, turnEmitter{
		onUsageLimit: func(at time.Time) { states = append(states, at) },
	}, rateLimited(3600), at, nil, func() bool { return true })
	assert.False(t, retried)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []time.Time{at, {}}, states)
}

func TestCollectStreamWithRetryStopsAtAUsageLimitItCannotWaitOut(t *testing.T) {
	tests := []struct {
		name  string
		err   error
		state streamRetryState
	}{
		{name: "longer than a day with no model switch to take the wait over", err: codexUsageLimitResetsIn(104037)},
		{name: "caller caps its retries", err: rateLimited(3600), state: streamRetryState{limit: 1}},
		{name: "waited out too often", err: rateLimited(3600), state: streamRetryState{limitWaits: maxUsageLimitWaits}},
		{name: "unattended turn", err: rateLimited(3600), state: streamRetryState{unattended: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withoutRetryDelay(t)
			waits := stubUsageLimitWait(t)

			attempts := 0
			result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
				attempts++
				ch := make(chan inference.Event, 1)
				ch <- inference.Event{Err: tt.err}
				close(ch)
				return ch
			}, turnEmitter{}, &tt.state)

			require.Error(t, result.Err)
			assert.Equal(t, 1, attempts)
			assert.Empty(t, waits.at)
		})
	}
}

var providerOverloaded = &parallelworks.APIError{StatusCode: http.StatusServiceUnavailable, Status: "503 Service Unavailable", Body: []byte(`{"error":{"message":"upstream overloaded"}}`)}

// failingStream fails its first failures attempts with err and answers the rest.
func failingStream(attempts *int, failures int, err error) func() <-chan inference.Event {
	return func() <-chan inference.Event {
		*attempts++
		ch := make(chan inference.Event, 2)
		if *attempts <= failures {
			ch <- inference.Event{Err: err}
		} else {
			ch <- inference.Event{Content: "done"}
			ch <- inference.Event{Done: true}
		}
		close(ch)
		return ch
	}
}

func TestCollectStreamWithRetryWaitsOutAnOutage(t *testing.T) {
	withoutRetryDelay(t)
	waits := stubOutageWait(t, nil)
	started := time.Now()
	retryState := streamRetryState{}
	attempts := 0
	var warnings []string
	result := collectStreamWithRetry(t.Context(), failingStream(&attempts, maxStreamRetries+2, providerOverloaded), turnEmitter{
		onWarning: func(s string) { warnings = append(warnings, s) },
	}, &retryState)

	require.NoError(t, result.Err)
	assert.Equal(t, maxStreamRetries+3, attempts)
	require.Len(t, *waits, 2, "the request did not keep waiting while the outage lasted")
	assert.InDelta(t, firstOutageRetryDelay, (*waits)[0].Sub(started), float64(firstOutageRetryDelay)/4)
	assert.InDelta(t, 2*firstOutageRetryDelay, (*waits)[1].Sub(started), float64(2*firstOutageRetryDelay)/4, "the waits do not widen")
	require.Len(t, warnings, 2)
	assert.Contains(t, warnings[0], "The request failed (503 Service Unavailable: upstream overloaded), even after 10 retries.\nTrying again in about 1m. Stop the turn to cancel.")
	assert.Contains(t, warnings[1], "The request failed (503 Service Unavailable: upstream overloaded) again.\nTrying again in about 2m.")
}

func TestCollectStreamWithRetryGivesUpOnAnOutageItCannotWaitOut(t *testing.T) {
	for _, tt := range []struct {
		name  string
		state streamRetryState
	}{
		{name: "caller caps its retries", state: streamRetryState{limit: 1}},
		{name: "unattended turn", state: streamRetryState{unattended: true}},
		{name: "waited out for too long", state: streamRetryState{outage: outageWait{since: time.Now().Add(-maxOutageWait)}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			withoutRetryDelay(t)
			waits := stubOutageWait(t, nil)
			attempts := 0
			result := collectStreamWithRetry(t.Context(), failingStream(&attempts, 1000, providerOverloaded), turnEmitter{}, &tt.state)

			require.ErrorIs(t, result.Err, providerOverloaded)
			assert.Equal(t, cmp.Or(tt.state.limit, maxStreamRetries)+1, attempts)
			assert.Empty(t, *waits)
		})
	}
}

func TestCollectStreamWithRetryOutageWaitEndsOnAMoveOrHandoff(t *testing.T) {
	for _, moved := range []bool{true, false} {
		t.Run(fmt.Sprintf("moved=%t", moved), func(t *testing.T) {
			waiting := new(atomic.Bool)
			ended := false
			retryState := streamRetryState{retries: maxStreamRetries, waitingOut: waiting,
				moved:     func() bool { return moved && ended },
				handedOff: func() bool { return !moved && ended },
			}
			waits := stubOutageWait(t, func(_ int, keepWaiting func() bool) {
				require.True(t, waiting.Load(), "the main turn does not read as waiting out an outage")
				require.True(t, keepWaiting())
				ended = true
				require.False(t, keepWaiting(), "the move did not end the wait")
			})
			attempts := 0
			result := collectStreamWithRetry(t.Context(), failingStream(&attempts, 1000, providerOverloaded), turnEmitter{}, &retryState)

			assert.Equal(t, 1, attempts)
			assert.False(t, waiting.Load(), "the turn still reads as waiting after the wait")
			if moved {
				require.ErrorIs(t, result.Err, errMovedDuringWait)
				return
			}
			handoff, ok := errors.AsType[*waitHandoff](result.Err)
			require.True(t, ok, "the handoff ended the request with %v", result.Err)
			assert.True(t, handoff.outage, "the outage wait was handed over as a usage limit")
			assert.True(t, handoff.resumeAt.Equal((*waits)[0]))
		})
	}
}

func TestCollectStreamWithRetryResumesAnOutageWait(t *testing.T) {
	usageWaits := stubUsageLimitWait(t)
	waits := stubOutageWait(t, nil)
	resumeAt := time.Now().Add(3 * time.Minute)
	retryState := streamRetryState{resumeAt: resumeAt, resumeOutage: true}
	attempts := 0
	var warnings []string
	result := collectStreamWithRetry(t.Context(), failingStream(&attempts, 0, nil), turnEmitter{
		onWarning: func(s string) { warnings = append(warnings, s) },
	}, &retryState)

	require.NoError(t, result.Err)
	assert.Equal(t, 1, attempts)
	require.Len(t, *waits, 1)
	assert.True(t, (*waits)[0].Equal(resumeAt))
	assert.Empty(t, usageWaits.at, "the resumed outage waited as a usage limit")
	assert.Empty(t, warnings, "the resumed wait announced the outage again")
}

// A platform model picked while the turn waits out an outage applies at once, and the turn goes on with it.
func TestOutageWaitModelSwitchContinuesOnAnotherPlatformModel(t *testing.T) {
	withoutRetryDelay(t)
	a, requested := outageSwitchAgent(t, "me:openai/down")
	waits := stubOutageWait(t, func(_ int, keepWaiting func() bool) {
		require.True(t, keepWaiting(), "the wait ended with no switch")
		require.Equal(t, " (applies now)", a.heldSettingTiming(), "a pick during the outage wait says it waits for the turn")
		require.True(t, a.changeTurnSettings(serverapi.SessionSettingsPatch{Model: new("me:openai/other")}), "the pick did not wait on the running turn")
		require.False(t, keepWaiting(), "picking another model did not end the wait")
	})

	content, err := a.RunTurn(t.Context(), "keep working marker")
	require.NoError(t, err)
	assert.Equal(t, "platform answer", content)
	require.Len(t, *waits, 1)
	assert.Equal(t, append(slices.Repeat([]string{"me:openai/down"}, maxStreamRetries+1), "me:openai/other"), requested())
	assert.Equal(t, "me:openai/other", a.Model())
	assert.Equal(t, 1, promptCount(a, "keep working marker"), "the switch lost or repeated the prompt")
	assert.False(t, a.outageWaiting.Load())
}

// outageSwitchAgent runs on model against a gateway that answers "me:openai/down" with an overloaded provider and any other model with a reply.
func outageSwitchAgent(t *testing.T, model string) (*Agent, func() []string) {
	t.Helper()
	setTestHome(t)
	var mu sync.Mutex
	var requested []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		requested = append(requested, body.Model)
		mu.Unlock()
		if body.Model == "me:openai/down" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write(providerOverloaded.Body)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"platform answer\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"output\":[]}}\n\n")
	}))
	t.Cleanup(srv.Close)
	a := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: model,
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId(), DisableTools: true,
	})
	suppressAutoName(a)
	a.modelMetadataLoaded = true
	a.responsesModels = map[string]bool{"me:openai/down": true, "me:openai/other": true}
	t.Cleanup(func() { a.Close(t.Context()) })
	_, finish := a.beginTurn()
	t.Cleanup(finish)
	return a, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), requested...)
	}
}

func TestSleepUntil(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		require.NoError(t, sleepUntil(t.Context(), start.Add(95*time.Second), nil))
		assert.Equal(t, 95*time.Second, time.Since(start))

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, sleepUntil(ctx, time.Now().Add(time.Hour), nil), context.Canceled)
		require.NoError(t, sleepUntil(t.Context(), time.Now().Add(-time.Minute), nil))

		polls := 0
		start = time.Now()
		require.NoError(t, sleepUntil(t.Context(), start.Add(time.Hour), func() bool {
			polls++
			return polls < 2
		}))
		assert.Equal(t, 2, polls)
		assert.Equal(t, 2*usageLimitPollPeriod, time.Since(start), "a wait that is no longer wanted ends at the next poll")
	})
}

func TestFormatLimitWait(t *testing.T) {
	assert.Equal(t, "1m", formatLimitWait(10*time.Second))
	assert.Equal(t, "45m", formatLimitWait(45*time.Minute))
	assert.Equal(t, "1h", formatLimitWait(time.Hour+20*time.Second))
	assert.Equal(t, "1h20m", formatLimitWait(80*time.Minute))
	assert.Equal(t, "1d", formatLimitWait(24*time.Hour+10*time.Minute))
	assert.Equal(t, "6d3h", formatLimitWait(6*24*time.Hour+2*time.Hour+40*time.Minute))
}

func TestCollectStreamWithRetryDoesNotRetryNonTransientError(t *testing.T) {
	retryState := streamRetryState{}
	attempts := 0
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 1)
		ch <- inference.Event{Err: errors.New("invalid request")}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)

	require.EqualError(t, result.Err, "invalid request")
	assert.Equal(t, 1, attempts)
}

func TestCollectStreamWithRetryExhaustsRetries(t *testing.T) {
	withoutRetryDelay(t)

	retryState := streamRetryState{unattended: true}
	attempts := 0
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 1)
		ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)

	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
	assert.Equal(t, maxStreamRetries+1, attempts)
}

func TestCollectStreamWithRetrySharesBudget(t *testing.T) {
	withoutRetryDelay(t)

	retryState := streamRetryState{unattended: true}
	firstAttempts := 0
	first := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		firstAttempts++
		ch := make(chan inference.Event, 1)
		if firstAttempts < 3 {
			ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
		} else {
			ch <- inference.Event{Done: true}
		}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)
	require.NoError(t, first.Err)

	secondAttempts := 0
	second := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		secondAttempts++
		ch := make(chan inference.Event, 1)
		ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)

	require.ErrorIs(t, second.Err, io.ErrUnexpectedEOF)
	assert.Equal(t, 3, firstAttempts)
	remaining := maxStreamRetries - 2
	assert.Equal(t, remaining+1, secondAttempts)
	assert.Equal(t, maxStreamRetries, retryState.retries)
}

type streamRoundTripperFunc func(*http.Request) (*http.Response, error)

func (f streamRoundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCollectStreamWithRetryBoundsPhysicalRequests(t *testing.T) {
	withoutRetryDelay(t)

	physicalAttempts := 0
	client := parallelworks.NewClient("https://example.test",
		parallelworks.WithHTTPClient(&http.Client{Transport: streamRoundTripperFunc(func(*http.Request) (*http.Response, error) {
			physicalAttempts++
			return nil, io.ErrUnexpectedEOF
		})}),
		parallelworks.WithRetry(parallelworks.RetryConfig{MaxRetries: 3, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond, Multiplier: 2}),
	)
	retryState := streamRetryState{unattended: true}
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		return inference.Stream(t.Context(), client, "model", nil, nil, "", "", inference.Transport{})
	}, turnEmitter{}, &retryState)

	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
	assert.Equal(t, maxStreamRetries+1, physicalAttempts)
}

func TestInterruptedAssistantContent(t *testing.T) {
	assert.Equal(t,
		"partial\n\n[Response interrupted by a connection error before completion.]",
		interruptedAssistantContent(inference.Result{Content: "partial"}),
	)
	assert.Equal(t,
		"[Response interrupted by a connection error before completion. An incomplete tool call was discarded; no tool was run.]",
		interruptedAssistantContent(inference.Result{ToolCalls: []parallelworks.ToolCall{{}}}),
	)
}

func TestRunTurnRetriesSilentDowngradeStream(t *testing.T) {
	withoutRetryDelay(t)

	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, string(body))
		if strings.Contains(string(body), "reasoning_effort") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"message":"reasoning effort is not supported"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if len(requests) == 2 {
			return
		}
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	agent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL),
		Model:  "model",
		Effort: "high",
	})
	agent.modelMetadataLoaded = true

	content, err := agent.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	assert.Equal(t, "recovered", content)
	assert.Len(t, requests, 3)
	assert.NotContains(t, requests[1], "reasoning_effort")
	assert.Equal(t, requests[1], requests[2])
}

func TestRunTurnPersistsIncompleteResponseMarker(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
	}))
	defer srv.Close()

	sessionID := NewSessionId()
	agent := NewAgent(AgentConfig{
		Client:       parallelworks.NewClient(srv.URL),
		Model:        "model",
		SessionId:    sessionID,
		DisableTools: true,
	})
	agent.modelMetadataLoaded = true

	content, err := agent.RunTurn(t.Context(), "hello")
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Contains(t, content, "partial")
	assert.Contains(t, content, "Response interrupted by a connection error before completion")

	_, messages, _, err := LoadSession(sessionID)
	require.NoError(t, err)
	require.NotEmpty(t, messages)
	assert.Contains(t, chatcontent.Text(messages[len(messages)-1].Content), "Response interrupted by a connection error before completion")
}

// h2cGoAwayServer speaks enough HTTP/2 to answer each connection with SSE
// headers and then close the connection with a graceful GOAWAY, the shape a
// load balancer's connection age limit produces mid-response. Later
// connections get sse instead, so a retry succeeds.
type h2cGoAwayServer struct {
	addr        string
	goAwayConns int
	conns       atomic.Int64
	sse         string
}

func startH2CGoAwayServer(t *testing.T, goAwayConns int, sse string) *h2cGoAwayServer {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	srv := &h2cGoAwayServer{addr: ln.Addr().String(), goAwayConns: goAwayConns, sse: sse}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.serve(t, conn)
		}
	}()
	return srv
}

func (s *h2cGoAwayServer) client() *http.Client {
	transport := &http.Transport{Protocols: &http.Protocols{}}
	transport.Protocols.SetUnencryptedHTTP2(true)
	return &http.Client{Transport: transport}
}

func (s *h2cGoAwayServer) serve(t *testing.T, conn net.Conn) {
	defer conn.Close()
	goAway := s.conns.Add(1) <= int64(s.goAwayConns)

	reader := bufio.NewReader(conn)
	if _, err := io.ReadFull(reader, make([]byte, len(http2.ClientPreface))); err != nil {
		return
	}
	framer := http2.NewFramer(conn, reader)
	if err := framer.WriteSettings(); err != nil {
		return
	}
	var stream uint32
	for done := false; !done; {
		frame, err := framer.ReadFrame()
		if err != nil {
			return
		}
		switch frame := frame.(type) {
		case *http2.SettingsFrame:
			if !frame.IsAck() {
				_ = framer.WriteSettingsAck()
			}
		case *http2.HeadersFrame:
			stream = frame.StreamID
			done = frame.StreamEnded()
		case *http2.DataFrame:
			done = frame.StreamEnded()
		}
	}

	var header bytes.Buffer
	encoder := hpack.NewEncoder(&header)
	if err := encoder.WriteField(hpack.HeaderField{Name: ":status", Value: "200"}); err != nil {
		t.Errorf("write :status header: %s", err)
		return
	}
	if err := encoder.WriteField(hpack.HeaderField{Name: "content-type", Value: "text/event-stream"}); err != nil {
		t.Errorf("write content-type header: %s", err)
		return
	}
	if err := framer.WriteHeaders(http2.HeadersFrameParam{StreamID: stream, BlockFragment: header.Bytes(), EndHeaders: true}); err != nil {
		return
	}
	if goAway {
		_ = framer.WriteData(stream, false, []byte(": keep-alive\n\n"))
		_ = framer.WriteGoAway(stream, http2.ErrCodeNo, nil)
		return
	}
	_ = framer.WriteData(stream, true, []byte(s.sse))
}

// A graceful GOAWAY arrives as an unexported net/http error type, so the
// stream has to mark it by origin rather than by inspecting it.
func TestStartStreamMarksBundledHTTP2GoAway(t *testing.T) {
	srv := startH2CGoAwayServer(t, 1, "")
	client := parallelworks.NewClient("http://"+srv.addr, parallelworks.WithHTTPClient(srv.client()))

	var streamErr error
	for event := range inference.Stream(t.Context(), client, "model", nil, nil, "", "", inference.Transport{}) {
		if event.Err != nil {
			streamErr = event.Err
		}
	}

	require.Error(t, streamErr)
	require.Contains(t, streamErr.Error(), "server sent GOAWAY")
	assert.True(t, isTransientStreamError(streamErr), "not retried: %v (%T)", streamErr, streamErr)
}

func TestCollectStreamWithRetryRecoversFromBundledHTTP2GoAway(t *testing.T) {
	withoutRetryDelay(t)

	srv := startH2CGoAwayServer(t, 1, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\ndata: [DONE]\n\n")
	client := parallelworks.NewClient("http://"+srv.addr, parallelworks.WithHTTPClient(srv.client()))

	var notices []string
	retryState := streamRetryState{}
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		return inference.Stream(t.Context(), client, "model", nil, nil, "", "", inference.Transport{})
	}, turnEmitter{onNotice: func(s string) { notices = append(notices, s) }}, &retryState)

	require.NoError(t, result.Err)
	assert.Equal(t, "recovered", result.Content)
	assert.Equal(t, int64(2), srv.conns.Load())
	require.Len(t, notices, 1)
	assert.Contains(t, notices[0], "Connection interrupted")
}

func TestRunTurnReplaysInterruptedResponse(t *testing.T) {
	setTestHome(t)
	withoutRetryDelay(t)

	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"half an ans\"}}]}\n\n")
			return
		}
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"the whole answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	sessionID := NewSessionId()
	var streamed []string
	agent := NewAgent(AgentConfig{
		Client:       parallelworks.NewClient(srv.URL),
		Model:        "model",
		SessionId:    sessionID,
		DisableTools: true,
		OnContent:    func(chunk string) { streamed = append(streamed, chunk) },
		OnNotice:     func(string) {},
		OnRetract: func(chunk string) bool {
			streamed = slices.DeleteFunc(streamed, func(s string) bool { return s == chunk })
			return true
		},
	})
	agent.modelMetadataLoaded = true

	content, err := agent.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	assert.Equal(t, "the whole answer", content)
	assert.Equal(t, 2, requests)
	assert.Equal(t, []string{"the whole answer"}, streamed)

	_, messages, _, err := LoadSession(sessionID)
	require.NoError(t, err)
	require.NotEmpty(t, messages)
	last := messages[len(messages)-1]
	assert.Equal(t, "assistant", last.Role)
	assert.Equal(t, "the whole answer", chatcontent.Text(last.Content))
	for _, msg := range messages {
		assert.NotContains(t, chatcontent.Text(msg.Content), "Response interrupted by a connection error")
	}
	// The abandoned attempt still spent tokens, so it stays in the session total.
	_, out := agent.usage.ownSnapshot()
	assert.Positive(t, out)
}

// A client told the model read the prompt doesn't give it back when the turn fails, so the conversation has to keep it.
func TestRunTurnKeepsAReadPromptWhenARetryFails(t *testing.T) {
	setTestHome(t)
	withoutRetryDelay(t)

	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"half an ans\"}}]}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"error":{"message":"the allocation ran out"}}`)
	}))
	defer srv.Close()

	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "model", SessionId: NewSessionId(), DisableTools: true})
	agent.modelMetadataLoaded = true
	suppressAutoName(agent)

	var events []string
	for event := range agent.RunTurnStreaming(t.Context(), "hello") {
		if e, ok := event.(AgentStreamEvent); ok && slices.Contains([]string{serverapi.EventPromptRead, "retract", "error"}, e.Type) {
			events = append(events, e.Type)
		}
	}
	agent.WaitForTurn()
	require.Equal(t, []string{serverapi.EventPromptRead, "retract", "error"}, events)
	assert.False(t, agent.promptDropped)
	assert.Equal(t, 1, promptCount(agent, "hello"), "a prompt the client was told the model read was dropped")
}

// The upstream failure arrives inside a 200 as an SSE error event, so there is
// no status code to match on — only the provider's own "you can retry" message.
const upstreamServerErrorSSE = `data: {"type":"error","code":"server_error","message":"An error occurred while processing your request. You can retry your request, or contact us through our help center at help.openai.com if the error persists. Please include the request ID 01234567-89ab-4cde-8f01-23456789abcd in your message."}` + "\n\n"

func TestShouldRetryStreamError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"canceled", context.Canceled, false},
		{"goaway", goAwayError(63), true},
		{"unmarked transport text", errors.New("http2: server sent GOAWAY and closed the connection"), false},
		{"sse server error", &inference.ResponseError{Code: "server_error", Message: "An error occurred while processing your request. You can retry your request."}, true},
		{"sse rate limit", &inference.ResponseError{Code: "rate_limit_exceeded", Message: "Rate limit reached"}, true},
		{"sse overloaded message", &inference.ResponseError{Message: "The engine is currently overloaded, please try again later"}, true},
		{"http 500", &parallelworks.APIError{StatusCode: http.StatusInternalServerError, Body: []byte("boom")}, true},
		{"http 502", &parallelworks.APIError{StatusCode: http.StatusBadGateway}, true},
		{"http 429", &parallelworks.APIError{StatusCode: http.StatusTooManyRequests}, true},
		{"http 400", &parallelworks.APIError{StatusCode: http.StatusBadRequest}, false},
		{"http 400 forwarding a transport failure", &parallelworks.APIError{StatusCode: http.StatusBadRequest, Body: []byte(`event: error` + "\n" + `data: {"error":{"message":"Post \"https://provider.example/v1/chat/completions\": net/http: TLS handshake timeout","type":"error"}}`)}, true},
		{"http 400 echoing an overload phrase from the request", &parallelworks.APIError{StatusCode: http.StatusBadRequest, Body: []byte(`{"error":{"message":"Invalid value for 'content': try again later"}}`)}, false},
		{"http 401", &parallelworks.APIError{StatusCode: http.StatusUnauthorized}, false},
		{"sse error event code", &parallelworks.SSEStreamError{Code: "server_error", Message: "upstream is unreachable"}, true},
		{"sse error event non-retryable code", &parallelworks.SSEStreamError{Code: "invalid_request_error", Message: "bad model"}, false},
		{"context length", &inference.ResponseError{Code: "context_length_exceeded", Message: "context length exceeded"}, false},
		{"tool emulation", &parallelworks.APIError{StatusCode: http.StatusBadGateway, Body: []byte(`{"error":{"code":"tool_call_emulation_failed"}}`)}, false},
		{"invalid model", errors.New("model not found"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, shouldRetryStreamError(tt.err))
		})
	}
}

func TestRunTurnRetriesUpstreamServerError(t *testing.T) {
	setTestHome(t)
	withoutRetryDelay(t)

	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			_, _ = fmt.Fprint(w, upstreamServerErrorSSE)
			return
		}
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"recovered\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"output\":[]}}\n\n")
	}))
	defer srv.Close()

	var notices []string
	agent := NewAgent(AgentConfig{
		Client:       parallelworks.NewClient(srv.URL),
		Model:        "model",
		SessionId:    NewSessionId(),
		DisableTools: true,
		OnNotice:     func(s string) { notices = append(notices, s) },
	})
	agent.modelMetadataLoaded = true
	agent.responsesModels = map[string]bool{"model": true}

	content, err := agent.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	assert.Equal(t, "recovered", content)
	assert.Equal(t, 2, requests)
	require.Len(t, notices, 1)
	assert.Contains(t, notices[0], "The request failed")
	assert.Contains(t, notices[0], "Retrying in about 1s… (attempt 1/10)")
}

func TestRunTurnPreservesPartialAfterExhaustingUpstreamRetries(t *testing.T) {
	setTestHome(t)
	withoutRetryDelay(t)

	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"as far as I got\"}\n\n")
		_, _ = fmt.Fprint(w, upstreamServerErrorSSE)
	}))
	defer srv.Close()

	sessionID := NewSessionId()
	agent := NewAgent(AgentConfig{
		Client:       parallelworks.NewClient(srv.URL),
		Model:        "model",
		SessionId:    sessionID,
		DisableTools: true,
		OnNotice:     func(string) {},
		OnRetract:    func(string) bool { return true },
	})
	agent.modelMetadataLoaded = true
	agent.responsesModels = map[string]bool{"model": true}

	content, err := agent.RunTurn(withUnattendedTurn(t.Context(), true), "hello")
	require.Error(t, err)
	assert.Equal(t, maxStreamRetries+1, requests)
	assert.Contains(t, content, "as far as I got")
	assert.Contains(t, content, "Response interrupted by a connection error before completion")

	_, messages, _, err := LoadSession(sessionID)
	require.NoError(t, err)
	assert.Contains(t, chatcontent.Text(messages[len(messages)-1].Content), "as far as I got")
}

func TestCollectStreamWithRetryRetractsReasoningOnlyPartial(t *testing.T) {
	withoutRetryDelay(t)

	retryState := streamRetryState{}
	attempts, retracted := 0, 0
	var thoughts []string
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 3)
		if attempts == 1 {
			ch <- inference.Event{Reasoning: "half a thought"}
			ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
		} else {
			ch <- inference.Event{Reasoning: "a whole thought"}
			ch <- inference.Event{Content: "answer"}
			ch <- inference.Event{Done: true}
		}
		close(ch)
		return ch
	}, turnEmitter{
		onReasoning: func(s string) { thoughts = append(thoughts, s) },
		onRetract:   func(string) bool { retracted++; return true },
	}, &retryState)

	require.NoError(t, result.Err)
	assert.Equal(t, "answer", result.Content)
	assert.Equal(t, "a whole thought", result.Reasoning)
	assert.Equal(t, 2, attempts)
	assert.Equal(t, 1, retracted)
	assert.Equal(t, []string{"half a thought", "a whole thought"}, thoughts)
}

func TestCollectStreamWithRetryReplaysReasoningOnlyPartialWithoutRetract(t *testing.T) {
	withoutRetryDelay(t)

	retryState := streamRetryState{}
	attempts := 0
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 3)
		if attempts == 1 {
			ch <- inference.Event{Reasoning: "half a thought"}
			ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
		} else {
			ch <- inference.Event{Content: "answer"}
			ch <- inference.Event{Done: true}
		}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)

	require.NoError(t, result.Err)
	assert.Equal(t, "answer", result.Content)
	assert.Equal(t, 2, attempts)
}

func TestCollectStreamWithRetryRetractsThinkingStartOnlyPartial(t *testing.T) {
	withoutRetryDelay(t)

	retryState := streamRetryState{}
	attempts, retracted := 0, 0
	result := collectStreamWithRetry(t.Context(), func() <-chan inference.Event {
		attempts++
		ch := make(chan inference.Event, 3)
		if attempts == 1 {
			ch <- inference.Event{ThinkingStarted: true}
			ch <- inference.Event{Err: inference.MarkTransportError(io.ErrUnexpectedEOF)}
		} else {
			ch <- inference.Event{Content: "answer"}
			ch <- inference.Event{Done: true}
		}
		close(ch)
		return ch
	}, turnEmitter{onRetract: func(string) bool { retracted++; return true }}, &retryState)

	require.NoError(t, result.Err)
	assert.Equal(t, "answer", result.Content)
	assert.Equal(t, 2, attempts)
	assert.Equal(t, 1, retracted)
}
