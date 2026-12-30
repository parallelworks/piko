//go:build !windows

package piko

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestHandoffTaskWaitStaysActiveThroughResume(t *testing.T) {
	ls, _, requests := taskWaitingAtALimit(t, nil)
	root := ls.agent
	ls.handOffLimitWait()
	awaitFiledTaskWait(t, ls)
	id := root.handedOffTaskWaits()[0].Task
	checkRunning := func() {
		t.Helper()
		require.True(t, root.busy())
		require.Equal(t, 1, root.pendingBackgroundAgents())
		require.Equal(t, serverapi.SubagentRunning, root.Subagents()[0].Status)
		require.ErrorIs(t, root.DismissSubagent(id), errSubagentRunning)
	}
	checkRunning()
	waits, epoch := root.takeTaskWaits()
	checkRunning()
	require.False(t, ls.handoffMovable())
	again, _ := root.takeTaskWaits()
	require.Empty(t, again)
	_, delivered := root.DirectSubagent(id, "also run the lint check")
	require.True(t, delivered)
	root.resumeTaskWaits(ls.ctx, waits, epoch)
	testwait.Within(t, 10*time.Second, "the resumed task to report", func() bool { return len(backgroundReports(root)) == 1 })
	require.Len(t, requests(), 2)
	require.Contains(t, requests()[1], "also run the lint check")
}

func transferredTaskWaits(t *testing.T, root *Agent) []handedOffTaskWait {
	t.Helper()
	wire, err := json.Marshal(root.handedOffTaskWaits())
	require.NoError(t, err)
	var waits []handedOffTaskWait
	require.NoError(t, json.Unmarshal(wire, &waits))
	return waits
}

func TestHandoffKeepsCustomAgentLocal(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(usageTestResponse))
	t.Cleanup(srv.Close)
	for _, name := range []string{"default", "reviewer"} {
		t.Run(name, func(t *testing.T) {
			root := NewAgent(AgentConfig{
				Client: parallelworks.NewClient(srv.URL), Model: "m", Workspace: t.TempDir(), Mode: permissions.ModeBypass,
				Agents: staticAgentCatalog(map[string]agentdef.Def{name: {Name: name, Source: adhocAgentSource, PermissionMode: "read-only"}}),
			})
			t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
			root.modelMetadataLoaded = true
			const id = "task-1"
			_, err := root.runSubagentBlocking(t.Context(), SubagentRequest{ID: id, Prompt: "review", Type: name})
			require.NoError(t, err)
			child := root.subagents[id]
			require.Equal(t, permissions.ModeReadOnly, child.engine.Mode())
			root.agents, child.agents = staticAgentCatalog(nil), staticAgentCatalog(nil)
			root.registerBackgroundRun(id, func() {}, root.currentSubagentEpoch())
			_, finish := child.beginTurn()
			defer finish()
			child.subagentWaiting.Store(true)
			_, movable := root.waitingSubagents()
			require.False(t, movable)
			child.limitWaitHandoff.Store(true)
			require.False(t, child.handingOffLimitWait())
		})
	}
}

func TestHandoffPinsBuiltInTaskDefinition(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Model: "m", Workspace: t.TempDir(), Mode: permissions.ModeBypass, SessionId: NewSessionId()})
	t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
	for _, id := range []string{"task-1", "task-2"} {
		childID := SubagentSessionId(root.sessionId, id)
		require.NoError(t, SaveSession(&Session{Id: childID, AgentType: "explore", Depth: 1, Model: root.Model()}))
		require.NoError(t, AppendMessageAs(childID, parallelworks.ChatMessage{Role: "user", Content: "review"}, ""))
	}
	root.rehydrateSubagents(t.Context())
	child := root.subagents["task-1"]
	root.registerBackgroundRun(child.taskId, func() {}, root.currentSubagentEpoch())
	_, finish := child.beginTurn()
	child.subagentWaiting.Store(true)
	_, movable := root.waitingSubagents()
	finish()
	require.True(t, movable)
	child.limitWaitHandoff.Store(true)
	require.True(t, child.handingOffLimitWait())
	root.endBackgroundRun(t.Context(), SubagentRequest{ID: child.taskId}, "", &waitHandoff{}, time.Minute, root.currentSubagentEpoch())

	adopted := NewAgent(AgentConfig{
		Model: "m", Workspace: root.workspace, Mode: permissions.ModeBypass, SessionId: root.sessionId,
		Agents: staticAgentCatalog(map[string]agentdef.Def{"explore": {Name: "explore", Source: adhocAgentSource, Prompt: "custom prompt"}}),
	})
	t.Cleanup(func() { require.NoError(t, adopted.Close(t.Context())) })
	adopted.rehydrateSubagents(t.Context(), transferredTaskWaits(t, root)...)
	revived, idle := adopted.subagents["task-1"], adopted.subagents["task-2"]
	require.NotNil(t, revived)
	require.Equal(t, permissions.ModeReadOnly, revived.engine.Mode())
	require.False(t, revived.hasTool("WriteFile"))
	require.Contains(t, revived.promptSuffix(), agentdef.BuiltIn()["explore"].Prompt)
	require.Equal(t, permissions.ModeBypass, idle.engine.Mode())
	require.Contains(t, idle.promptSuffix(), "custom prompt")
	idle.limitWaitHandoff.Store(true)
	require.False(t, idle.handingOffLimitWait())
}

func TestHandoffRejectsUnverifiedTaskType(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Model: "m", Workspace: t.TempDir(), Mode: permissions.ModeBypass, SessionId: NewSessionId()})
	t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
	waits := []handedOffTaskWait{
		{Task: "task-1"},
		{Task: "task-2", BuiltInType: "explore"},
		{Task: "task-3", BuiltInType: "reviewer"},
	}
	for _, wait := range waits {
		name := "default"
		if wait.Task == "task-3" {
			name = "reviewer"
		}
		childID := SubagentSessionId(root.sessionId, wait.Task)
		require.NoError(t, SaveSession(&Session{Id: childID, AgentType: name, Depth: 1, Model: root.Model()}))
		require.NoError(t, AppendMessageAs(childID, parallelworks.ChatMessage{Role: "user", Content: "review"}, ""))
	}
	root.rehydrateSubagents(t.Context(), waits...)
	require.Empty(t, root.subagents)
	epoch := root.stageTaskWaits(waits, true)
	root.resumeTaskWaits(t.Context(), waits, epoch)
	results := root.takePendingSubagentResults()
	require.Len(t, results, len(waits))
	for _, result := range results {
		require.ErrorIs(t, result.err, errTaskWaitLost)
	}
}

func TestHandoffRehydratesRemoteTaskSettings(t *testing.T) {
	setTestHome(t)
	const id = "task-1"
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Model: "claude-code/default", Effort: "low", Allocation: "first"})
	t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
	session := &Session{Id: NewSessionId()}
	require.NoError(t, SaveSession(session))
	child := fakeBackgroundTask(t, root, id)
	childID := SubagentSessionId(session.Id, id)
	require.NoError(t, SaveSession(&Session{Id: childID, Depth: 1, Model: child.Model(), Allocation: child.Allocation(), ClaudeSessionID: "previous"}))
	require.NoError(t, AppendMessageAs(childID, parallelworks.ChatMessage{Role: "user", Content: "review the changes"}, ""))
	root.endBackgroundRun(t.Context(), SubagentRequest{ID: id, remote: true}, "", &waitHandoff{}, time.Minute, root.currentSubagentEpoch())
	child.SetModel("org:provider/model")
	child.SetAllocation("review")
	child.SetEffort("xhigh")
	root.SetAllocation("other")
	waits := transferredTaskWaits(t, root)

	adopted := NewAgent(AgentConfig{
		Workspace: root.workspace, Model: root.Model(), Allocation: root.Allocation(), Mode: permissions.ModeBypass, Effort: "low",
	})
	t.Cleanup(func() { require.NoError(t, adopted.Close(t.Context())) })
	adopted.engine.SetRemoteCeiling(permissions.ModeAcceptEdits)
	adopted.resumeLoadedSession(t.Context(), session, nil, nil, waits)
	revived := adopted.subagents[id]
	require.NotNil(t, revived)
	require.Equal(t, "org:provider/model", revived.Model())
	require.Equal(t, "review", revived.EffectiveAllocation())
	require.False(t, revived.session.hasClaudeRuntime())
	require.Equal(t, "xhigh", revived.Effort())
	require.Equal(t, "claude-code/default", adopted.Model())
	require.Equal(t, "other", adopted.Allocation())
	require.Equal(t, "low", adopted.Effort())
	require.True(t, revived.spawnedRemotely)
	require.True(t, revived.engine.RemoteTurn())
	require.Equal(t, permissions.ModeAcceptEdits, revived.engine.TurnMode())
}

func TestHandoffKeepsEmptyTaskAllocationWithoutChangingIdleChildren(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Model: "me:provider/one", SessionId: NewSessionId()})
	t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
	for _, id := range []string{"task-1", "task-2"} {
		childID := SubagentSessionId(root.sessionId, id)
		require.NoError(t, SaveSession(&Session{Id: childID, Model: "me:provider/one", Depth: 1}))
		require.NoError(t, AppendMessageAs(childID, parallelworks.ChatMessage{Role: "user", Content: "check"}, ""))
		require.NoError(t, AppendMessageAs(childID, parallelworks.ChatMessage{Role: "assistant", Content: "done", ResponsesOutput: []any{"model-specific"}}, ""))
	}
	child := fakeBackgroundTask(t, root, "task-1")
	child.SetModel("me:provider/two")
	root.SetAllocation("new")
	root.endBackgroundRun(t.Context(), SubagentRequest{ID: "task-1"}, "", &waitHandoff{}, time.Minute, root.currentSubagentEpoch())
	waits := transferredTaskWaits(t, root)
	adopted := NewAgent(AgentConfig{Workspace: root.workspace, Model: root.Model(), SessionId: root.sessionId, Allocation: root.Allocation()})
	t.Cleanup(func() { require.NoError(t, adopted.Close(t.Context())) })
	adopted.rehydrateSubagents(t.Context(), waits...)
	require.Len(t, adopted.subagents, 2)
	require.Equal(t, "me:provider/two", adopted.subagents["task-1"].Model())
	require.Empty(t, adopted.subagents["task-1"].Allocation())
	require.Equal(t, "me:provider/one", adopted.subagents["task-2"].Model())
	require.Equal(t, "new", adopted.subagents["task-2"].Allocation())
	require.True(t, inference.HasResponsesOutput(adopted.subagents["task-2"].Messages()))
	history := dropLeadingSystem(adopted.subagents["task-1"].Messages())
	require.Len(t, history, 2)
	require.Equal(t, "done", history[1].Content)
	require.False(t, inference.HasResponsesOutput(history))
}

func TestHandoffAdoptedTaskWaitIsStoppableBeforeResume(t *testing.T) {
	root := &Agent{}
	waits := []handedOffTaskWait{{Task: "task-1"}, {Task: "task-2"}, {Task: "task-3"}}
	epoch := root.stageTaskWaits(waits, true)
	require.True(t, root.busy())
	require.Equal(t, 3, root.pendingBackgroundAgents())
	require.False(t, root.readyForHandoff())
	root.StopSubagent("task-1")
	require.Contains(t, root.stopTaskForModel("task-2"), "Stopped task-2")
	require.Equal(t, 1, root.pendingBackgroundAgents())
	root.resumeTaskWaits(t.Context(), waits, epoch)
	results := root.takePendingSubagentResults()
	require.Len(t, results, 2)
	require.Equal(t, "task-1", results[0].id)
	require.ErrorIs(t, results[0].err, context.Canceled)
	require.Equal(t, "task-3", results[1].id)
	require.ErrorIs(t, results[1].err, errTaskWaitLost)
	require.False(t, root.busy())
}

func TestHandoffStopsAContinuationQueuedForASlot(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Model: "m", Workspace: t.TempDir()})
	t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
	root.SetSubagentConcurrency(1)
	root.subagentSlots <- struct{}{}
	defer func() { <-root.subagentSlots }()
	const id = "task-1"
	child := root.newChildAgent(root, childSpec{taskId: id, model: root.Model(), workspace: root.workspace, mode: root.engine.Mode()})
	require.True(t, root.registerSubagent(t.Context(), id, child, func() {}, root.currentSubagentEpoch()))
	waits := []handedOffTaskWait{{Task: id, Started: time.Now().Add(-time.Hour)}}
	epoch := root.stageTaskWaits(waits, true)
	root.resumeTaskWaits(t.Context(), waits, epoch)
	require.Equal(t, serverapi.SubagentRunning, root.Subagents()[0].Status)
	require.False(t, root.readyForHandoff())
	root.StopSubagent(id)
	testwait.Within(t, 5*time.Second, "the stopped continuation to settle", func() bool { return !root.busy() })
	info := root.Subagents()[0]
	require.Equal(t, serverapi.SubagentStopped, info.Status)
	require.Equal(t, &waits[0].Started, info.StartedAt)
	require.False(t, child.takingDirection())
}

func TestHandoffDoesNotRestartSpentTaskBudgets(t *testing.T) {
	setTestHome(t)
	for _, tc := range []struct {
		name, model      string
		maxSteps, steps  int
		maxTokens, spent int64
		movable          bool
	}{
		{"first request", "m", 1, 1, 100, 0, true},
		{"summary after a tool", "m", 1, 2, 0, 0, false},
		{"Claude first request", "claude-code/default", 2, 0, 0, 0, true},
		{"Claude after a tool", "claude-code/default", 2, 1, 0, 0, false},
		{"partial token budget", "m", 0, 1, 100, 20, false},
		{"unlimited", "m", 0, 8, 0, 20, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := NewAgent(AgentConfig{Model: tc.model, Workspace: t.TempDir(), MaxTurnTokens: tc.maxTokens})
			t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
			child := fakeBackgroundTask(t, root, "task-1")
			child.maxTurns = tc.maxSteps
			child.usage.AddUsage(tc.model, &parallelworks.Usage{PromptTokens: 1000}) // prior turn
			_, work := child.withTurnWork(t.Context())
			for range tc.steps {
				work.nextStep()
			}
			child.usage.AddUsage(tc.model, &parallelworks.Usage{CompletionTokens: tc.spent})
			child.subagentWaiting.Store(true)
			_, movable := root.waitingSubagents()
			require.Equal(t, tc.movable, movable)
			child.limitWaitHandoff.Store(true) // The daemon may have flagged an earlier wait.
			require.Equal(t, tc.movable, child.handingOffLimitWait())
		})
	}
}

func TestHandoffDefersIsolatedTaskWait(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Model: "m", Workspace: t.TempDir()})
	t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
	child := fakeBackgroundTask(t, root, "task-isolated")
	child.isolatedChild = true
	child.subagentWaiting.Store(true)
	_, movable := root.waitingSubagents()
	require.False(t, movable, "teardown could reap the waiting task's checkout")
	child.limitWaitHandoff.Store(true)
	require.False(t, child.handingOffLimitWait())
}

func TestHandoffDefersTaskWaitWithSkillState(t *testing.T) {
	setTestHome(t)
	for _, tc := range []struct {
		name string
		set  func(*Agent)
	}{
		{"forked skill", func(child *Agent) { child.forkedSkill = "review" }},
		{"active resources", func(child *Agent) { child.skillRuntime.Activate("review", "check changes", child.workspace, false) }},
		{"tool grant", func(child *Agent) { child.engine.AddSkillAllowedTools([]string{"Bash(go test:*)"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := NewAgent(AgentConfig{Model: "m", Workspace: t.TempDir()})
			t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
			child := fakeBackgroundTask(t, root, "task-1")
			child.subagentWaiting.Store(true)
			waiting, movable := root.waitingSubagents()
			require.True(t, movable)
			require.Len(t, waiting, 1)
			child.limitWaitHandoff.Store(true)
			require.True(t, child.handingOffLimitWait())

			tc.set(child)
			_, movable = root.waitingSubagents()
			require.False(t, movable)
			require.False(t, child.handingOffLimitWait(), "a stale flag must not end a wait with skill state")
		})
	}
}

func TestHandoffWaitsForDetachedCallsAndTheirResults(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Model: "m", Workspace: t.TempDir()})
	t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
	finish := root.detachFunc()("call", "GlobSearch")
	require.False(t, root.readyForHandoff())
	finish("matched")
	require.False(t, root.readyForHandoff())
	require.Len(t, root.takePendingSubagentResults(), 1)
	require.True(t, root.readyForHandoff())
}
