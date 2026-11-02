package code

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowPreloadedSkillRefreshUsesCommandOrigin(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var phase, requests atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				requests.Add(1)
				if phase.Load() == 1 {
					assert.NotContains(t, request.Body, "origin-preload-shell-evidence")
					assert.Contains(t, request.Body, shellNotAllowedNotice)
				} else {
					assert.Contains(t, request.Body, "origin-preload-shell-evidence")
				}
				return workflowReply{Text: "origin-preload-report"}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				writeSkill(t, filepath.Join(rig.home, ".agents", "skills"), "domain", "!`printf x >> origin-runs.txt; printf origin-preload-shell-evidence`")
				request.PermissionMode = "accept-edits"
				request.AllowedTools = []string{"Bash"}
				request.RemoteControl = new(true)
				request.Agent = "preloader"
				request.AgentsJSON = `{"preloader":{"description":"Origin specialist","prompt":"origin-specialization","tools":["ReadFile"],"skills":["domain"]}}`
			})
			runner := rig.runner(t, ls.id)
			assertRuns := func(want string) {
				data, err := os.ReadFile(filepath.Join(rig.ws, "origin-runs.txt"))
				require.NoError(t, err)
				require.Equal(t, want, string(data))
			}
			assertRuns("x")
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Start from the host", nil))
			awaitTurnsSettled(t, ls)
			require.False(t, ls.agent.engine.RemoteTurn())
			status, body := remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/commands", serverapi.CommandRequest{Name: "skills", Args: "reload"})
			require.Equal(t, http.StatusOK, status, string(body))
			assertRuns("x")
			require.False(t, ls.agent.engine.RemoteTurn())
			phase.Store(1)
			_, err := ls.submit(turnPrompt{text: "Continue from the web", remote: true, turnId: newTurnId()})
			require.NoError(t, err)
			awaitTurnsSettled(t, ls)
			require.True(t, ls.agent.engine.RemoteTurn())
			_, err = runner.HandleSlashCommand(t.Context(), "skills", "reload")
			require.NoError(t, err)
			assertRuns("xx")
			require.True(t, ls.agent.engine.RemoteTurn())
			phase.Store(2)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Continue on the host", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 3, requests.Load())
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 60, input+output)
		})
	}
}

func TestWorkflowPreloadedChildKeepsRemoteOrigin(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		for _, remote := range []bool{false, true} {
			t.Run(backend+"/"+map[bool]string{false: "local", true: "remote"}[remote], func(t *testing.T) {
				var parents, children atomic.Int32
				var taskID atomic.Value
				rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
					if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
						children.Add(1)
						assert.Contains(t, request.Body, "child-origin-specialization")
						if remote {
							assert.NotContains(t, request.Body, "child-preload-shell-evidence")
							assert.Contains(t, request.Body, shellNotAllowedNotice)
						} else {
							assert.Contains(t, request.Body, "child-preload-shell-evidence")
						}
						return workflowReply{Text: "child-origin-report"}
					}
					assert.NotContains(t, request.Body, "child-preload-shell-evidence")
					if parents.Add(1)%2 == 1 {
						if id, _ := taskID.Load().(string); id != "" {
							return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"Continue the specialized work","background":false}`, id)}
						}
						return workflowReply{Tool: "Task", Arguments: `{"description":"Origin specialist","prompt":"Do the specialized work","subagent_type":"preloader","background":false}`}
					}
					return workflowReply{Text: "child origin acknowledged"}
				}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
					writeSkill(t, filepath.Join(rig.home, ".agents", "skills"), "domain", "!`printf x >> child-origin-runs.txt; printf child-preload-shell-evidence`")
					request.PermissionMode = "accept-edits"
					request.AllowedTools = []string{"Bash"}
					request.AgentsJSON = `{"preloader":{"description":"Origin specialist","prompt":"child-origin-specialization","tools":["ReadFile"],"skills":["domain"]}}`
				})
				_, err := ls.submit(turnPrompt{text: "Delegate the work", remote: remote, turnId: newTurnId()})
				require.NoError(t, err)
				awaitTurnsSettled(t, ls)
				tasks := ls.agent.Subagents()
				require.Len(t, tasks, 1)
				taskID.Store(tasks[0].ID)
				runner := rig.runner(t, ls.id)
				_, err = runner.HandleSlashCommand(t.Context(), "skills", "reload")
				require.NoError(t, err)
				counter := filepath.Join(rig.ws, "child-origin-runs.txt")
				if remote {
					require.NoFileExists(t, counter)
				} else {
					data, err := os.ReadFile(counter)
					require.NoError(t, err)
					require.Equal(t, "xx", string(data))
				}
				drainTurn(t, runner.RunTurnStreaming(t.Context(), "Continue from the host", nil))
				awaitTurnsSettled(t, ls)
				require.EqualValues(t, 4, parents.Load())
				require.EqualValues(t, 2, children.Load())
				require.Len(t, ls.agent.Subagents(), 1)
				input, output := ls.agent.UsageTokens()
				require.EqualValues(t, 120, input+output)
			})
		}
	}
}
