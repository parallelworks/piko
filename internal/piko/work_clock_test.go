package piko

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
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

func TestSessionTimeSplitsAForkedSkillItsTurnWaitsOn(t *testing.T) {
	var children atomic.Int32
	rig, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
		if strings.Contains(request.Body, "You are a subagent handling one delegated task.") && children.Add(1) == 1 {
			return workflowReply{Tool: "Bash", Arguments: `{"command":"touch from-the-skill"}`}
		}
		return workflowReply{Text: "done"}
	}, func(_ *clientTestRig, request *serverapi.CreateSessionRequest) {
		request.PermissionMode = "accept-edits"
	})
	skill := skilldef.Skill{Name: "touch-file", UserInvocable: true, Description: "d", Body: "Touch the file.", Fork: true, ForegroundFork: true, Source: skilldef.SourceUser}
	ls.agent.replaceSkillState(map[string]skilldef.Skill{skill.Name: skill}, nil, nil, ls.agent.workspace)
	prompt, ok := ls.agent.ResolveSkill(t.Context(), skill.Name, "")
	require.True(t, ok)
	clock := useFakeWorkTime(&ls.agent.sessionClock)
	stream := rig.runner(t, ls.id).RunTurnStreaming(t.Context(), prompt, nil)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range stream {
		}
	}()
	var approvals []serverapi.ApprovalRequest
	testwait.Within(t, 15*time.Second, "the skill's subagent to ask for approval", func() bool {
		approvals = ls.pendingApprovals()
		return len(approvals) > 0
	})
	clock.pass(30)
	_, err := ls.answerApproval(approvals[0].Id, serverapi.ApprovalAnswer{Allowed: true})
	require.NoError(t, err)
	<-finished
	requireSplit(t, &ls.agent.sessionClock, 0, 0, 30)
}

func TestSessionTimeCountsAHooksCommandAsTools(t *testing.T) {
	agent, _ := newRecordingAgent(t, nil)
	clock := useFakeWorkTime(&agent.sessionClock)
	cfg, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{"Stop": {commandHook(t, "true")}}}})
	require.Empty(t, warnings)
	engine := hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: agent.workspace, OnHookStart: func(string, []string) func() {
		return func() { clock.pass(20) }
	}})
	t.Cleanup(func() { engine.Shutdown(10 * time.Second) })
	agent.AttachHooks(engine)
	_, err := agent.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	require.Empty(t, requireSplit(t, &agent.sessionClock, 0, 20, 0).SlowestTools)
}

func TestSessionTimeCountsModelCallsBetweenTurns(t *testing.T) {
	var clock *fakeWorkTime
	agent, _ := newScriptedAgent(t, nil, func(n int) string {
		clock.pass(10)
		if n == 1 {
			return `{"choices":[{"delta":{"content":"{\"ok\":true,\"reason\":\"done\"}"}}]}`
		}
		return recordedDoneChunk
	})
	clock = useFakeWorkTime(&agent.sessionClock)
	_, _, err := agent.setGoal("the tests pass")
	require.NoError(t, err)
	verdict, err := agent.EvaluateGoal(t.Context(), nil)
	require.NoError(t, err)
	require.True(t, verdict.Met)
	requireSplit(t, &agent.sessionClock, 10, 0, 0)

	for range 6 {
		agent.appendMessage(parallelworks.ChatMessage{Role: "user", Content: strings.Repeat("old conversation ", 50)})
		agent.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "some work"})
	}
	_, compacted, err := agent.CompactConversation(t.Context(), "")
	require.NoError(t, err)
	require.True(t, compacted)
	requireSplit(t, &agent.sessionClock, 20, 0, 0)
}

func TestSessionTimeIsIncompleteAfterATurnThatNeverSavedIt(t *testing.T) {
	setTestHome(t)
	a := usageTestAgent(t, NewSessionId(), http.HandlerFunc(usageTestResponse))
	clock := useFakeWorkTime(&a.sessionClock)
	end := a.sessionClock.beginTurn("")
	clock.pass(5)
	_, err := a.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	end(t.Context())
	resumeUsageTestAgent(t, a, a.sessionId)
	require.False(t, requireSplit(t, &a.sessionClock, 5, 0, 0).Incomplete)

	a.usageRecorder(t.Context(), "conversation").record(a.Model(), inference.Result{Usage: &parallelworks.Usage{PromptTokens: 10}}, nil, nil)
	resumeUsageTestAgent(t, a, a.sessionId)
	require.True(t, requireSplit(t, &a.sessionClock, 5, 0, 0).Incomplete)
	_, err = a.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	resumeUsageTestAgent(t, a, a.sessionId)
	require.True(t, a.sessionClock.report().Incomplete)
}
