package piko

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChildClaudeAccountChangeDropsPreviousContextMetadata(t *testing.T) {
	setTestHome(t)
	const model = "claude-code/haiku"
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Model: model, ClaudeAccount: "first"})
	t.Cleanup(func() { root.Close(t.Context()) })
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: model, workspace: root.workspace, mode: permissions.ModeReadOnly})
	t.Cleanup(func() { child.Close(t.Context()) })
	child.contextWindows = map[string]int64{model: 500_000, "o:p/native": 64_000}
	child.learnedWindows = map[string]int64{model: 400_000, "o:p/native": 32_000}
	child.apiContextWindow, child.modelMetadataLoaded = 400_000, true
	child.usage.SetContextLimit(400_000, false)
	root.setClaudeAccount("second")
	require.Equal(t, "second", child.ClaudeAccount())
	require.Equal(t, "second", child.completionSettings("").account)
	reviewer := NewAgent(AgentConfig{Workspace: root.workspace, Model: model, ClaudeAccount: "second"})
	t.Cleanup(func() { reviewer.Close(t.Context()) })
	child.shareModelMetadata(reviewer)
	require.False(t, reviewer.modelMetadataLoaded, "a new-account helper inherited a previous-account context window")
	child.syncClaudeAccount()
	require.Zero(t, child.platformContextWindow())
	require.False(t, child.modelMetadataLoaded)
	require.NotContains(t, child.contextWindows, model)
	require.NotContains(t, child.learnedWindows, model)
	require.EqualValues(t, 64_000, child.contextWindows["o:p/native"])
	require.EqualValues(t, 32_000, child.learnedWindows["o:p/native"])
	old := claudeExchangeUsage{account: "first", window: 500_000, live: true}
	old.finish(t.Context(), child, model, claudecode.Config{})
	require.Zero(t, child.platformContextWindow())
	require.False(t, child.modelMetadataLoaded)
	current := claudeExchangeUsage{account: "second", window: 262_144, live: true}
	current.finish(t.Context(), child, model, claudecode.Config{})
	require.EqualValues(t, 262_144, child.platformContextWindow())
	require.True(t, child.modelMetadataLoaded)
}

func TestClaudeAccountSwitchDropsIdleChildContextMetadata(t *testing.T) {
	setTestHome(t)
	const model = "claude-code/haiku"
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Model: model, ClaudeAccount: "first"})
	t.Cleanup(func() { root.Close(t.Context()) })
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: model, workspace: root.workspace, mode: permissions.ModeReadOnly})
	root.subagents = map[string]*Agent{"task-1": child}
	child.contextWindows = map[string]int64{model: 500_000}
	child.apiContextWindow, child.modelMetadataLoaded = 500_000, true
	child.usage.SetContextLimit(500_000, false)
	root.setClaudeAccount("second")
	require.Equal(t, "second", child.ownClaudeAccount())
	require.Zero(t, child.platformContextWindow())
	require.NotContains(t, child.contextWindows, model)
	require.Equal(t, defaultContextWindow, ContextWindowFor(child.compactionWindow()))
}

func TestClaudeAccountSwitchRejectsConcurrentOldContextReports(t *testing.T) {
	setTestHome(t)
	const model = "claude-code/haiku"
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Model: model, ClaudeAccount: "first"})
	t.Cleanup(func() { a.Close(t.Context()) })
	old := claudeExchangeUsage{account: "first", window: 500_000, live: true}
	for range 2_000 {
		a.setClaudeAccount("first")
		start := make(chan struct{})
		var workers sync.WaitGroup
		workers.Go(func() {
			<-start
			old.finish(t.Context(), a, model, claudecode.Config{})
		})
		workers.Go(func() {
			<-start
			a.setClaudeAccount("second")
		})
		close(start)
		workers.Wait()
		require.Zero(t, a.platformContextWindow(), "an old account overwrote the selected account's context window")
		a.usage.mu.Lock()
		limit, estimated := a.usage.contextLimit, a.usage.contextLimitEstimated
		a.usage.mu.Unlock()
		require.Equal(t, defaultContextWindow, limit)
		require.True(t, estimated)
	}
}

func TestWorkflowClaudeTasksFollowSelectedAccountBetweenRequests(t *testing.T) {
	for _, scenario := range []struct {
		name                              string
		background, restart, childControl bool
	}{
		{name: "retained-child"},
		{name: "revived-child", restart: true},
		{name: "running-background-child", background: true},
		{name: "child-control", childControl: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			background := scenario.background
			var parents, children, helpers atomic.Int32
			started, release := make(chan struct{}), make(chan struct{})
			var released sync.Once
			releaseChild := func() { released.Do(func() { close(release) }) }
			var childID string
			idPattern := regexp.MustCompile(`subagent_id: (task-\d+)`)
			rig, ls := workflowRig(t, "claude", func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "isolated-child-account-helper") {
					helpers.Add(1)
					assert.Equal(t, "second", filepath.Base(request.Profile))
					assert.NotContains(t, request.Body, "child-account-work")
					return workflowReply{Text: "isolated helper evidence"}
				}
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					switch children.Add(1) {
					case 1:
						assert.Equal(t, "first", filepath.Base(request.Profile))
						close(started)
						if background {
							select {
							case <-release:
							case <-request.Context.Done():
								return workflowReply{Text: "cancelled"}
							}
							return workflowReply{Tool: "ReadFile", Arguments: `{"path":"account-evidence.txt"}`}
						}
						return workflowReply{Text: "child-before-account-switch"}
					default:
						assert.Equal(t, "second", filepath.Base(request.Profile))
						assert.Contains(t, request.Body, "child-account-work")
						if background {
							assert.Contains(t, request.Body, "account-file-evidence")
						} else {
							assert.Contains(t, request.Body, "child-before-account-switch")
							assert.Contains(t, request.Body, "child-account-follow-up")
						}
						return workflowReply{Text: "child-after-account-switch"}
					}
				}
				n := parents.Add(1)
				if n < 3 {
					assert.Equal(t, "first", filepath.Base(request.Profile))
				} else {
					assert.Equal(t, "second", filepath.Base(request.Profile))
				}
				switch n {
				case 1:
					return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"description":"Account-aware child","prompt":"child-account-work","background":%t}`, background)}
				case 2:
					if !background {
						ids := idPattern.FindStringSubmatch(request.Body)
						if !assert.Len(t, ids, 2) {
							return workflowReply{Text: "missing task identity"}
						}
						childID = ids[1]
					}
					return workflowReply{Text: "the child is retained"}
				case 3:
					if !background {
						return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"child-account-follow-up","background":false}`, childID)}
					}
					fallthrough
				default:
					assert.Contains(t, request.Body, "child-after-account-switch")
					return workflowReply{Text: "the account-aware work is complete"}
				}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				for _, name := range []string{"first", "second"} {
					_, err := claudecode.CreateAccountConfig(t.Context(), name)
					require.NoError(t, err)
				}
				request.ClaudeAccount = "first"
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "account-evidence.txt"), []byte("account-file-evidence"), 0600))
			})
			t.Cleanup(releaseChild)
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate work to the selected account", nil))
			awaitTurnsSettled(t, ls)
			testwait.Within(t, 10*time.Second, "the original child request to start", func() bool {
				select {
				case <-started:
					return true
				default:
					return false
				}
			})
			if scenario.childControl {
				tasks := ls.agent.Subagents()
				require.Len(t, tasks, 1)
				output, err := runner.Subagent(tasks[0].ID).HandleSlashCommand(t.Context(), "claude-code", "use second")
				require.NoError(t, err)
				require.Contains(t, output, "Claude Code account: second")
			} else {
				require.NoError(t, runner.SelectClaudeAccount(t.Context(), "second"))
			}
			require.Equal(t, "second", ls.agent.ClaudeAccount())
			childAgents := ls.agent.liveSubagents()
			require.Len(t, childAgents, 1)
			child := childAgents[0]
			before := child.snapshotMessages()
			reply, err := (promptCompleter{agent: child}).complete(t.Context(), "", "isolated-child-account-helper", nil)
			require.NoError(t, err)
			require.Equal(t, "isolated helper evidence", reply)
			require.Equal(t, before, child.snapshotMessages())
			if background {
				releaseChild()
				testwait.Within(t, 15*time.Second, "the background result to continue the session", func() bool { return parents.Load() >= 3 })
				awaitTurnsSettled(t, ls)
				require.EqualValues(t, 3, parents.Load())
			} else if scenario.restart {
				runner.Close()
				ls = restartWorkflowSession(t, rig, ls.id)
				require.Equal(t, "second", ls.agent.ClaudeAccount())
				srv := httptest.NewServer(ls.server.handler())
				t.Cleanup(srv.Close)
				status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/messages", serverapi.MessageRequest{Text: "Resume the retained child on the selected account"})
				require.Equal(t, http.StatusOK, status, "%s", body)
				testwait.Within(t, 15*time.Second, "the revived child to return its report", func() bool { return parents.Load() >= 4 })
				awaitTurnsSettled(t, ls)
				require.EqualValues(t, 4, parents.Load())
			} else {
				drainTurn(t, runner.RunTurnStreaming(t.Context(), "Resume the retained child on the selected account", nil))
				awaitTurnsSettled(t, ls)
				require.EqualValues(t, 4, parents.Load())
			}
			require.EqualValues(t, 2, children.Load())
			require.EqualValues(t, 1, helpers.Load())
			require.Len(t, ls.agent.Subagents(), 1)
			require.False(t, ls.agent.PendingSubagentWork())
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 20*(parents.Load()+children.Load()+helpers.Load()), input+output)
		})
	}
}

func TestWorkflowBackgroundTaskCompletionWakesDetachedSessionOnce(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			started, release := make(chan struct{}), make(chan struct{})
			var released sync.Once
			releaseChild := func() { released.Do(func() { close(release) }) }
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					if children.Add(1) == 1 {
						close(started)
					}
					select {
					case <-release:
					case <-request.Context.Done():
						return workflowReply{Text: "cancelled"}
					}
					return workflowReply{Text: "detached-final-child-evidence"}
				}
				switch parents.Add(1) {
				case 1:
					return workflowReply{Tool: "Task", Arguments: `{"description":"Detached check","prompt":"detached-child-work","background":true}`}
				case 2:
					assert.NotContains(t, request.Body, "detached-final-child-evidence")
					assert.NotContains(t, request.Body, "completed the delegated task batch")
					if backend == "claude" {
						assert.Contains(t, request.Body, "the notice above is not that result")
					}
					return workflowReply{Text: "the child is working in the background"}
				default:
					assert.Equal(t, 1, strings.Count(request.Body, "detached-final-child-evidence"))
					return workflowReply{Text: "background evidence acknowledged"}
				}
			})
			t.Cleanup(releaseChild)
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate a background check", nil))
			awaitTurnsSettled(t, ls)
			testwait.Within(t, 10*time.Second, "the background child to start", func() bool {
				select {
				case <-started:
					return true
				default:
					return false
				}
			})
			runner.Close()
			releaseChild()
			testwait.Within(t, 15*time.Second, "the child result to wake the detached session", func() bool { return parents.Load() >= 3 && !ls.goalBusy() && !ls.agent.PendingSubagentWork() })
			require.EqualValues(t, 3, parents.Load())
			require.EqualValues(t, 1, children.Load())
			runner = rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Continue after reconnecting", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 4, parents.Load())
			var reports int
			for _, message := range ls.agent.snapshotMessages() {
				if message.Role == "user" && strings.HasPrefix(chatcontent.Text(message.Content), "[Background subagent ") {
					reports++
				}
			}
			require.Equal(t, 1, reports)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 100, input+output)
		})
	}
}

func TestWorkflowBackgroundTaskMessagesAndParentDirection(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			allowMessage, directionQueued := make(chan struct{}), make(chan struct{})
			var messageOnce, directionOnce sync.Once
			releaseMessage := func() { messageOnce.Do(func() { close(allowMessage) }) }
			releaseDirection := func() { directionOnce.Do(func() { close(directionQueued) }) }
			idPattern := regexp.MustCompile(`Message from subagent (task-\d+)`)
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					assert.NotContains(t, request.Body, "private-root-instructions")
					switch children.Add(1) {
					case 1:
						select {
						case <-allowMessage:
						case <-request.Context.Done():
							return workflowReply{Text: "cancelled"}
						}
						return workflowReply{Tool: "SendMessage", Arguments: `{"message":"interim-discovery-evidence"}`}
					case 2:
						assert.Contains(t, request.Body, "Message queued for the main session")
						select {
						case <-directionQueued:
						case <-request.Context.Done():
							return workflowReply{Text: "cancelled"}
						}
						return workflowReply{Tool: "ReadFile", Arguments: `{"path":"direction-evidence.txt"}`}
					default:
						assert.Contains(t, request.Body, "parent-course-correction-evidence")
						assert.Contains(t, request.Body, "direction-file-evidence")
						return workflowReply{Text: "messaging-final-child-evidence"}
					}
				}
				switch parents.Add(1) {
				case 1:
					return workflowReply{Tool: "Task", Arguments: `{"description":"Messaging check","prompt":"message-child-work","background":true}`}
				case 2:
					return workflowReply{Text: "the messaging check is running"}
				case 3:
					assert.Contains(t, request.Body, "interim-discovery-evidence")
					ids := idPattern.FindStringSubmatch(request.Body)
					if !assert.Len(t, ids, 2) {
						releaseDirection()
						return workflowReply{Text: "missing message identity"}
					}
					return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"parent-course-correction-evidence","background":false}`, ids[1])}
				case 4:
					assert.Contains(t, request.Body, "course correction")
					releaseDirection()
					return workflowReply{Text: "direction sent"}
				default:
					assert.Equal(t, 1, strings.Count(request.Body, "messaging-final-child-evidence"))
					return workflowReply{Text: "the delegated conversation is complete"}
				}
			}, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "direction-evidence.txt"), []byte("direction-file-evidence"), 0600))
			})
			t.Cleanup(releaseMessage)
			t.Cleanup(releaseDirection)
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "private-root-instructions: delegate and communicate with a child", nil))
			awaitTurnsSettled(t, ls)
			releaseMessage()
			testwait.Within(t, 15*time.Second, "interim messaging, direction and completion to settle", func() bool { return parents.Load() >= 5 && !ls.goalBusy() && !ls.agent.PendingSubagentWork() })
			require.EqualValues(t, 5, parents.Load())
			require.EqualValues(t, 3, children.Load())
			var interim, completed int
			for _, message := range ls.agent.snapshotMessages() {
				text := chatcontent.Text(message.Content)
				if message.Role == "user" && strings.HasPrefix(text, "[Message from subagent ") {
					interim++
				}
				if message.Role == "user" && strings.HasPrefix(text, "[Background subagent ") {
					completed++
				}
			}
			require.Equal(t, 1, interim)
			require.Equal(t, 1, completed)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 160, input+output)
		})
	}
}
