package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestTaskWaitHandoffCompactsOnlyTheKeptPrompt(t *testing.T) {
	setTestHome(t)
	const prompt = "continue the task marker"
	var requests atomic.Int32
	a := usageTestAgent(t, NewSessionId(), sseHandler(func(body string) (int, string) {
		var chat parallelworks.ChatCompletionRequest
		if err := json.Unmarshal([]byte(body), &chat); err != nil || len(chat.Messages) == 0 {
			t.Errorf("expected a chat request, got %s", body)
		}
		for _, msg := range chat.Messages {
			if msg.Role == "" {
				t.Errorf("empty role on the resumed request: %s", body)
			}
		}
		switch requests.Add(1) {
		case 1:
			return http.StatusTooManyRequests, string(codexUsageLimitResetsIn(3600).Body)
		case 2, 4:
			return http.StatusBadRequest, `{"error":{"message":"context length exceeded"}}`
		case 3:
			return http.StatusServiceUnavailable, `{"error":{"message":"summary unavailable"}}`
		case 5:
			return http.StatusOK, summarySSEResponse
		case 6:
			if !strings.Contains(body, compactSummaryMarker) || strings.Count(body, prompt) != 1 {
				t.Errorf("want the summary and one copy of the task prompt, got %s", body)
			}
			return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\ndata: [DONE]\n\n"
		default:
			return http.StatusBadRequest, `{"error":{"message":"unexpected request"}}`
		}
	}))
	t.Cleanup(func() { a.Close(t.Context()) })
	a.SetMessages(compactTestMessages("old conversation", 4), nil)
	stubUsageLimitWait(t)
	stubOutageWait(t, func(n int, keepWaiting func() bool) {
		if n == 1 {
			a.limitWaitHandoff.Store(true)
			require.False(t, keepWaiting())
		}
	})
	a.limitWaitHandoff.Store(true)
	_, err := a.RunTurn(t.Context(), prompt)
	var limit *waitHandoff
	require.ErrorAs(t, err, &limit)
	require.False(t, limit.outage)
	a.limitWaitHandoff.Store(false)
	_, err = a.RunTurn(withResumedWait(t.Context(), *limit), "")
	var outage *waitHandoff
	require.ErrorAs(t, err, &outage)
	require.True(t, outage.outage)
	a.limitWaitHandoff.Store(false)
	answer, err := a.RunTurn(withResumedWait(t.Context(), *outage), "")
	require.NoError(t, err)
	require.Equal(t, "recovered", answer)
	require.Equal(t, 1, promptCount(a, prompt))
}

func TestTaskWaitHandoffTransfersRetryHistory(t *testing.T) {
	root := &Agent{}
	wait := &waitHandoff{resumeAt: time.Now().Add(time.Minute), outage: true, retry: waitRetryHistory{
		LimitWaits: 2, Retries: maxStreamRetries, RateLimits: 3, RateLimitSpan: time.Minute,
		Outage:     outageHistory{Elapsed: time.Hour, Tries: 4},
		Compaction: outageHistory{Elapsed: 2 * time.Hour, Tries: 5},
		Review:     outageHistory{Elapsed: 3 * time.Hour, Tries: 6},
	}}
	root.endBackgroundRun(t.Context(), SubagentRequest{ID: "task-1"}, "", wait, time.Minute, root.currentSubagentEpoch())
	wire, err := json.Marshal(root.handedOffTaskWaits())
	require.NoError(t, err)
	var waits []handedOffTaskWait
	require.NoError(t, json.Unmarshal(wire, &waits))
	require.Len(t, waits, 1)
	require.Equal(t, wait.retry, waits[0].Retry)
}

func TestTaskWaitHandoffCountsTheCurrentLimitOnce(t *testing.T) {
	for _, runtime := range []string{"platform", "claude"} {
		t.Run(runtime, func(t *testing.T) {
			var a *Agent
			if runtime == "claude" {
				a, _ = claudeCompletionAgent(t)
				t.Setenv("PW_CLAUDE_STREAM_EVENTS", fmt.Sprintf(`[{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d}}]`, time.Now().Add(time.Hour).Unix()))
				t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "You've hit your limit")
			} else {
				a = noticeTurnAgent(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write(codexUsageLimitResetsIn(3600).Body)
				})
			}
			waits := stubUsageLimitWait(t)
			stub := waitForUsageLimit
			waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
				if len(waits.at) == maxUsageLimitWaits-1 {
					a.limitWaitHandoff.Store(true)
					require.False(t, keepWaiting())
				}
				return stub(ctx, at, keepWaiting)
			}

			_, err := a.RunTurn(t.Context(), "keep working")
			var wait *waitHandoff
			require.ErrorAs(t, err, &wait)
			require.Equal(t, maxUsageLimitWaits-1, wait.retry.LimitWaits)
			if runtime == "platform" {
				require.Equal(t, 1, wait.retry.Retries, "lost the first transient error")
			}
			// A second handoff before the wait even starts must not spend it twice.
			_, err = a.RunTurn(withResumedWait(t.Context(), *wait), "")
			var again *waitHandoff
			require.ErrorAs(t, err, &again)
			require.Equal(t, *wait, *again)
			require.Len(t, waits.at, maxUsageLimitWaits)

			a.limitWaitHandoff.Store(false)
			_, err = a.RunTurn(withResumedWait(t.Context(), *again), "")
			require.Error(t, err)
			require.True(t, refusedAtUsageLimit(err), "got %v", err)
			require.Len(t, waits.at, maxUsageLimitWaits+1, "only the interrupted wait should resume")
			require.True(t, waits.at[maxUsageLimitWaits].Equal(wait.resumeAt))
		})
	}
}

func TestTaskWaitHandoffKeepsOutageBackoffAndCutoff(t *testing.T) {
	for _, runtime := range []string{"platform", "claude"} {
		t.Run(runtime, func(t *testing.T) {
			var a *Agent
			var requests func() []string
			if runtime == "claude" {
				a, _ = claudeCompletionAgent(t)
				failClaudeOnce(t, claudeRetried(529))
			} else {
				withoutRetryDelay(t)
				a, requests = outageSwitchAgent(t, "me:openai/down")
			}
			waits := stubOutageWait(t, func(n int, keepWaiting func() bool) {
				require.LessOrEqual(t, n, 3, "continued past the outage cutoff")
				if n == 2 {
					a.limitWaitHandoff.Store(true)
					require.False(t, keepWaiting())
				}
			})
			first := waitHandoff{resumeAt: time.Now(), outage: true, retry: waitRetryHistory{
				LimitWaits: 2, Retries: maxStreamRetries,
				Outage:     outageHistory{Elapsed: time.Hour, Tries: 1},
				Review:     outageHistory{Elapsed: 2 * time.Hour, Tries: 3},
				Compaction: outageHistory{Elapsed: time.Minute, Tries: 2},
			}}
			_, err := a.RunTurn(withResumedWait(t.Context(), first), "keep working")
			var next *waitHandoff
			require.ErrorAs(t, err, &next)
			require.Len(t, *waits, 2)
			require.InDelta(t, 2*firstOutageRetryDelay, time.Until(next.resumeAt), float64(firstOutageRetryDelay)/2)
			require.Equal(t, 2, next.retry.Outage.Tries)
			require.GreaterOrEqual(t, next.retry.Outage.Elapsed, time.Hour)
			require.Equal(t, first.retry.LimitWaits, next.retry.LimitWaits)
			require.Equal(t, first.retry.Review.Tries, next.retry.Review.Tries)
			if runtime == "platform" {
				require.Equal(t, first.retry.Compaction.Tries, next.retry.Compaction.Tries)
				require.Len(t, requests(), 1, "the stream retried from scratch")
			} else {
				failClaudeOnce(t, claudeRetried(529))
			}

			a.limitWaitHandoff.Store(false)
			next.retry.Outage.Elapsed = maxOutageWait
			_, err = a.RunTurn(withResumedWait(t.Context(), *next), "")
			require.Error(t, err)
			require.True(t, outageFailure(err), "got %v", err)
			require.Len(t, *waits, 3)
			if runtime == "platform" {
				require.Len(t, requests(), 2)
			}
		})
	}
}
