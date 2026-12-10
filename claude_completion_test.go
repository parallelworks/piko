package code

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/require"
)

func claudeCompletionAgent(t *testing.T) (*Agent, string) {
	t.Helper()
	setTestHome(t)
	installClaudeTestBinary(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/code/settings" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"settings":{"disableClaudeCode":false}}`)
			return
		}
		requests.Add(1)
		http.Error(w, "subscription inference must stay on the host", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { require.Zero(t, requests.Load(), "helper inference contacted a platform inference endpoint") })
	_, err := claudecode.AccountConfig("work", true)
	require.NoError(t, err)
	logPath := filepath.Join(t.TempDir(), "completions.jsonl")
	t.Setenv("PW_CLAUDE_COMPLETION_LOG", logPath)
	a := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "claude-code/sonnet", ClaudeAccount: "work",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId(),
	})
	suppressAutoName(a)
	t.Cleanup(func() { a.Close(t.Context()) })
	return a, logPath
}

func TestClaudeHelperInferenceUsesSelectedAccountWithoutChangingHistory(t *testing.T) {
	a, logPath := claudeCompletionAgent(t)
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "original conversation"})
	before := a.snapshotMessages()
	var progress int
	reply, err := promptCompleter{agent: a}.complete(t.Context(), "haiku", "check the work", func() { progress++ })
	require.NoError(t, err)
	require.Equal(t, "helper reply", reply)
	require.Positive(t, progress)
	require.Equal(t, before, a.snapshotMessages())
	in, out := a.UsageTokens()
	require.EqualValues(t, 9, in)
	require.EqualValues(t, 2, out)
	data, err := os.ReadFile(logPath)
	require.NoError(t, err)
	var request map[string]string
	require.NoError(t, json.Unmarshal(data, &request))
	require.Equal(t, "haiku", request["model"])
	require.Equal(t, "check the work", request["prompt"])
	require.True(t, strings.HasSuffix(request["profile"], filepath.Join("accounts", "work")))
}

func TestClaudeSessionNamesWithHaikuWhenItsAccountOffersIt(t *testing.T) {
	for name, tc := range map[string]struct {
		catalog []string
		want    string
	}{
		"offered":     {catalog: []string{"claude-code/sonnet", "claude-code/haiku"}, want: "haiku"},
		"not offered": {catalog: []string{"claude-code/sonnet"}, want: "sonnet"},
	} {
		t.Run(name, func(t *testing.T) {
			a, logPath := claudeCompletionAgent(t)
			cache := a.claudeModels.forAccount("work")
			cache.mu.Lock()
			for _, id := range tc.catalog {
				cache.models = append(cache.models, parallelworks.ModelEntry{ID: id})
			}
			cache.expires = time.Now().Add(time.Minute)
			cache.mu.Unlock()

			_, err := a.generateName(t.Context(), "the session lease goes stale", a.usageRecorder(t.Context(), "naming"))
			require.NoError(t, err)

			data, err := os.ReadFile(logPath)
			require.NoError(t, err)
			var request map[string]string
			require.NoError(t, json.Unmarshal(data, &request))
			require.Equal(t, tc.want, request["model"])
		})
	}
}

func TestClaudeCompletionCapturesAccountAndModelTogether(t *testing.T) {
	a, logPath := claudeCompletionAgent(t)
	captured := a.completionSettings("")
	_, err := claudecode.AccountConfig("personal", true)
	require.NoError(t, err)
	a.changeTurnSettings(serverapi.SessionSettingsPatch{Model: new("claude-code/opus"), ClaudeAccount: new("personal")})
	result := claudeCompletion(t.Context(), captured, "low", []parallelworks.ChatMessage{{Role: "system", Content: "helper policy"}, {Role: "user", Content: "helper request"}}, nil, 0)
	require.NoError(t, result.Err)
	data, err := os.ReadFile(logPath)
	require.NoError(t, err)
	var request map[string]string
	require.NoError(t, json.Unmarshal(data, &request))
	require.Equal(t, "sonnet", request["model"])
	require.Equal(t, "low", request["effort"])
	require.Equal(t, "helper policy", request["system"])
	require.True(t, strings.HasSuffix(request["profile"], filepath.Join("accounts", "work")))
	require.Equal(t, "personal", a.ClaudeAccount())
	require.Equal(t, "claude-code/opus", a.Model())
}

func TestClaudeGoalCheckerPreservesTheGoalOnFailure(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	_, prompt, err := a.setGoalFrom("all acceptance checks pass", true)
	require.NoError(t, err)
	require.NotEmpty(t, prompt)
	before := a.snapshotMessages()
	t.Setenv("PW_CLAUDE_COMPLETION_REPLY", `{"ok":false,"reason":"checks remain"}`)
	verdict, err := a.EvaluateGoal(t.Context(), nil)
	require.NoError(t, err)
	require.False(t, verdict.Met)
	require.NotEmpty(t, verdict.ContinuePrompt)
	require.True(t, a.GoalStatus().Active)
	require.True(t, a.goalRemote())
	t.Setenv("PW_CLAUDE_COMPLETION_REPLY", "not a completion verdict")
	_, err = a.EvaluateGoal(t.Context(), nil)
	require.Error(t, err)
	require.True(t, a.GoalStatus().Active)
	t.Setenv("PW_CLAUDE_AUTH_SIGNED_OUT", "1")
	_, err = a.EvaluateGoal(t.Context(), nil)
	require.ErrorIs(t, err, claudecode.ErrSignInRequired)
	require.True(t, a.GoalStatus().Active)
	t.Setenv("PW_CLAUDE_AUTH_SIGNED_OUT", "")
	t.Setenv("PW_CLAUDE_COMPLETION_REPLY", `{"ok":true,"reason":"checks passed"}`)
	verdict, err = a.EvaluateGoal(t.Context(), nil)
	require.NoError(t, err)
	require.True(t, verdict.Met)
	require.False(t, a.GoalStatus().Active)
	require.Equal(t, before, a.snapshotMessages())
}

func TestClaudeManualCompactionRebuildsNativeHistory(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	_, err := a.RunTurn(t.Context(), "first request")
	require.NoError(t, err)
	oldID := headerCopy(a).ClaudeSessionID
	for _, message := range compactTestMessages(strings.Repeat("history marker ", 200), 14) {
		a.appendMessage(message)
	}
	before := a.snapshotMessages()
	t.Setenv("PW_CLAUDE_AUTH_SIGNED_OUT", "1")
	_, compacted, err := a.CompactConversation(t.Context(), "preserve the outstanding checks")
	require.ErrorIs(t, err, claudecode.ErrSignInRequired)
	require.False(t, compacted)
	require.Equal(t, before, a.snapshotMessages())
	t.Setenv("PW_CLAUDE_AUTH_SIGNED_OUT", "")
	t.Setenv("PW_CLAUDE_COMPLETION_REPLY", "concise summary of completed work")
	output, compacted, err := a.CompactConversation(t.Context(), "preserve the outstanding checks")
	require.NoError(t, err)
	require.True(t, compacted)
	require.Contains(t, output, "concise summary of completed work")
	require.True(t, a.Compacted())
	_, err = a.RunTurn(t.Context(), "continue after compaction")
	require.NoError(t, err)
	header := headerCopy(a)
	require.NotEqual(t, oldID, header.ClaudeSessionID)
	transcript, err := os.ReadFile(header.ClaudeTranscriptPath)
	require.NoError(t, err)
	require.Contains(t, string(transcript), "concise summary of completed work")
}

func TestClaudeHelperRejectsUnsupportedContentBeforeInference(t *testing.T) {
	a, logPath := claudeCompletionAgent(t)
	for _, message := range []parallelworks.ChatMessage{
		{Role: "assistant", Content: "an assistant turn"},
		{Role: "user", Content: []map[string]string{{"type": "image"}}},
		{Role: "user", Content: "text", ToolCalls: []parallelworks.ToolCall{{Function: parallelworks.FunctionCall{Name: "Bash"}}}},
	} {
		result := claudeCompletion(t.Context(), a.completionSettings(""), "", []parallelworks.ChatMessage{message}, nil, 0)
		require.Error(t, result.Err)
	}
	_, err := os.Stat(logPath)
	require.True(t, os.IsNotExist(err))
}

func TestClaudeNamingAndRecapUseIsolatedInference(t *testing.T) {
	for _, purpose := range []string{"naming", "recap"} {
		t.Run(purpose, func(t *testing.T) {
			a, logPath := claudeCompletionAgent(t)
			t.Setenv("PW_CLAUDE_COMPLETION_REPLY", "Claude parity work")
			var reply string
			var err error
			if purpose == "naming" {
				reply, err = a.generateName(t.Context(), "complete Claude subscription parity", a.usageRecorder(t.Context(), "naming"))
			} else {
				reply, err = a.generateRecap(t.Context(), []parallelworks.ChatMessage{{Role: "user", Content: "complete Claude subscription parity"}})
			}
			require.NoError(t, err)
			require.Equal(t, "Claude parity work", reply)
			data, err := os.ReadFile(logPath)
			require.NoError(t, err)
			require.Contains(t, string(data), "Claude subscription parity")
			require.Empty(t, a.snapshotMessages())
		})
	}
}

func TestClaudeHelpersRetryConnectionsLikeNativeHelpers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		helper string
		err    string
	}{
		{name: "naming retries a dropped connection", helper: "naming"},
		{name: "naming fails on an HTTP error", status: 500, helper: "naming", err: "HTTP 500"},
		{name: "goal check never retries", helper: "goal", err: "retry policy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			t.Setenv("PW_CLAUDE_COMPLETION_EVENTS", fmt.Sprintf(`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":%d,"retry_delay_ms":1,"error_status":%d}`, helperConnectionRetries, tc.status))
			var err error
			if tc.helper == "naming" {
				_, err = a.generateName(t.Context(), "complete Claude subscription parity", a.usageRecorder(t.Context(), "naming"))
			} else {
				_, err = promptCompleter{agent: a}.complete(t.Context(), "haiku", "check the work", nil)
			}
			if tc.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.err)
			}
		})
	}
}

// A helper that asks Claude Code for no retries, like the goal check, still tells an outage from a request that can
// never succeed, by the class Claude Code gives the failure rather than its message.
func TestClaudeHelperFailureClassNamesAnOutage(t *testing.T) {
	reached := fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d}}`, time.Now().Add(time.Hour).Unix())
	for _, tc := range []struct {
		name, class, events string
		outage              bool
	}{
		{name: "server error", class: "server_error", outage: true},
		{name: "rate limited", class: "rate_limit", outage: true},
		{name: "usage limit reached", class: "rate_limit", events: reached},
		{name: "invalid request", class: "unknown"},
		{name: "not signed in", class: "authentication_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			t.Setenv("PW_CLAUDE_COMPLETION_EVENTS", tc.events)
			t.Setenv("PW_CLAUDE_COMPLETION_ERROR", "API Error: synthetic failure")
			t.Setenv("PW_CLAUDE_COMPLETION_ERROR_CLASS", tc.class)
			_, err := promptCompleter{agent: a}.complete(t.Context(), "", "check the work", nil)
			require.ErrorContains(t, err, "API Error: synthetic failure")
			require.Equal(t, tc.outage, outageFailure(err))
		})
	}
}
