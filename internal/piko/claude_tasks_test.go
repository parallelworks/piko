package piko

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowRestoredGoalKeepsItsPermissionOrigin(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			for _, scenario := range []struct {
				name                   string
				origin, adoption, want bool
				legacy                 bool
			}{
				{name: "local-goal-remote-adoption", adoption: true},
				{name: "remote-goal-local-adoption", origin: true, want: true},
				{name: "legacy-goal-local-adoption", legacy: true, want: true},
				{name: "legacy-goal-remote-adoption", legacy: true, adoption: true, want: true},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					var checks, turns atomic.Int32
					rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
						if request.Check {
							if checks.Add(1) == 1 {
								return workflowReply{Text: `{"ok":false,"reason":"perform the requested work with its original authority"}`}
							}
							return workflowReply{Text: `{"ok":true,"reason":"the requested permission decision is present"}`}
						}
						if turns.Add(1) == 1 {
							return workflowReply{Tool: "Bash", Arguments: `{"command":"touch restored-goal-action"}`}
						}
						return workflowReply{Text: "the original goal authority was respected"}
					}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
						testhome.WriteJSON(t, filepath.Join(rig.home, ".config", "pw", "code.json"), map[string]any{"permissions": map[string]any{"allow": []string{"Bash(touch restored-goal-action)"}}})
						request.PermissionMode, request.RemoteControl = "accept-edits", new(true)
					})
					_, _, err := ls.agent.setGoalFrom("Respect the original goal authority after restarting", scenario.origin)
					require.NoError(t, err)
					if scenario.legacy {
						ls.agent.headerMu.Lock()
						ls.agent.session.Goal.Remote = nil
						ls.agent.headerMu.Unlock()
						require.NoError(t, ls.agent.saveHeader())
					}
					rig.server.shutdownAll("other")
					restarted := newAppServer(t.Context(), rig.sdk, "test")
					t.Cleanup(func() { restarted.shutdownAll("other") })
					revived, err := restarted.ensureLive(ls.id, rig.ws, scenario.adoption)
					require.NoError(t, err)
					skipModelMetadata(revived.agent)
					suppressAutoName(revived.agent)
					var approvals []serverapi.ApprovalRequest
					testwait.Within(t, 15*time.Second, "the restored goal to reach its permission decision", func() bool {
						approvals = revived.pendingApprovals()
						return len(approvals) > 0 || !revived.agent.GoalStatus().Active
					})
					if scenario.want {
						require.NoFileExists(t, filepath.Join(rig.ws, "restored-goal-action"))
						require.Len(t, approvals, 1)
						_, err = revived.answerApproval(approvals[0].Id, serverapi.ApprovalAnswer{Unattended: true})
						require.NoError(t, err)
					} else {
						require.FileExists(t, filepath.Join(rig.ws, "restored-goal-action"))
						require.Empty(t, approvals)
					}
					awaitGoalSettled(t, revived)
					require.Equal(t, scenario.want, revived.agent.goalRemote())
					require.EqualValues(t, 2, turns.Load())
					require.EqualValues(t, 2, checks.Load())
				})
			}
		})
	}
}

func TestWorkflowCancelTaskJoinsChildAndPreservesResumeHistory(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			started, cancelled := make(chan struct{}), make(chan struct{})
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					children.Add(1)
					close(started)
					<-request.Context.Done()
					close(cancelled)
					return workflowReply{Text: "cancelled child"}
				}
				if parents.Add(1) == 1 {
					return workflowReply{Tool: "Task", Arguments: `{"description":"Interruptible work","prompt":"wait for cancellation","background":false}`}
				}
				assert.NotContains(t, request.Body, "PW is joining this task")
				return workflowReply{Text: "continued after cancellation"}
			})
			runner := rig.runner(t, ls.id)
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			stream := runner.RunTurnStreaming(ctx, "Delegate interruptible work", nil)
			testwait.Within(t, 10*time.Second, "the delegated request to start", func() bool {
				select {
				case <-started:
					return true
				default:
					return false
				}
			})
			cancel()
			var failures []string
			testwait.Within(t, 15*time.Second, "the interrupted turn stream to close", func() bool {
				for {
					select {
					case event, open := <-stream:
						if !open {
							return true
						}
						if wire, ok := event.(wireEvent); ok && wire.ev.Type == "error" {
							failures = append(failures, wire.ev.Content)
						}
					default:
						return false
					}
				}
			})
			require.Contains(t, strings.Join(failures, "\n"), "context canceled")
			awaitTurnsSettled(t, ls)
			testwait.Within(t, time.Second, "the child model request to be cancelled", func() bool {
				select {
				case <-cancelled:
					return true
				default:
					return false
				}
			})
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Continue after cancellation", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 2, parents.Load())
			require.EqualValues(t, 1, children.Load())
			require.Len(t, ls.agent.Subagents(), 1)
		})
	}
}

func TestWorkflowTaskResumeKeepsHistoryAndModelOverride(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			model := "o:p/child"
			if backend == "claude" {
				model = "claude-code/sonnet"
			}
			idPattern := regexp.MustCompile(`subagent_id: (task-\d+)`)
			var childID string
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					assert.NotContains(t, request.Body, "root-private-context")
					assert.Contains(t, request.Body, "child-initial-work")
					turn := children.Add(1)
					if turn > 1 {
						var params struct{ Model string }
						if err := json.Unmarshal([]byte(request.Body), &params); err != nil {
							t.Error(err)
							return workflowReply{Text: "invalid model request"}
						}
						if backend == "claude" {
							assert.True(t, strings.HasPrefix(params.Model, "claude-sonnet-"), "request model: %s", params.Model)
						} else {
							assert.Equal(t, model, params.Model)
						}
					}
					switch turn {
					case 1:
						return workflowReply{Text: "child-initial-report"}
					case 2:
						assert.Contains(t, request.Body, "child-initial-report")
						assert.Contains(t, request.Body, "child-follow-up-work")
						return workflowReply{Text: "child-follow-up-report"}
					default:
						assert.Contains(t, request.Body, "child-follow-up-report")
						assert.Contains(t, request.Body, "child-final-work")
						return workflowReply{Text: "child-final-report"}
					}
				}
				switch parents.Add(1) {
				case 1:
					return workflowReply{Tool: "Task", Arguments: `{"description":"Retained child","prompt":"child-initial-work","background":false}`}
				case 2:
					assert.Contains(t, request.Body, "child-initial-report")
					ids := idPattern.FindStringSubmatch(request.Body)
					if !assert.Len(t, ids, 2) {
						return workflowReply{Text: "missing task identity"}
					}
					childID = ids[1]
					args, err := json.Marshal(map[string]any{"task_id": childID, "prompt": "child-follow-up-work", "model": model, "background": false})
					if err != nil {
						t.Error(err)
						return workflowReply{Text: "invalid follow-up arguments"}
					}
					return workflowReply{Tool: "Task", Arguments: string(args)}
				case 3:
					assert.Contains(t, request.Body, "child-follow-up-report")
					args, err := json.Marshal(map[string]any{"task_id": childID, "prompt": "child-final-work", "background": false})
					if err != nil {
						t.Error(err)
						return workflowReply{Text: "invalid final arguments"}
					}
					return workflowReply{Tool: "Task", Arguments: string(args)}
				default:
					assert.Contains(t, request.Body, "child-final-report")
					return workflowReply{Text: "all delegated work complete"}
				}
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "root-private-context: delegate work and retain the child for follow-up", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 4, parents.Load())
			require.EqualValues(t, 3, children.Load())
			tasks := ls.agent.Subagents()
			require.Len(t, tasks, 1)
			require.Equal(t, childID, tasks[0].ID)
			require.Equal(t, model, tasks[0].Model)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 140, input+output)
		})
	}
}

func TestWorkflowTasksRunConcurrentlyWithIndependentConversations(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children, active, maximum atomic.Int32
			t.Cleanup(func() {
				t.Logf("Task model requests: parent=%d child=%d active=%d maximum=%d", parents.Load(), children.Load(), active.Load(), maximum.Load())
			})
			firstStarted, release := make(chan struct{}), make(chan struct{})
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					count := active.Add(1)
					for old := maximum.Load(); count > old && !maximum.CompareAndSwap(old, count); old = maximum.Load() {
					}
					defer active.Add(-1)
					switch children.Add(1) {
					case 1:
						close(firstStarted)
					case 2:
						close(release)
					}
					select {
					case <-release:
					case <-request.Context.Done():
						return workflowReply{Text: "cancelled"}
					}
					if strings.Contains(request.Body, "child-workflow-a") {
						assert.NotContains(t, request.Body, "child-workflow-b")
						return workflowReply{Text: "child-a-complete"}
					}
					assert.NotContains(t, request.Body, "child-workflow-a")
					return workflowReply{Text: "child-b-complete"}
				}
				if parents.Add(1) == 1 {
					return workflowReply{Tools: []workflowCall{
						{Name: "Task", Arguments: `{"description":"First check","prompt":"child-workflow-a","background":false}`},
						{Name: "Task", Arguments: `{"description":"Second check","prompt":"child-workflow-b","background":false}`},
					}, Between: func() {
						select {
						case <-firstStarted:
						case <-request.Context.Done():
							return
						}
						time.Sleep(time.Second) //nolint:forbidigo // Claude Code yields a finished tool's result mid-stream with no outside signal; the first Task's dispatch reaches PW before the second streams
					}}
				}
				assert.Contains(t, request.Body, "child-a-complete")
				assert.Contains(t, request.Body, "child-b-complete")
				assert.NotContains(t, request.Body, "PW is joining this task")
				return workflowReply{Text: "both checks complete"}
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate two independent checks concurrently", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 2, maximum.Load())
			require.EqualValues(t, 2, parents.Load())
			require.EqualValues(t, 2, children.Load())
			require.Len(t, ls.agent.Subagents(), 2)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 80, input+output)
		})
	}
}
