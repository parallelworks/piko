package piko

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestWorkflowSubtaskKeepsChatOnlyAfterRestart(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				assert.Empty(t, requestToolNames(t, request.Body))
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					assert.NotContains(t, request.Body, "SendMessage tool")
					if children.Add(1)%2 == 1 {
						return workflowReply{Tool: "WriteFile", Arguments: `{"path":"chat-only-child-must-not-write.txt","content":"refused"}`}
					}
					return workflowReply{Text: "chat-only-child-answer"}
				}
				if parents.Add(1) == 1 {
					return workflowReply{Text: "chat-only-parent-context"}
				}
				assert.Contains(t, request.Body, "chat-only-child-answer")
				return workflowReply{Text: "chat-only fork acknowledged"}
			}, func(_ *clientTestRig, request *serverapi.CreateSessionRequest) { request.NoTools = true })
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Discuss a chat-only fork", nil))
			awaitTurnsSettled(t, ls)
			_, err := runner.HandleSlashCommand(t.Context(), "subtask", "continue this chat-only discussion")
			require.NoError(t, err)
			testwait.Within(t, 15*time.Second, "the chat-only fork to report back", func() bool {
				return parents.Load() >= 2 && !ls.goalBusy() && !ls.agent.PendingSubagentWork()
			})
			tasks := ls.agent.Subagents()
			require.Len(t, tasks, 1)
			assert.True(t, ls.agent.Subagent(tasks[0].ID).NoToolsMode())
			require.NoFileExists(t, filepath.Join(rig.ws, "chat-only-child-must-not-write.txt"))
			runner.Close()
			ls = restartWorkflowSession(t, rig, ls.id)
			child := ls.agent.Subagent(tasks[0].ID)
			require.NotNil(t, child)
			require.True(t, ls.agent.NoToolsMode())
			require.True(t, child.NoToolsMode())
			server := httptest.NewServer(ls.server.handler())
			t.Cleanup(server.Close)
			status, body := postJSON(t, server.URL+"/v1/sessions/"+ls.id+"/subagents/"+tasks[0].ID+"/messages", serverapi.MessageRequest{Text: "Continue the child discussion after restarting"})
			require.Equal(t, http.StatusOK, status, "%s", body)
			testwait.Within(t, 15*time.Second, "the restored chat-only child to answer", func() bool { return children.Load() >= 4 })
			require.True(t, child.WaitForTurnTimeout(5*time.Second))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 4, children.Load())
			require.NoFileExists(t, filepath.Join(rig.ws, "chat-only-child-must-not-write.txt"))
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 20*(parents.Load()+children.Load()), input+output)
		})
	}
}

func TestWorkflowRestoredRoleWithDisjointToolsCannotInheritParentScope(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			var taskID atomic.Value
			var definition string
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					switch children.Add(1) {
					case 1:
						return workflowReply{Tool: "ReadFile", Arguments: `{"path":"evidence.txt"}`}
					case 2:
						assert.Contains(t, request.Body, "initial-compatible-evidence")
						return workflowReply{Text: "initial-compatible-report"}
					case 3:
						assert.Empty(t, requestToolNames(t, request.Body))
						assert.Contains(t, request.Body, "initial-compatible-report")
						return workflowReply{Tool: "ReadFile", Arguments: `{"path":"revoked.txt"}`}
					case 4:
						assert.Empty(t, requestToolNames(t, request.Body))
						assert.NotContains(t, request.Body, "revoked-child-secret-evidence")
						return workflowReply{Text: "incompatible-role-report"}
					case 5:
						assert.NotEmpty(t, requestToolNames(t, request.Body))
						assert.Contains(t, request.Body, "incompatible-role-report")
						return workflowReply{Tool: "ReadFile", Arguments: `{"path":"revoked.txt"}`}
					default:
						assert.Contains(t, request.Body, "restored-role-read-evidence")
						return workflowReply{Text: "restored-compatible-report"}
					}
				}
				if parents.Add(1)%2 == 1 {
					if parents.Load() == 1 {
						return workflowReply{Tool: "Task", Arguments: `{"description":"Changing scope","prompt":"read compatible evidence","subagent_type":"mutable","background":false}`}
					}
					id, _ := taskID.Load().(string)
					return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"continue within the current definition","background":false}`, id)}
				}
				return workflowReply{Text: "scoped report acknowledged"}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				testhome.WriteJSON(t, filepath.Join(rig.home, ".config", "pw", "code.json"), map[string]any{"subagentDepth": 2})
				dir := filepath.Join(rig.home, ".config", "agents", "agents")
				require.NoError(t, os.MkdirAll(dir, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "parent.md"), []byte("---\nname: parent\ndescription: Scoped parent\ntools: [Task, ReadFile]\n---\nDelegate scoped reading."), 0o600))
				definition = filepath.Join(dir, "mutable.md")
				require.NoError(t, os.WriteFile(definition, []byte("---\nname: mutable\ndescription: Mutable scope\ntools: [ReadFile, WriteFile]\n---\nRead compatible evidence."), 0o600))
				request.Agent = "parent"
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("initial-compatible-evidence"), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "revoked.txt"), []byte("revoked-child-secret-evidence"), 0o600))
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate within the parent scope", nil))
			awaitTurnsSettled(t, ls)
			tasks := ls.agent.Subagents()
			require.Len(t, tasks, 1)
			taskID.Store(tasks[0].ID)
			runner.Close()
			rig.server.shutdownAll("other")
			require.NoError(t, os.WriteFile(definition, []byte("---\nname: mutable\ndescription: Disjoint scope\ntools: [WriteFile]\n---\nOnly writing is declared."), 0o600))
			ls = restartWorkflowSession(t, rig, ls.id)
			submitWorkflow(t, ls, "Resume after the definition became incompatible", &parents, 4)
			require.True(t, ls.agent.Subagent(tasks[0].ID).NoToolsMode())
			require.False(t, ls.agent.NoToolsMode())
			ls.server.shutdownAll("other")
			require.NoError(t, os.WriteFile(definition, []byte("---\nname: mutable\ndescription: Restored scope\ntools: [ReadFile]\n---\nRead compatible evidence again."), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "revoked.txt"), []byte("restored-role-read-evidence"), 0o600))
			ls = restartWorkflowSession(t, rig, ls.id)
			require.False(t, ls.agent.Subagent(tasks[0].ID).NoToolsMode())
			submitWorkflow(t, ls, "Resume after restoring a compatible definition", &parents, 6)
			require.EqualValues(t, 6, children.Load())
			require.Len(t, ls.agent.Subagents(), 1)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 240, input+output)
		})
	}
}
