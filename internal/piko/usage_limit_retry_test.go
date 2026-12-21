package piko

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

const retryPrompt = "summarize the build log"

func TestUsageLimitRetryPlatform(t *testing.T) {
	url, limited, requests := usageLimitedModel(t)
	rig := newClientTestRigWithModel(t, url)
	ls := rig.server.get(rig.newSession(t))
	retryLimitedTurn(t, rig, ls, func() { limited.Store(false) })

	bodies := requests()
	require.Len(t, bodies, maxUsageLimitWaits+2)
	for _, body := range bodies {
		var request struct{ Model string }
		require.NoError(t, json.Unmarshal([]byte(body), &request))
		require.Equal(t, "o:p/m", request.Model)
		require.Equal(t, 1, strings.Count(body, retryPrompt))
	}
}

func TestUsageLimitRetryClaude(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	_, err := claudecode.CreateAccountConfig(t.Context(), "work")
	require.NoError(t, err)
	exchanges := filepath.Join(t.TempDir(), "exchanges.jsonl")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchanges)
	t.Setenv("PW_CLAUDE_STREAM_EVENTS", fmt.Sprintf(`[{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d}}]`, time.Now().Add(time.Hour).Unix()))
	t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "You've hit your limit")
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet", ClaudeAccount: "work"}, false, false)
	require.NoError(t, err)
	retryLimitedTurn(t, rig, ls, func() {
		t.Setenv("PW_CLAUDE_STREAM_EVENTS", "")
		t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "")
	})

	sent := readClaudeExchangeLog(t, exchanges)
	require.Len(t, sent, maxUsageLimitWaits+2)
	for _, exchange := range sent {
		require.Equal(t, 1, strings.Count(string(exchange.Input), retryPrompt))
	}
}

// Leave the real sleep in place: only /retry can wake the turn before the reset.
func retryLimitedTurn(t *testing.T, rig *clientTestRig, ls *liveSession, liftLimit func()) {
	t.Helper()
	suppressAutoName(ls.agent)
	model, account := ls.agent.Model(), ls.agent.ClaudeAccount()
	conn := newDaemonConn(rig.dial)
	events, _, unwatch := ls.watch(0, false)
	defer unwatch()
	sent, err := conn.sendMessage(t.Context(), ls.id, serverapi.MessageRequest{Text: retryPrompt})
	require.NoError(t, err)
	next := func(want string) serverapi.StreamEvent {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case ev, ok := <-events:
				require.True(t, ok)
				if ev.Type == serverapi.EventUsageLimitWait || terminalTurnEvent(ev) {
					require.Equal(t, sent.TurnId, ev.TurnId)
					require.Equal(t, want, ev.Type, ev.Content)
					return ev
				}
			case <-deadline:
				t.Fatalf("waiting for %s after /retry", want)
			}
		}
	}
	for i := 0; i <= maxUsageLimitWaits; i++ {
		wait := next(serverapi.EventUsageLimitWait)
		require.NotEmpty(t, wait.Content)
		require.NotNil(t, wait.ResumeAt)
		require.True(t, wait.ResumeAt.After(time.Now()))
		require.Equal(t, model, ls.agent.Model())
		require.Equal(t, account, ls.agent.ClaudeAccount())
		if i == maxUsageLimitWaits {
			liftLimit()
		}
		_, err := conn.command(t.Context(), ls.id, "retry", "")
		require.NoError(t, err)
		clear := next(serverapi.EventUsageLimitWait)
		require.Empty(t, clear.Content)
		require.Nil(t, clear.ResumeAt)
	}
	next("done")
	detail, err := conn.sessionDetail(t.Context(), ls.id)
	require.NoError(t, err)
	require.False(t, detail.WaitingForUsageLimit)
	require.Nil(t, detail.UsageLimitResumeAt)
	require.Equal(t, model, detail.Model)
	require.Equal(t, account, detail.ClaudeAccount)
	require.Equal(t, []string{retryPrompt}, userTexts(detail.History))
	require.Equal(t, 1, promptCount(ls.agent, retryPrompt))
}

func TestUsageLimitRetryRejectsIdleSessionAndSubagent(t *testing.T) {
	rig, ls := promptedChildRig(t, http.NotFound)
	conn := newDaemonConn(rig.dial)
	_, err := conn.command(t.Context(), ls.id, "retry", "")
	require.ErrorContains(t, err, "isn't waiting for a usage limit")
	_, err = conn.subagentCommand(t.Context(), ls.id, "task-1", "retry", "")
	require.ErrorContains(t, err, "not available on a subagent")
}
