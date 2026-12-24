package piko

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/problems"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func requestFailure(t *testing.T, ctx context.Context, url string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	require.NoError(t, err)
	resp, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	return err
}

func droppingServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTurnErrorTextSaysWhatHappenedInsteadOfGosWords(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	stalled := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(stalled.Close)
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(untrusted.Close)
	stalling, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	stall := requestFailure(t, stalling, stalled.URL)
	certificate := requestFailure(t, t.Context(), untrusted.URL)

	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"a bare deadline":       {context.DeadlineExceeded, "piko didn't get an answer in time. Try again."},
		"a stalled request":     {stall, "127.0.0.1 didn't answer in time. Try again."},
		"a wrapped stall":       {fmt.Errorf("could not reach the platform to check the organization's Claude Code policy: %w", stall), "127.0.0.1 didn't answer in time. Try again."},
		"a refused connection":  {requestFailure(t, t.Context(), closed.URL), "piko couldn't reach 127.0.0.1. Check the network connection and try again."},
		"a dropped connection":  {requestFailure(t, t.Context(), droppingServer(t).URL), "piko couldn't reach 127.0.0.1. Check the network connection and try again."},
		"a reply cut short":     {inference.MarkTransportError(io.ErrUnexpectedEOF), "piko lost its network connection. Check it and try again."},
		"a problem":             {problems.ClaudeTimedOut.New("Claude Code did not answer in time on this computer. Try again.").WithCause(context.DeadlineExceeded), "Claude Code did not answer in time on this computer. Try again."},
		"the platform's answer": {&parallelworks.APIError{StatusCode: http.StatusGatewayTimeout, Status: "504 Gateway Timeout"}, "API error 504 Gateway Timeout"},
		"a failure of its own":  {errors.New("the model refused the request"), "the model refused the request"},
		"a refused certificate": {certificate, certificate.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, turnErrorText(tc.err))
		})
	}
	require.Contains(t, certificate.Error(), "certificate", "a refused certificate lost the words that say what to fix")
}

func TestFailedTurnShowsAndKeepsTheReadableError(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	agent := NewAgent(AgentConfig{Client: newPolicyTestClient(t, droppingServer(t).URL), Model: "claude-code/haiku", Workspace: rig.ws, Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId()})
	t.Cleanup(func() { require.NoError(t, agent.Close(t.Context())) })
	want := "piko couldn't reach 127.0.0.1. Check the network connection and try again."

	var shown []string
	for message := range agent.RunTurnStreaming(t.Context(), "yes remove") {
		if event, ok := message.(AgentStreamEvent); ok && event.Type == "error" {
			shown = append(shown, event.Content)
		}
	}
	require.Equal(t, []string{want}, shown)
	var kept []string
	for _, item := range agent.ConversationHistory() {
		if item.Kind == "error" {
			kept = append(kept, item.Text)
		}
	}
	require.Equal(t, []string{want}, kept)
}
