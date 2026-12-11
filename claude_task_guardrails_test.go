package code

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowTaskSpawnBudgetResetsOnClear(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					if children.Add(1) == 1 {
						return workflowReply{Text: "single-budget-child-evidence"}
					}
					assert.NotContains(t, request.Body, "single-budget-child-evidence")
					return workflowReply{Text: "fresh-budget-child-evidence"}
				}
				switch parents.Add(1) {
				case 1:
					return workflowReply{Tools: []workflowCall{
						{Name: "Task", Arguments: `{"description":"First budget check","prompt":"first budget work","background":false}`},
						{Name: "Task", Arguments: `{"description":"Second budget check","prompt":"second budget work","background":false}`},
					}}
				case 2:
					assert.Contains(t, request.Body, "single-budget-child-evidence")
					assert.Contains(t, request.Body, "subagent limit reached")
					return workflowReply{Text: "the session spawn budget was respected"}
				case 3:
					assert.NotContains(t, request.Body, "single-budget-child-evidence")
					return workflowReply{Tool: "Task", Arguments: `{"description":"Fresh budget check","prompt":"fresh budget work","background":false}`}
				default:
					assert.Contains(t, request.Body, "fresh-budget-child-evidence")
					return workflowReply{Text: "the cleared session has its own budget"}
				}
			})
			ls.agent.subagentsMu.Lock()
			ls.agent.subagentsSpawned = maxSubagentsPerSession - 1
			ls.agent.subagentsMu.Unlock()
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate two checks with one remaining spawn", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 2, parents.Load())
			require.EqualValues(t, 1, children.Load())
			require.Len(t, ls.agent.Subagents(), 1)
			ls.agent.subagentsMu.Lock()
			spawned := ls.agent.subagentsSpawned
			ls.agent.subagentsMu.Unlock()
			require.Equal(t, maxSubagentsPerSession, spawned)
			oldID := ls.id
			_, err := runner.HandleSlashCommand(t.Context(), "clear", "")
			require.NoError(t, err)
			require.NotEqual(t, oldID, runner.currentSession())
			ls = rig.server.get(runner.currentSession())
			require.NotNil(t, ls)
			skipModelMetadata(ls.agent)
			suppressAutoName(ls.agent)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate using this conversation's fresh budget", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 4, parents.Load())
			require.EqualValues(t, 2, children.Load())
			require.Len(t, ls.agent.Subagents(), 1)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 60, input+output)
		})
	}
}

func TestWorkflowTaskSpawnBudgetSurvivesDaemonRestart(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					children.Add(1)
					return workflowReply{Text: "spawn-budget-evidence"}
				}
				if parents.Add(1)%2 == 1 {
					return workflowReply{Tool: "Task", Arguments: `{"description":"Budgeted check","prompt":"perform a budgeted check","background":false}`}
				}
				assert.Contains(t, request.Body, "spawn-budget-evidence")
				return workflowReply{Text: "budgeted work acknowledged"}
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate the first budgeted check", nil))
			awaitTurnsSettled(t, ls)
			runner.Close()
			ls = restartWorkflowSession(t, rig, ls.id)
			ls.agent.subagentsMu.Lock()
			spawned := ls.agent.subagentsSpawned
			ls.agent.subagentsMu.Unlock()
			require.Equal(t, 1, spawned, "adopting saved children reset the conversation's spawn budget")
			srv := httptest.NewServer(ls.server.handler())
			t.Cleanup(srv.Close)
			status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/messages", serverapi.MessageRequest{Text: "Delegate another budgeted check after restarting"})
			require.Equal(t, http.StatusOK, status, "%s", body)
			testwait.Within(t, 15*time.Second, "the restored session's new child to finish", func() bool { return parents.Load() >= 4 && !ls.goalBusy() })
			ls.agent.subagentsMu.Lock()
			spawned = ls.agent.subagentsSpawned
			ls.agent.subagentsMu.Unlock()
			require.Equal(t, 2, spawned)
			require.Len(t, ls.agent.Subagents(), 2)
			require.EqualValues(t, 4, parents.Load())
			require.EqualValues(t, 2, children.Load())
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 120, input+output)
		})
	}
}

func TestWorkflowTaskStepLimitRequestsSummaryWithoutTools(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					if children.Add(1) == 1 {
						return workflowReply{Tool: "ReadFile", Arguments: `{"path":"evidence.txt"}`}
					}
					var params struct{ Tools []json.RawMessage }
					if err := json.Unmarshal([]byte(request.Body), &params); err != nil {
						t.Error(err)
						return workflowReply{Text: "invalid model request"}
					}
					assert.Empty(t, params.Tools)
					assert.Contains(t, request.Body, limitSummaryInstruction)
					assert.Contains(t, request.Body, "guardrail-file-evidence")
					return workflowReply{Text: "bounded-child-summary"}
				}
				if parents.Add(1) == 1 {
					return workflowReply{Tool: "Task", Arguments: `{"description":"Bounded check","prompt":"read evidence and summarize within the role limit","subagent_type":"bounded","background":false}`}
				}
				assert.Contains(t, request.Body, "bounded-child-summary")
				return workflowReply{Text: "bounded work acknowledged"}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				request.AgentsJSON = `{"bounded":{"description":"One-step check","prompt":"Respect the delegated step bound.","tools":["ReadFile"],"maxTurns":1}}`
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("guardrail-file-evidence"), 0600))
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate to the bounded role", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 2, parents.Load())
			require.EqualValues(t, 2, children.Load())
			childAgents := ls.agent.liveSubagents()
			require.Len(t, childAgents, 1)
			require.True(t, childAgents[0].turnHitLimit)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 80, input+output)
		})
	}
}

func TestWorkflowTaskStallLimitPreservesContextForResume(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			cancelled := make(chan struct{})
			var childID string
			idPattern := regexp.MustCompile(`subagent_id: (task-\d+)`)
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					switch children.Add(1) {
					case 1:
						return workflowReply{Text: "stall-initial-evidence"}
					case 2:
						return workflowReply{Text: "stall-progress-evidence", Tool: "ReadFile", Arguments: `{"path":"evidence.txt"}`}
					case 3:
						<-request.Context.Done()
						close(cancelled)
						return workflowReply{Text: "cancelled"}
					default:
						assert.Contains(t, request.Body, "stall-initial-evidence")
						assert.Contains(t, request.Body, "stall-progress-evidence")
						assert.Contains(t, request.Body, "guardrail-file-evidence")
						assert.Contains(t, request.Body, "stopped making progress")
						return workflowReply{Text: "resumed-after-stall-evidence"}
					}
				}
				switch parents.Add(1) {
				case 1:
					return workflowReply{Tool: "Task", Arguments: `{"description":"Stall-bounded check","prompt":"prepare retained work","background":false}`}
				case 2:
					ids := idPattern.FindStringSubmatch(request.Body)
					if !assert.Len(t, ids, 2) {
						return workflowReply{Text: "missing task identity"}
					}
					childID = ids[1]
					return workflowReply{Text: "the child is retained"}
				case 3:
					return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"make progress then wait","background":false}`, childID)}
				case 4:
					assert.Contains(t, request.Body, "stopped making progress")
					return workflowReply{Text: "the stalled task was bounded"}
				case 5:
					return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"resume after the stall","background":false}`, childID)}
				default:
					assert.Contains(t, request.Body, "resumed-after-stall-evidence")
					return workflowReply{Text: "resumed work acknowledged"}
				}
			}, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("guardrail-file-evidence"), 0600))
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate work that will be retained", nil))
			awaitTurnsSettled(t, ls)
			childAgents := ls.agent.liveSubagents()
			require.Len(t, childAgents, 1)
			childAgents[0].stallTimeout = 2 * time.Second
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Run the retained child with its stall bound", nil))
			awaitTurnsSettled(t, ls)
			select {
			case <-cancelled:
			default:
				t.Fatal("the stall bound did not cancel the child's request")
			}
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Resume the stalled child", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 6, parents.Load())
			require.EqualValues(t, 4, children.Load())
			require.Len(t, ls.agent.Subagents(), 1)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 180, input+output)
		})
	}
}

func TestWorkflowNestedTasksKeepScopeDepthAndOwnershipWithOneSlot(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, delegates, leaves atomic.Int32
			var leafID string
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					if strings.Contains(request.Body, "nested-leaf-role-evidence") {
						assert.NotContains(t, request.Body, "nested-parent-private")
						var params struct {
							Tools []struct {
								Name     string
								Function struct{ Name string }
							}
						}
						if err := json.Unmarshal([]byte(request.Body), &params); err != nil {
							t.Error(err)
							return workflowReply{Text: "invalid model request"}
						}
						for _, tool := range params.Tools {
							name := tool.Name
							if name == "" {
								name = tool.Function.Name
							}
							assert.NotEqual(t, "Task", claudeToolName(name))
							assert.NotEqual(t, "WriteFile", claudeToolName(name))
						}
						if leaves.Add(1) == 1 {
							return workflowReply{Tools: []workflowCall{
								{Name: "ReadFile", Arguments: `{"path":"evidence.txt"}`},
								{Name: "WriteFile", Arguments: `{"path":"nested-must-not-exist.txt","content":"refused"}`},
								{Name: "Task", Arguments: `{"description":"Beyond depth","prompt":"must not launch another child","background":false}`},
							}}
						}
						assert.Contains(t, request.Body, "guardrail-file-evidence")
						return workflowReply{Text: "nested-leaf-report"}
					}
					assert.Contains(t, request.Body, "nested-parent-role-evidence")
					if delegates.Add(1) == 1 {
						return workflowReply{Tool: "Task", Arguments: `{"description":"Nested leaf","prompt":"nested-leaf-work","subagent_type":"leaf","background":true}`}
					}
					assert.Contains(t, request.Body, "nested-leaf-report")
					return workflowReply{Text: "nested-parent-report"}
				}
				switch parents.Add(1) {
				case 1:
					return workflowReply{Tool: "Task", Arguments: `{"description":"Nested parent","prompt":"nested-parent-private","subagent_type":"delegator","background":false}`}
				case 2:
					assert.Contains(t, request.Body, "nested-parent-report")
					return workflowReply{Text: "nested work acknowledged"}
				case 3:
					return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"must not resume an unowned descendant","background":false}`, leafID)}
				default:
					assert.Contains(t, request.Body, "no live subagent")
					return workflowReply{Text: "task ownership respected"}
				}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				writeJSON(t, filepath.Join(rig.home, ".config", "pw", "code.json"), map[string]any{"subagentDepth": 2, "subagentConcurrency": 1})
				request.AgentsJSON = `{"delegator":{"description":"Nested parent","prompt":"nested-parent-role-evidence","tools":["Task","ReadFile"]},"leaf":{"description":"Nested leaf","prompt":"nested-leaf-role-evidence"}}`
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("guardrail-file-evidence"), 0600))
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate nested scoped checks with one slot", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 2, parents.Load())
			require.EqualValues(t, 2, delegates.Load())
			require.EqualValues(t, 2, leaves.Load())
			tasks := ls.agent.Subagents()
			require.Len(t, tasks, 2)
			for _, task := range tasks {
				if task.AgentType == "leaf" {
					leafID = task.ID
				}
			}
			require.NotEmpty(t, leafID)
			require.NoFileExists(t, filepath.Join(rig.ws, "nested-must-not-exist.txt"))
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Check the ownership boundary for the nested child", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 4, parents.Load())
			require.EqualValues(t, 2, delegates.Load())
			require.EqualValues(t, 2, leaves.Load())
			require.Len(t, ls.agent.Subagents(), 2)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 160, input+output)
		})
	}
}

func TestWorkflowTaskStopEndsABackgroundTaskWithoutANotice(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			started, cancelled := make(chan struct{}), make(chan struct{})
			var childID string
			idPattern := regexp.MustCompile(`background subagent (task-\d+)`)
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					if children.Add(1) == 1 {
						close(started)
						<-request.Context.Done()
						close(cancelled)
					}
					return workflowReply{Text: "cancelled"}
				}
				switch parents.Add(1) {
				case 1:
					return workflowReply{Tool: "Task", Arguments: `{"description":"Stoppable check","prompt":"stoppable-child-work","background":true}`}
				case 2:
					ids := idPattern.FindStringSubmatch(request.Body)
					if !assert.Len(t, ids, 2) {
						return workflowReply{Text: "missing task identity"}
					}
					childID = ids[1]
					select {
					case <-started:
					case <-time.After(10 * time.Second):
						t.Error("the child never reached its request")
					}
					return workflowReply{Tool: "TaskStop", Arguments: fmt.Sprintf(`{"task_id":%q}`, childID)}
				case 3:
					assert.Contains(t, request.Body, "Stopped "+childID+" (Stoppable check); it delivers no result.")
					return workflowReply{Text: "the child is stopped"}
				default:
					assert.NotContains(t, request.Body, "interrupted by the user")
					return workflowReply{Text: "nothing else is running"}
				}
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate a check, then stop it", nil))
			awaitTurnsSettled(t, ls)
			testwait.Within(t, 5*time.Second, "the child request to cancel", func() bool {
				select {
				case <-cancelled:
					return true
				default:
					return false
				}
			})
			testwait.Within(t, 5*time.Second, "the stopped task to settle", func() bool { return ls.agent.pendingBackgroundAgents() == 0 && !ls.goalBusy() })
			require.False(t, ls.agent.PendingSubagentWork())
			testwait.Never(t, 300*time.Millisecond, "a stopped task starts an automatic reply", func() bool { return parents.Load() > 3 || ls.goalBusy() })
			ls.mu.Lock()
			end := slices.IndexFunc(ls.events, func(ev serverapi.StreamEvent) bool {
				return ev.Type == "subagent_end" && ev.Id == childID && ev.Interrupted
			})
			ls.mu.Unlock()
			require.GreaterOrEqual(t, end, 0, "watchers must see the task end as stopped")
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Is anything still running?", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 4, parents.Load())
			require.EqualValues(t, 1, children.Load())
		})
	}
}

func TestWorkflowBackgroundTaskStopDoesNotWakeAndCanResume(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			started, cancelled := make(chan struct{}), make(chan struct{})
			var childID string
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					switch children.Add(1) {
					case 1:
						return workflowReply{Text: "child-cancel-progress-evidence", Tool: "ReadFile", Arguments: `{"path":"evidence.txt"}`}
					case 2:
						close(started)
						<-request.Context.Done()
						close(cancelled)
						return workflowReply{Text: "cancelled"}
					default:
						assert.Contains(t, request.Body, "cancellable-child-work")
						assert.Contains(t, request.Body, "child-cancel-progress-evidence")
						assert.Contains(t, request.Body, "guardrail-file-evidence")
						assert.Contains(t, request.Body, "interrupted by the user")
						return workflowReply{Text: "resumed-child-evidence"}
					}
				}
				switch parents.Add(1) {
				case 1:
					return workflowReply{Tool: "Task", Arguments: `{"description":"Cancellable check","prompt":"cancellable-child-work","background":true}`}
				case 2:
					return workflowReply{Text: "the child is running"}
				case 3:
					assert.Contains(t, request.Body, "was interrupted by the user and returned no result")
					return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"resume the interrupted work","background":false}`, childID)}
				default:
					assert.Contains(t, request.Body, "resumed-child-evidence")
					return workflowReply{Text: "resumed work acknowledged"}
				}
			}, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("guardrail-file-evidence"), 0600))
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate a cancellable background check", nil))
			awaitTurnsSettled(t, ls)
			testwait.Within(t, 10*time.Second, "the child to reach its second request", func() bool {
				select {
				case <-started:
					return true
				default:
					return false
				}
			})
			tasks := ls.agent.Subagents()
			require.Len(t, tasks, 1)
			childID = tasks[0].ID
			runner.StopSubagent(childID)
			testwait.Within(t, 5*time.Second, "the child request to cancel", func() bool {
				select {
				case <-cancelled:
					return true
				default:
					return false
				}
			})
			testwait.Within(t, 5*time.Second, "the background cancellation to settle", func() bool { return ls.agent.pendingBackgroundAgents() == 0 && !ls.goalBusy() })
			require.False(t, ls.agent.PendingSubagentWork())
			testwait.Never(t, 300*time.Millisecond, "a user-stopped task starts an automatic reply", func() bool { return parents.Load() > 2 || ls.goalBusy() })
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Resume the stopped child", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 4, parents.Load())
			require.EqualValues(t, 3, children.Load())
			require.Len(t, ls.agent.Subagents(), 1)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 120, input+output)
		})
	}
}

func TestWorkflowBackgroundTaskFailurePreservesPartialOutput(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		for _, status := range []int{http.StatusBadRequest, http.StatusForbidden} {
			t.Run(fmt.Sprintf("%s/%d", backend, status), func(t *testing.T) {
				var parents, children atomic.Int32
				var shapesMu sync.Mutex
				var failedThinking []string
				release := make(chan struct{})
				var released sync.Once
				releaseFailure := func() { released.Do(func() { close(release) }) }
				rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
					if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
						if children.Add(1) == 1 {
							return workflowReply{Text: "partial-child-evidence", Tool: "ReadFile", Arguments: `{"path":"evidence.txt"}`}
						}
						select {
						case <-release:
						case <-request.Context.Done():
							return workflowReply{Text: "cancelled"}
						}
						assert.Contains(t, request.Body, "guardrail-file-evidence")
						var features struct{ Thinking json.RawMessage }
						if err := json.Unmarshal([]byte(request.Body), &features); err != nil {
							t.Error(err)
						}
						shapesMu.Lock()
						failedThinking = append(failedThinking, string(features.Thinking))
						shapesMu.Unlock()
						return workflowReply{Status: status, Text: "delegated-model-error-evidence"}
					}
					switch parents.Add(1) {
					case 1:
						return workflowReply{Tool: "Task", Arguments: `{"description":"Failing check","prompt":"perform the failing check","background":true}`}
					case 2:
						return workflowReply{Text: "the child is running"}
					default:
						assert.Regexp(t, backgroundNoticeHead(`task-\d+`, "Failing check", "failed"), request.Body)
						assert.Contains(t, request.Body, "delegated-model-error-evidence")
						assert.Contains(t, request.Body, "Partial output:")
						assert.Contains(t, request.Body, "partial-child-evidence")
						assert.NotRegexp(t, backgroundNoticeHead(`task-\d+`, "Failing check", "completed"), request.Body)
						return workflowReply{Text: "failed work acknowledged"}
					}
				}, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
					require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("guardrail-file-evidence"), 0600))
				})
				t.Cleanup(releaseFailure)
				runner := rig.runner(t, ls.id)
				drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate a background check that may fail", nil))
				awaitTurnsSettled(t, ls)
				runner.Close()
				releaseFailure()
				testwait.Within(t, 15*time.Second, "the failed background result to be delivered", func() bool { return parents.Load() >= 3 && !ls.goalBusy() && !ls.agent.PendingSubagentWork() })
				require.EqualValues(t, 3, parents.Load())
				if backend == "claude" && status == http.StatusBadRequest {
					require.GreaterOrEqual(t, children.Load(), int32(2))
					require.LessOrEqual(t, children.Load(), int32(4))
					if children.Load() > 2 {
						shapesMu.Lock()
						thinking := slices.Clone(failedThinking)
						shapesMu.Unlock()
						require.NotEmpty(t, thinking)
						require.NotEqual(t, thinking[0], thinking[len(thinking)-1], "SDK compatibility fallback must change its rejected thinking representation")
					}
				} else if status == http.StatusBadRequest {
					// A 400 is tried once more without the effort level, in case the model takes none.
					require.EqualValues(t, 3, children.Load())
				} else {
					require.EqualValues(t, 2, children.Load())
				}
				childAgents := ls.agent.liveSubagents()
				require.Len(t, childAgents, 1)
				var toolResults int
				for _, message := range childAgents[0].Messages() {
					if message.Role == "tool" {
						toolResults++
					}
				}
				require.Equal(t, 1, toolResults)
				input, output := ls.agent.UsageTokens()
				require.EqualValues(t, 80, input+output)
			})
		}
	}
}

func TestWorkflowTaskConcurrencyLimitQueuesAndReleases(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children, active, maximum atomic.Int32
			started, release := make(chan struct{}), make(chan struct{})
			var released sync.Once
			releaseFirst := func() { released.Do(func() { close(release) }) }
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					count := active.Add(1)
					for old := maximum.Load(); count > old && !maximum.CompareAndSwap(old, count); old = maximum.Load() {
					}
					defer active.Add(-1)
					if children.Add(1) == 1 {
						close(started)
						select {
						case <-release:
						case <-request.Context.Done():
							return workflowReply{Text: "cancelled"}
						}
						return workflowReply{Text: "first-slot-evidence"}
					}
					return workflowReply{Text: "second-slot-evidence"}
				}
				if parents.Add(1) == 1 {
					return workflowReply{Tools: []workflowCall{
						{Name: "Task", Arguments: `{"description":"First check","prompt":"first queued work","background":false}`},
						{Name: "Task", Arguments: `{"description":"Second check","prompt":"second queued work","background":false}`},
					}}
				}
				assert.Contains(t, request.Body, "first-slot-evidence")
				assert.Contains(t, request.Body, "second-slot-evidence")
				return workflowReply{Text: "both queued checks completed"}
			})
			t.Cleanup(releaseFirst)
			ls.agent.SetSubagentConcurrency(1)
			runner := rig.runner(t, ls.id)
			stream := runner.RunTurnStreaming(t.Context(), "Delegate two checks with one concurrent slot", nil)
			testwait.Within(t, 10*time.Second, "the first queued child to start", func() bool {
				select {
				case <-started:
					return true
				default:
					return false
				}
			})
			testwait.Never(t, 250*time.Millisecond, "the second child bypasses the single slot", func() bool { return children.Load() > 1 })
			releaseFirst()
			drainTurn(t, stream)
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 1, maximum.Load())
			require.EqualValues(t, 2, children.Load())
			require.EqualValues(t, 2, parents.Load())
			require.Len(t, ls.agent.Subagents(), 2)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 80, input+output)
		})
	}
}
