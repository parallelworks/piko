package code

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestClaudeTurnWaitsOutAUsageLimit(t *testing.T) {
	for _, test := range []struct {
		name       string
		resets     time.Duration
		overage    bool
		maxRetries int
		waits      bool
	}{
		{name: "resets within a day", resets: 3 * time.Hour, waits: true},
		{name: "resets past the longest wait", resets: 30 * time.Hour},
		{name: "extra usage serves the requests", resets: 3 * time.Hour, overage: true},
		{name: "already reset", resets: -time.Hour},
		{name: "caller caps its retries", resets: 3 * time.Hour, maxRetries: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			a.maxRetries = test.maxRetries
			progressed := 0
			a.onStreamProgress = func() { progressed++ }
			waits := stubUsageLimitWait(t)
			resetsAt := time.Now().Add(test.resets).Truncate(time.Second)
			t.Setenv("PW_CLAUDE_STREAM_EVENTS", fmt.Sprintf(`[{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d,"rateLimitType":"five_hour","isUsingOverage":%t}}]`, resetsAt.Unix(), test.overage))
			t.Setenv("PW_CLAUDE_STREAM_ONCE", filepath.Join(t.TempDir(), "limit-once"))
			t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "You've hit your limit")
			t.Setenv("PW_CLAUDE_CONTEXT_ONCE", filepath.Join(t.TempDir(), "error-once"))
			exchanges := filepath.Join(t.TempDir(), "exchanges.jsonl")
			t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchanges)

			_, err := a.RunTurn(t.Context(), "keep working")
			data, readErr := os.ReadFile(exchanges)
			require.NoError(t, readErr)
			if !test.waits {
				require.ErrorContains(t, err, "You've hit your limit")
				require.Empty(t, waits.at)
				require.Len(t, strings.Split(strings.TrimSpace(string(data)), "\n"), 1)
				return
			}
			require.NoError(t, err)
			require.Len(t, waits.at, 1)
			require.True(t, waits.at[0].Equal(resetsAt), "waited until %v, want %v", waits.at[0], resetsAt)
			before := progressed
			require.True(t, waits.keepWaiting[0]())
			require.Equal(t, before+1, progressed, "the wait does not feed a delegated turn's stall watchdog")
			require.Len(t, strings.Split(strings.TrimSpace(string(data)), "\n"), 2, "the turn did not continue after the window reset")
			prompts := 0
			for _, message := range a.snapshotMessages() {
				if message.Role == "user" && strings.Contains(contentText(message.Content), "keep working") {
					prompts++
				}
			}
			require.Equal(t, 1, prompts, "the refused prompt was lost or repeated")
		})
	}
}
