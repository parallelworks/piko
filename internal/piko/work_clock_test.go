package piko

import (
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeWorkTime struct {
	started time.Time
	passed  atomic.Int64
}

func (f *fakeWorkTime) pass(seconds int) { f.passed.Add(int64(time.Duration(seconds) * time.Second)) }

func useFakeWorkTime(c *workClock) *fakeWorkTime {
	f := &fakeWorkTime{started: time.Now()}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = func() time.Time { return f.started.Add(time.Duration(f.passed.Load())) }
	c.last = c.now()
	return f
}

func requireSplit(t *testing.T, c *workClock, ai, tools, waiting int) *serverapi.SessionTime {
	t.Helper()
	report := c.report()
	require.NotNil(t, report)
	require.Equal(t, []int64{int64(ai) * 1000, int64(tools) * 1000, int64(waiting) * 1000}, []int64{report.AiMs, report.ToolsMs, report.WaitingMs})
	return report
}

func TestWorkClockCountsEachMomentOnce(t *testing.T) {
	c := &workClock{}
	clock := useFakeWorkTime(c)
	endTurn := c.beginTurn("")
	clock.pass(10)
	_, endBash := c.beginCall("", "Bash")
	_, endGrep := c.beginCall("", "GrepSearch")
	clock.pass(10)
	endGrep()
	clock.pass(5)
	endBash()
	report := requireSplit(t, c, 10, 15, 0)
	require.Equal(t, []serverapi.ToolTime{{Name: "Bash", DurationMs: 10_000, Calls: 1}, {Name: "GrepSearch", DurationMs: 5_000, Calls: 1}}, report.SlowestTools)

	_, endBash = c.beginCall("", "Bash")
	endApproval := c.beginApproval("")
	clock.pass(20)
	endApproval()
	endBash()
	endTurn(t.Context())
	clock.pass(100)
	requireSplit(t, c, 10, 15, 20)
}

func TestWorkClockSharesTimeBetweenAgents(t *testing.T) {
	c := &workClock{}
	clock := useFakeWorkTime(c)
	endMain := c.beginTurn("")
	first, endFirstTask := c.beginCall("", "Task")
	second, endSecondTask := c.beginCall("", "Task")
	endFirstWait := timeAsDelegated(withWorkCall(t.Context(), first))
	endSecondWait := timeAsDelegated(withWorkCall(t.Context(), second))
	clock.pass(2)
	requireSplit(t, c, 0, 2, 0)

	endA, endB := c.beginTurn("a"), c.beginTurn("b")
	_, endBash := c.beginCall("a", "Bash")
	clock.pass(10)
	requireSplit(t, c, 5, 7, 0)
	endBash()

	endApproval := c.beginApproval("a")
	clock.pass(10)
	requireSplit(t, c, 15, 7, 0)
	endB(t.Context())
	clock.pass(3)
	requireSplit(t, c, 15, 7, 3)
	endApproval()
	endA(t.Context())

	endFirstWait()
	endSecondWait()
	endFirstTask()
	endSecondTask()
	endBackground := c.beginTurn("background")
	endMain(t.Context())
	clock.pass(4)
	endBackground(t.Context())
	requireSplit(t, c, 19, 7, 3)
}

func TestWorkClockTimesAReviewInsideACallAsInference(t *testing.T) {
	c := &workClock{}
	clock := useFakeWorkTime(c)
	endTurn := c.beginTurn("")
	call, endCall := c.beginCall("", "Bash")
	endReview := timeAsInference(withWorkCall(t.Context(), call))
	clock.pass(3)
	endReview()
	clock.pass(2)
	endCall()
	endTurn(t.Context())
	requireSplit(t, c, 3, 2, 0)
}

func TestWorkClockResetDropsWorkStillRunning(t *testing.T) {
	c := &workClock{}
	clock := useFakeWorkTime(c)
	endOld := c.beginTurn("a")
	clock.pass(5)
	c.reset("")
	clock.pass(5)
	require.Nil(t, c.report())
	endNew := c.beginTurn("a")
	endOld(t.Context())
	clock.pass(1)
	endNew(t.Context())
	requireSplit(t, c, 1, 0, 0)
}

func TestSessionTimeSplitsASubagentsWorkAndSurvivesARestart(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var clock atomic.Pointer[fakeWorkTime]
			var parents, children atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					clock.Load().pass(10)
					if children.Add(1) == 1 {
						return workflowReply{Tool: "Bash", Arguments: `{"command":"touch from-the-subagent"}`}
					}
					return workflowReply{Text: "child done"}
				}
				clock.Load().pass(10)
				if parents.Add(1) == 1 {
					return workflowReply{Tool: "Task", Arguments: `{"description":"Make a file","prompt":"touch the file","background":false}`}
				}
				return workflowReply{Text: "all done"}
			}, func(_ *clientTestRig, request *serverapi.CreateSessionRequest) {
				request.PermissionMode = "accept-edits"
			})
			clock.Store(useFakeWorkTime(&ls.agent.sessionClock))
			stream := rig.runner(t, ls.id).RunTurnStreaming(t.Context(), "Delegate it", nil)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				for range stream {
				}
			}()
			var approvals []serverapi.ApprovalRequest
			testwait.Within(t, 15*time.Second, "the subagent to ask for approval", func() bool {
				approvals = ls.pendingApprovals()
				return len(approvals) > 0
			})
			clock.Load().pass(30)
			_, err := ls.answerApproval(approvals[0].Id, serverapi.ApprovalAnswer{Allowed: true})
			require.NoError(t, err)
			<-finished
			require.FileExists(t, filepath.Join(rig.ws, "from-the-subagent"))
			requireSplit(t, &ls.agent.sessionClock, 40, 0, 30)
			assert.Equal(t, 1, ls.agent.sessionClock.byTool["Task"].calls)
			assert.Equal(t, 1, ls.agent.sessionClock.byTool["Bash"].calls)

			rig.server.shutdownAll("other")
			restarted := newAppServer(t.Context(), rig.sdk, "test")
			t.Cleanup(func() { restarted.shutdownAll("other") })
			revived, err := restarted.ensureLive(ls.id, rig.ws, false)
			require.NoError(t, err)
			require.False(t, requireSplit(t, &revived.agent.sessionClock, 40, 0, 30).Incomplete)

			fork, err := forkSavedSession(ls.id, "")
			require.NoError(t, err)
			forked, _, _, err := LoadSession(fork.Id)
			require.NoError(t, err)
			require.Nil(t, forked.workTime)
		})
	}
}

func TestSessionTimeIsIncompleteForWorkBeforeItWasRecorded(t *testing.T) {
	c := &workClock{}
	c.restore(&Session{UsageVersion: 1, usageRecords: []SessionUsage{{}}})
	report := c.report()
	require.NotNil(t, report)
	require.True(t, report.Incomplete)
	require.Contains(t, usageSummary(serverapi.SessionUsage{Time: report}), "was not timed")
}
