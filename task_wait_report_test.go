package piko

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/require"
)

func TestTaskWaitWithAReportStaysLocal(t *testing.T) {
	setTestHome(t)
	const task = "task-1"
	const direction = "also check lint"
	var requests atomic.Int32
	directed := make(chan struct{})
	root := usageTestAgent(t, NewSessionId(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			_, _ = io.WriteString(w, `{"input_tokens":10}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		switch requests.Add(1) {
		case 1:
			streamModelText(w, "build passed")
			select {
			case <-directed:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, modelStreamEnd)
		case 2:
			if !strings.Contains(string(body), direction) {
				t.Error("the continuation did not consume the direction")
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write(codexUsageLimitResetsIn(3600).Body)
		default:
			streamModelText(w, "lint passed")
			_, _ = io.WriteString(w, modelStreamEnd)
		}
	}))
	root.SetUISend(func(any) bool { return true })
	oldWait := waitForUsageLimit
	t.Cleanup(func() { waitForUsageLimit = oldWait })
	t.Cleanup(func() { root.Close(t.Context()) })
	var waited atomic.Bool
	waitForUsageLimit = func(_ context.Context, _ time.Time, keepWaiting func() bool) error {
		waited.Store(true)
		if _, movable := root.waitingSubagents(); movable {
			t.Error("the pending report must keep the task on this daemon")
		}
		root.subagentById(task).limitWaitHandoff.Store(true)
		if !keepWaiting() {
			t.Error("a stale handoff flag ended the wait despite the pending report")
		}
		return nil
	}

	_, detached, err := root.runSubagent(t.Context(), SubagentRequest{ID: task, Description: "Check the build", Prompt: "check the build", Background: true})
	require.NoError(t, err)
	require.True(t, detached)
	testwait.Within(t, 10*time.Second, "the first text-only reply to start streaming", func() bool {
		child := root.subagentById(task)
		return child != nil && child.taskHasOutput.Load()
	})
	_, delivered := root.DirectSubagent(task, direction)
	close(directed)
	require.True(t, delivered)
	testwait.Within(t, 10*time.Second, "the task to finish", func() bool {
		return root.PendingSubagentWork() || len(root.handedOffTaskWaits()) != 0
	})
	require.True(t, waited.Load())
	require.Empty(t, root.handedOffTaskWaits())
	reports := root.takePendingSubagentResults()
	require.Len(t, reports, 1)
	require.NoError(t, reports[0].err)
	require.Equal(t, "build passed\n\nlint passed", reports[0].content)
	require.False(t, root.subagentById(task).taskHasOutput.Load())
}
