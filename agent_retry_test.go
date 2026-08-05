package code

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
)

func TestIsTransientStreamError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"context canceled", context.Canceled, false},
		{"context deadline", context.DeadlineExceeded, false},
		{"opaque context cancel", &net.OpError{Op: "read", Err: errors.New("context canceled")}, false},
		{"opaque context deadline", &net.OpError{Op: "read", Err: errors.New("context deadline exceeded")}, false},
		{"goaway", http2.GoAwayError{LastStreamID: 63, ErrCode: http2.ErrCodeNo}, true},
		{"wrapped goaway", fmt.Errorf("stream: %w", http2.GoAwayError{LastStreamID: 63}), true},
		{"unexpected eof", io.ErrUnexpectedEOF, true},
		{"wrapped unexpected eof", fmt.Errorf("read response body: %w", io.ErrUnexpectedEOF), true},
		{"eof", io.EOF, true},
		{"connection reset", &net.OpError{Op: "read", Err: errors.New("connection reset by peer")}, true},
		{"timeout", timeoutError{}, true},
		{"bad request", errors.New("400 invalid model"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isTransientStreamError(tt.err))
		})
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func withoutRetryDelay(t *testing.T) {
	t.Helper()
	oldWait := waitForTransientStreamRetry
	waitForTransientStreamRetry = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { waitForTransientStreamRetry = oldWait })
}

func TestIsContextError(t *testing.T) {
	assert.True(t, isContextError(context.Canceled))
	assert.True(t, isContextError(fmt.Errorf("request failed: %w", context.DeadlineExceeded)))
	assert.True(t, isContextError(errors.New("request failed: context canceled")))
	assert.False(t, isContextError(io.ErrUnexpectedEOF))
}

func TestTransientStreamRetryDelay(t *testing.T) {
	assert.Equal(t, 800*time.Millisecond, transientStreamRetryDelay(0, 0))
	assert.Equal(t, time.Second, transientStreamRetryDelay(0, 0.5))
	assert.Equal(t, 1200*time.Millisecond, transientStreamRetryDelay(0, 1))
	assert.Equal(t, 4*time.Second, transientStreamRetryDelay(2, 0.5))
}

func TestCollectStreamWithRetry(t *testing.T) {
	withoutRetryDelay(t)

	retryState := transientStreamRetryState{}
	attempts := 0
	var notices []string
	result := collectStreamWithRetry(t.Context(), func() <-chan streamEvent {
		attempts++
		ch := make(chan streamEvent, 2)
		if attempts < 3 {
			ch <- streamEvent{Err: io.ErrUnexpectedEOF}
		} else {
			ch <- streamEvent{Content: "done"}
			ch <- streamEvent{Done: true}
		}
		close(ch)
		return ch
	}, turnEmitter{onNotice: func(s string) { notices = append(notices, s) }}, &retryState)

	require.NoError(t, result.Err)
	assert.Equal(t, "done", result.Content)
	assert.Equal(t, 3, attempts)
	require.Len(t, notices, 2)
	assert.Equal(t, "\nConnection interrupted (unexpected EOF).\nReconnecting in about 1s… (attempt 1/3)\n\n", notices[0])
	assert.Equal(t, "\nConnection interrupted (unexpected EOF).\nReconnecting in about 2s… (attempt 2/3)\n\n", notices[1])
}

func TestCollectStreamWithRetryStopsAfterPartialText(t *testing.T) {
	retryState := transientStreamRetryState{}
	attempts := 0
	var chunks []string
	result := collectStreamWithRetry(t.Context(), func() <-chan streamEvent {
		attempts++
		ch := make(chan streamEvent, 2)
		ch <- streamEvent{Content: "partial"}
		ch <- streamEvent{Err: io.ErrUnexpectedEOF}
		close(ch)
		return ch
	}, turnEmitter{onChunk: func(s string) { chunks = append(chunks, s) }}, &retryState)

	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
	assert.Equal(t, "partial", result.Content)
	assert.Equal(t, 1, attempts)
	assert.Equal(t, []string{"partial"}, chunks)
}

func TestCollectStreamWithRetryStopsAfterPartialToolCall(t *testing.T) {
	retryState := transientStreamRetryState{}
	attempts := 0
	idx := int64(0)
	result := collectStreamWithRetry(t.Context(), func() <-chan streamEvent {
		attempts++
		ch := make(chan streamEvent, 2)
		ch <- streamEvent{ToolCallDeltas: []parallelworks.ToolCall{{
			Index:    &idx,
			Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":`},
		}}}
		ch <- streamEvent{Err: http2.GoAwayError{LastStreamID: 271, ErrCode: http2.ErrCodeNo}}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)

	require.Error(t, result.Err)
	require.Len(t, result.ToolCalls, 1)
	assert.Equal(t, 1, attempts)
}

func TestCollectStreamWithRetryUsesContextErrorAfterStreamCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	retryState := transientStreamRetryState{}
	result := collectStreamWithRetry(ctx, func() <-chan streamEvent {
		cancel()
		ch := make(chan streamEvent, 1)
		ch <- streamEvent{Err: errors.New("request failed: context canceled")}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)

	require.ErrorIs(t, result.Err, context.Canceled)
}

func TestCollectStreamWithRetryCancellationDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	retryState := transientStreamRetryState{}
	attempts := 0
	noticed := make(chan struct{})
	done := make(chan StreamResult, 1)
	go func() {
		done <- collectStreamWithRetry(ctx, func() <-chan streamEvent {
			attempts++
			ch := make(chan streamEvent, 1)
			ch <- streamEvent{Err: io.ErrUnexpectedEOF}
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

func TestCollectStreamWithRetryDoesNotRetryNonTransientError(t *testing.T) {
	retryState := transientStreamRetryState{}
	attempts := 0
	result := collectStreamWithRetry(t.Context(), func() <-chan streamEvent {
		attempts++
		ch := make(chan streamEvent, 1)
		ch <- streamEvent{Err: errors.New("invalid request")}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)

	require.EqualError(t, result.Err, "invalid request")
	assert.Equal(t, 1, attempts)
}

func TestCollectStreamWithRetryExhaustsRetries(t *testing.T) {
	withoutRetryDelay(t)

	retryState := transientStreamRetryState{}
	attempts := 0
	result := collectStreamWithRetry(t.Context(), func() <-chan streamEvent {
		attempts++
		ch := make(chan streamEvent, 1)
		ch <- streamEvent{Err: io.ErrUnexpectedEOF}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)

	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
	assert.Equal(t, maxTransientStreamRetries+1, attempts)
}

func TestCollectStreamWithRetrySharesBudget(t *testing.T) {
	withoutRetryDelay(t)

	retryState := transientStreamRetryState{}
	firstAttempts := 0
	first := collectStreamWithRetry(t.Context(), func() <-chan streamEvent {
		firstAttempts++
		ch := make(chan streamEvent, 1)
		if firstAttempts < 3 {
			ch <- streamEvent{Err: io.ErrUnexpectedEOF}
		} else {
			ch <- streamEvent{Done: true}
		}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)
	require.NoError(t, first.Err)

	secondAttempts := 0
	second := collectStreamWithRetry(t.Context(), func() <-chan streamEvent {
		secondAttempts++
		ch := make(chan streamEvent, 1)
		ch <- streamEvent{Err: io.ErrUnexpectedEOF}
		close(ch)
		return ch
	}, turnEmitter{}, &retryState)

	require.ErrorIs(t, second.Err, io.ErrUnexpectedEOF)
	assert.Equal(t, 3, firstAttempts)
	assert.Equal(t, 2, secondAttempts)
	assert.Equal(t, maxTransientStreamRetries, retryState.retries)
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
	retryState := transientStreamRetryState{}
	result := collectStreamWithRetry(t.Context(), func() <-chan streamEvent {
		return startStream(t.Context(), client, "model", nil, nil, "", "")
	}, turnEmitter{}, &retryState)

	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
	assert.Equal(t, maxTransientStreamRetries+1, physicalAttempts)
}

func TestInterruptedAssistantContent(t *testing.T) {
	assert.Equal(t,
		"partial\n\n[Response interrupted by a connection error before completion.]",
		interruptedAssistantContent(StreamResult{Content: "partial"}),
	)
	assert.Equal(t,
		"[Response interrupted by a connection error before completion. An incomplete tool call was discarded; no tool was run.]",
		interruptedAssistantContent(StreamResult{ToolCalls: []parallelworks.ToolCall{{}}}),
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
	assert.Contains(t, contentText(messages[len(messages)-1].Content), "Response interrupted by a connection error before completion")
}
