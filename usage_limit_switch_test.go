package code

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/require"
)

const limitedModel = "me:codex/limited"

// usageLimitSwitchAgent runs on limitedModel against a gateway that answers it
// with a Codex weekly limit more than a day from resetting and any other
// platform model with a reply.
func usageLimitSwitchAgent(t *testing.T, model string) (*Agent, func() []string) {
	t.Helper()
	setTestHome(t)
	installClaudeTestBinary(t)
	_, err := claudecode.AccountConfig("work", true)
	require.NoError(t, err)
	var mu sync.Mutex
	var requested []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/code/settings" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"settings":{"disableClaudeCode":false}}`)
			return
		}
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
		if body.Model == limitedModel {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write(codexUsageLimitResetsIn(104037).Body)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"platform answer\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"output\":[]}}\n\n")
	}))
	t.Cleanup(srv.Close)
	a := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: model, ClaudeAccount: "work",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId(), DisableTools: true,
	})
	suppressAutoName(a)
	a.modelMetadataLoaded = true
	a.responsesModels = map[string]bool{limitedModel: true, "me:openai/other": true}
	t.Cleanup(func() { a.Close(t.Context()) })
	_, finish := a.beginTurn()
	t.Cleanup(finish)
	return a, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), requested...)
	}
}

// switchModelDuringWait holds a /model pick while the turn waits at its usage limit, as the user would make it.
func switchModelDuringWait(t *testing.T, a *Agent, model string) *usageLimitWaits {
	t.Helper()
	waits := stubUsageLimitWait(t)
	stub := waitForUsageLimit
	waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
		require.True(t, keepWaiting(), "the wait ended with no switch")
		require.True(t, a.changeTurnSettings(serverapi.SessionSettingsPatch{Model: &model}), "the switch did not wait on the running turn")
		require.False(t, keepWaiting(), "switching models did not end the wait")
		return stub(ctx, at, keepWaiting)
	}
	return waits
}

func promptCount(a *Agent, prompt string) int {
	return promptCountIn(a.snapshotMessages(), prompt)
}

func TestUsageLimitModelSwitchContinuesOnAnotherPlatformModel(t *testing.T) {
	a, requested := usageLimitSwitchAgent(t, limitedModel)
	waits := switchModelDuringWait(t, a, "me:openai/other")

	content, err := a.RunTurn(t.Context(), "keep working marker")
	require.NoError(t, err)
	require.Equal(t, "platform answer", content)
	require.Len(t, waits.at, 1)
	require.Equal(t, []string{limitedModel, "me:openai/other"}, requested())
	require.Equal(t, "me:openai/other", a.Model())
	require.Equal(t, serverapi.SessionSettingsPatch{}, a.heldTurnSettings())
	require.Equal(t, 1, promptCount(a, "keep working marker"), "the switch lost or repeated the prompt")
}

func TestUsageLimitModelSwitchHandsAPlatformTurnToClaude(t *testing.T) {
	a, requested := usageLimitSwitchAgent(t, limitedModel)
	switchModelDuringWait(t, a, "claude-code/sonnet")
	exchanges := filepath.Join(t.TempDir(), "exchanges.jsonl")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchanges)

	_, err := a.RunTurn(t.Context(), "keep working marker")
	require.NoError(t, err)
	require.Equal(t, []string{limitedModel}, requested())
	require.Equal(t, "claude-code/sonnet", a.Model())
	require.Equal(t, 1, promptCount(a, "keep working marker"), "the handoff lost or repeated the prompt")
	data, err := os.ReadFile(exchanges)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 1, "Claude did not take the turn over")
	require.Contains(t, lines[0], "keep working marker")
	require.Contains(t, lines[0], switchedModelReminder)
}

func TestUsageLimitModelSwitchHandsAClaudeTurnToThePlatform(t *testing.T) {
	a, requested := usageLimitSwitchAgent(t, "claude-code/sonnet")
	switchModelDuringWait(t, a, "me:openai/other")
	t.Setenv("PW_CLAUDE_STREAM_EVENTS", fmt.Sprintf(`[{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d}}]`, time.Now().Add(3*time.Hour).Unix()))
	t.Setenv("PW_CLAUDE_STREAM_ONCE", filepath.Join(t.TempDir(), "limit-once"))
	t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "You've hit your limit")
	t.Setenv("PW_CLAUDE_CONTEXT_ONCE", filepath.Join(t.TempDir(), "error-once"))
	// The prompt as its user_message showed it, served until the turn settles.
	a.announcePrompt(serverapi.HistoryItem{Kind: "user", Text: "keep working marker"})

	content, err := a.RunTurn(t.Context(), "keep working marker")
	require.NoError(t, err)
	require.Equal(t, "platform answer", content)
	require.Equal(t, []string{"me:openai/other"}, requested())
	require.Equal(t, "me:openai/other", a.Model())
	require.Equal(t, 1, promptCount(a, "keep working marker"), "the handoff lost or repeated the prompt")
	require.Equal(t, 1, promptCount(a, switchedModelReminder))
	require.Equal(t, []string{"keep working marker"}, userTexts(a.ConversationHistory()), "a read before the turn settles shows the prompt twice")
}
