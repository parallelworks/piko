package code

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/require"
)

func TestClaudeUsageLimitUsesTheQueuedAccount(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		for _, duringWait := range []bool{false, true} {
			for _, accepted := range []bool{false, true} {
				t.Run(fmt.Sprintf("hosted=%t/during-wait=%t/accepted=%t", hosted, duringWait, accepted), func(t *testing.T) {
					rig := newClientTestRig(t)
					installClaudeTestBinary(t)
					for _, name := range []string{"work", "personal"} {
						_, err := claudecode.AccountConfig(name, true)
						require.NoError(t, err)
					}
					ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet", ClaudeAccount: "work"}, false, false)
					require.NoError(t, err)
					a := ls.agent
					suppressAutoName(a)
					finish := ls.finishTurn
					if hosted {
						startTestTurn(ls)
					} else {
						a.turnHold = nil
						_, finish = a.beginTurn()
					}
					finish = sync.OnceFunc(finish)
					defer finish()
					a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "original history marker"})
					a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "original answer marker"})
					queued, continued := false, false
					timing := "applies after this turn"
					if hosted && duringWait {
						timing = "applies now"
					}
					selectAccount := func() {
						queued = true
						_, err := handleClaudeCode(t.Context(), a, "use personal")
						require.NoError(t, err)
						require.Contains(t, announced(a), "Claude Code account: personal ("+timing+")")
						require.Equal(t, "work", a.ClaudeAccount())
						require.True(t, a.changeTurnSettings(serverapi.SessionSettingsPatch{Model: new("claude-code/opus"), Effort: new("low"), Allocation: new("next-allocation")}))
					}
					a.onStreamProgress = func() {
						if !duringWait && !queued {
							selectAccount()
						}
						if a.ClaudeAccount() == "personal" {
							continued = true
							require.Equal(t, "claude-code/opus", a.Model(), "the turn waiting at the limit did not take the queued model")
							require.Equal(t, "low", a.Effort())
							require.Equal(t, "next-allocation", a.Allocation())
						}
					}
					waits := stubUsageLimitWait(t)
					if duringWait {
						stub := waitForUsageLimit
						waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
							require.True(t, keepWaiting(), "a wait with no queued switch ended early")
							if hosted {
								// What the daemon records from the turn's usage-limit event, which RunTurn here does not send.
								ls.emit(serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, Content: "waiting"})
								defer ls.emit(serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait})
							}
							selectAccount()
							require.False(t, keepWaiting(), "selecting another account did not end the old account's wait")
							return stub(ctx, at, keepWaiting)
						}
					}
					reset := 6 * 24 * time.Hour
					events := ""
					if accepted {
						events = `{"type":"assistant","message":{"id":"before-limit","content":[{"type":"text","text":"accepted answer marker"}]}},`
					}
					t.Setenv("PW_CLAUDE_STREAM_EVENTS", fmt.Sprintf(`[%s{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d}}]`, events, time.Now().Add(reset).Unix()))
					t.Setenv("PW_CLAUDE_STREAM_ONCE", filepath.Join(t.TempDir(), "limit-once"))
					t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "You've hit your limit")
					t.Setenv("PW_CLAUDE_CONTEXT_ONCE", filepath.Join(t.TempDir(), "error-once"))
					exchanges := filepath.Join(t.TempDir(), "exchanges.jsonl")
					profiles := filepath.Join(t.TempDir(), "profiles.jsonl")
					t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchanges)
					t.Setenv("PW_CLAUDE_PROFILE_LOG", profiles)

					_, err = a.RunTurn(t.Context(), "keep working marker")
					require.NoError(t, err)
					require.True(t, continued, "the turn did not continue on the selected account")
					require.Equal(t, "personal", settings.LoadCode().ClaudeAccount)
					if duringWait {
						require.Len(t, waits.at, 1)
					} else {
						require.Empty(t, waits.at, "the queued account waited for the old account's reset")
					}
					prompts := 0
					for _, message := range a.snapshotMessages() {
						if message.Role == "user" && strings.Contains(contentText(message.Content), "keep working marker") {
							prompts++
						}
					}
					require.Equal(t, 1, prompts, "the handoff lost or repeated the prompt")
					data, err := os.ReadFile(exchanges)
					require.NoError(t, err)
					lines := strings.Split(strings.TrimSpace(string(data)), "\n")
					require.Len(t, lines, 2)
					var first, second struct {
						Input  json.RawMessage `json:"input"`
						Resume string          `json:"resume"`
					}
					require.NoError(t, json.Unmarshal([]byte(lines[0]), &first))
					require.NoError(t, json.Unmarshal([]byte(lines[1]), &second))
					require.NotEqual(t, first.Resume, second.Resume, "the handoff reused the failed runtime")
					transcript, err := os.ReadFile(second.Resume)
					require.NoError(t, err)
					require.Contains(t, string(transcript), "original history marker")
					require.Contains(t, string(transcript), "original answer marker")
					if accepted {
						require.NotContains(t, string(second.Input), "keep working marker")
						require.Contains(t, string(transcript), "keep working marker")
						require.Contains(t, string(transcript), "accepted answer marker")
					} else {
						require.Contains(t, string(second.Input), "keep working marker")
					}
					data, err = os.ReadFile(profiles)
					require.NoError(t, err)
					var used []string
					for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
						var entry struct {
							Profile string   `json:"profile"`
							Args    []string `json:"args"`
						}
						require.NoError(t, json.Unmarshal([]byte(line), &entry))
						for _, arg := range entry.Args {
							if arg == "--replay-user-messages" {
								used = append(used, filepath.Base(entry.Profile))
							}
						}
					}
					require.Equal(t, []string{"work", "personal"}, used)
					require.Equal(t, serverapi.SessionSettingsPatch{}, a.heldTurnSettings(), "the limit left settings held for the turn's end")
					finish()
					require.Equal(t, "personal", a.ClaudeAccount())
					require.Equal(t, "claude-code/opus", a.Model())
					require.Equal(t, "low", a.Effort())
					require.Equal(t, "next-allocation", a.Allocation())
				})
			}
		}
	}
}

func TestClaudeTurnWaitsOutAUsageLimit(t *testing.T) {
	for _, test := range []struct {
		name       string
		resets     time.Duration
		overage    bool
		maxRetries int
		reselect   bool
		unattended bool
		waits      bool
	}{
		{name: "resets within a day", resets: 3 * time.Hour, waits: true},
		{name: "reselecting the same account keeps waiting", resets: 3 * time.Hour, reselect: true, waits: true},
		{name: "weekly limit resets days later", resets: 6 * 24 * time.Hour, waits: true},
		{name: "extra usage serves the requests", resets: 3 * time.Hour, overage: true},
		{name: "already reset", resets: -time.Hour},
		{name: "caller caps its retries", resets: 3 * time.Hour, maxRetries: 1},
		{name: "unattended turn", resets: 3 * time.Hour, unattended: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			a.maxRetries = test.maxRetries
			progressed := 0
			a.onStreamProgress = func() { progressed++ }
			waits := stubUsageLimitWait(t)
			if test.reselect {
				_, finish := a.beginTurn()
				defer finish()
				stub := waitForUsageLimit
				waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
					message, err := handleClaudeCode(ctx, a, "use work")
					require.NoError(t, err)
					require.Equal(t, "Already using Claude Code account: work", message)
					require.True(t, keepWaiting(), "reselecting the limited account ended the wait")
					require.Nil(t, a.heldTurnSettings().ClaudeAccount)
					return stub(ctx, at, keepWaiting)
				}
			}
			resetsAt := time.Now().Add(test.resets).Truncate(time.Second)
			t.Setenv("PW_CLAUDE_STREAM_EVENTS", fmt.Sprintf(`[{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d,"rateLimitType":"five_hour","isUsingOverage":%t}}]`, resetsAt.Unix(), test.overage))
			t.Setenv("PW_CLAUDE_STREAM_ONCE", filepath.Join(t.TempDir(), "limit-once"))
			t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "You've hit your limit")
			t.Setenv("PW_CLAUDE_CONTEXT_ONCE", filepath.Join(t.TempDir(), "error-once"))
			exchanges := filepath.Join(t.TempDir(), "exchanges.jsonl")
			t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchanges)

			_, err := a.RunTurn(withUnattendedTurn(t.Context(), test.unattended), "keep working")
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
