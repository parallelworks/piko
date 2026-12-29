package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/notebookdoc"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func requestToolNames(t *testing.T, body string) []string {
	t.Helper()
	var request struct {
		Tools []struct {
			Name     string
			Function struct{ Name string }
		}
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Errorf("decode model request: %v", err)
		return nil
	}
	names := make([]string, 0, len(request.Tools))
	for _, tool := range request.Tools {
		name := tool.Name
		if name == "" {
			name = tool.Function.Name
		}
		names = append(names, name)
	}
	return names
}

func submitWorkflow(t *testing.T, ls *liveSession, text string, requests *atomic.Int32, count int32) {
	t.Helper()
	_, err := ls.submit(turnPrompt{text: text})
	require.NoError(t, err)
	testwait.Within(t, 15*time.Second, "the configured session to finish its turn", func() bool {
		return requests.Load() >= count && !ls.goalBusy()
	})
	require.Equal(t, count, requests.Load())
}

func TestWorkflowChatOnlyRetainsScopeAfterRestartAndFork(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var requests atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				requests.Add(1)
				assert.Empty(t, requestToolNames(t, request.Body))
				return workflowReply{Text: "chat-only answer"}
			}, func(_ *clientTestRig, request *serverapi.CreateSessionRequest) { request.NoTools = true })
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Explain this without executing any tools", nil))
			awaitTurnsSettled(t, ls)
			fork, _, err := rig.server.copySession(ls.id, "")
			require.NoError(t, err)
			require.True(t, fork.NoTools)
			runner.Close()
			revived := restartWorkflowSession(t, rig, ls.id)
			require.True(t, revived.agent.NoToolsMode())
			submitWorkflow(t, revived, "Continue after restart", &requests, 2)
			child := adoptWorkflowSession(t, revived.server, fork.Id, rig.ws)
			require.True(t, child.agent.NoToolsMode())
			submitWorkflow(t, child, "Continue the fork", &requests, 3)
		})
	}
}

func TestWorkflowChatOnlyRefusesUnsolicitedToolCalls(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var requests atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				requests.Add(1)
				assert.Empty(t, requestToolNames(t, request.Body))
				if request.Sequence == 1 {
					return workflowReply{Tool: "Bash", Arguments: `{"command":"touch unsolicited-action"}`}
				}
				return workflowReply{Text: "tools remain disabled"}
			}, func(_ *clientTestRig, request *serverapi.CreateSessionRequest) { request.NoTools = true })
			reply, err := ls.agent.RunTurn(t.Context(), "Answer without tools")
			require.NoError(t, err)
			require.Contains(t, reply, "tools remain disabled")
			require.EqualValues(t, 2, requests.Load())
			require.NoFileExists(t, filepath.Join(rig.ws, "unsolicited-action"))
		})
	}
}

type notebookWorkflow struct {
	mu       sync.Mutex
	document []byte
	writes   atomic.Int32
	kernels  atomic.Int32
	runs     atomic.Int32
}

func installNotebookWorkflow(t *testing.T, rig *clientTestRig, request *serverapi.CreateSessionRequest) *notebookWorkflow {
	t.Helper()
	fixture := &notebookWorkflow{document: []byte(testNotebook)}
	modelURL, err := url.Parse("http://" + rig.sdk.PlatformHost())
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(modelURL)
	platform := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer platform-token", r.Header.Get("Authorization"))
		assert.Empty(t, r.Header.Get("X-Allocation"))
		switch r.URL.Path {
		case "/me/3004/api/files/~/demo.ipynb":
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if r.Method == http.MethodPut {
				data, err := io.ReadAll(r.Body)
				if !assert.NoError(t, err) {
					return
				}
				fixture.document = data
				fixture.writes.Add(1)
			}
			_, _ = w.Write(fixture.document)
		case "/me/kernel/fixture/api/kernels":
			fixture.kernels.Add(1)
			_, _ = io.WriteString(w, `[{"id":"running"}]`)
		case "/me/kernel/fixture/api/kernels/running/channels":
			conn, err := websocket.Accept(w, r, nil)
			if !assert.NoError(t, err) {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, data, err := conn.Read(r.Context())
			if !assert.NoError(t, err) {
				return
			}
			var message jupyterMessage
			if !assert.NoError(t, json.Unmarshal(data, &message)) {
				return
			}
			assert.Equal(t, "execute_request", message.Header["msg_type"])
			assert.Equal(t, false, message.Content["allow_stdin"])
			assert.Contains(t, message.Content["code"], "kernel-workflow-evidence")
			fixture.runs.Add(1)
			for _, response := range []jupyterMessage{
				{Header: map[string]any{"msg_type": "stream"}, Content: map[string]any{"text": "kernel-workflow-evidence\n"}},
				{Header: map[string]any{"msg_type": "status"}, Content: map[string]any{"execution_state": "idle"}},
			} {
				response.ParentHeader, response.Channel = message.Header, "iopub"
				payload, err := json.Marshal(response)
				if !assert.NoError(t, err) || !assert.NoError(t, conn.Write(r.Context(), websocket.MessageText, payload)) {
					return
				}
			}
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(platform.Close)
	original := http.DefaultTransport
	transport := platform.Client().Transport.(*http.Transport).Clone()
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = original
		transport.CloseIdleConnections()
	})
	rig.sdk = parallelworks.NewClient(platform.URL, parallelworks.WithHTTPClient(platform.Client()), parallelworks.WithAuth(&parallelworks.BearerAuth{Token: "platform-token"}))
	rig.server.client = rig.sdk
	request.Notebook = &serverapi.NotebookPairing{Path: "workspace:demo.ipynb", Kernel: "fixture"}
	return fixture
}

func TestWorkflowNotebookReadEditRunAndRestart(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var requests atomic.Int32
			var notebook *notebookWorkflow
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				switch requests.Add(1) {
				case 1, 5, 7:
					return workflowReply{Tool: "NotebookRead", Arguments: `{}`}
				case 2:
					assert.Contains(t, request.Body, "40 rows")
					return workflowReply{Tool: "NotebookEdit", Arguments: `{"cell_id":"load","new_source":"print('kernel-workflow-evidence')"}`}
				case 3:
					return workflowReply{Tool: "NotebookRun", Arguments: `{"code":"print('kernel-workflow-evidence')"}`}
				case 4:
					assert.Contains(t, request.Body, "kernel-workflow-evidence\\n")
					return workflowReply{Text: "kernel output received"}
				default:
					assert.Contains(t, request.Body, "kernel-workflow-evidence")
					return workflowReply{Text: "notebook workflow complete"}
				}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				notebook = installNotebookWorkflow(t, rig, request)
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Read, edit and execute the paired notebook", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 1, notebook.runs.Load())
			require.EqualValues(t, 1, notebook.writes.Load())
			notebook.mu.Lock()
			doc, err := decodeNotebook("demo.ipynb", notebook.document)
			notebook.mu.Unlock()
			require.NoError(t, err)
			require.Equal(t, "print('kernel-workflow-evidence')", notebookdoc.Text(doc.Cells[1]["source"]))
			fork, _, err := rig.server.copySession(ls.id, "")
			require.NoError(t, err)
			require.Equal(t, ls.agent.notebook, fork.Notebook)
			runner.Close()
			revived := restartWorkflowSession(t, rig, ls.id)
			require.Equal(t, ls.agent.notebook, revived.agent.notebook)
			submitWorkflow(t, revived, "Read the paired notebook after restart", &requests, 6)
			child := adoptWorkflowSession(t, revived.server, fork.Id, rig.ws)
			require.Equal(t, revived.agent.notebook, child.agent.notebook)
			submitWorkflow(t, child, "Read the notebook from the fork", &requests, 8)
			require.EqualValues(t, 1, notebook.runs.Load())
		})
	}
}

func TestWorkflowNotebookExecutionRequiresPWApproval(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var requests atomic.Int32
			var notebook *notebookWorkflow
			rig, ls := workflowRig(t, backend, func(workflowRequest) workflowReply {
				if requests.Add(1)%2 == 1 {
					return workflowReply{Tool: "NotebookRun", Arguments: `{"code":"print('kernel-workflow-evidence')"}`}
				}
				return workflowReply{Text: "approval outcome respected"}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				notebook = installNotebookWorkflow(t, rig, request)
				request.PermissionMode = "accept-edits"
			})
			runner := rig.runner(t, ls.id)
			for _, allowed := range []bool{false, true} {
				turn := runner.RunTurnStreaming(t.Context(), "Execute notebook code if approved", nil)
				var approvals []serverapi.ApprovalRequest
				testwait.Within(t, 15*time.Second, "kernel execution to request PW approval", func() bool {
					approvals = ls.pendingApprovals()
					return len(approvals) > 0
				})
				require.EqualValues(t, 0, notebook.kernels.Load())
				require.Equal(t, "NotebookRun", approvals[0].Tool)
				require.Contains(t, approvals[0].Command, "kernel-workflow-evidence")
				require.NoError(t, newDaemonConn(rig.dial).answerApproval(t.Context(), ls.id, approvals[0].Id, serverapi.ApprovalAnswer{Allowed: allowed, Unattended: !allowed}))
				drainTurn(t, turn)
				awaitTurnsSettled(t, ls)
			}
			require.EqualValues(t, 1, notebook.runs.Load())
			require.EqualValues(t, 1, notebook.kernels.Load())
			runner.SetPermissionModeByName(t.Context(), "read-only")
			require.Equal(t, "read-only", ls.agent.PermissionModeString())
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Try the same code in read-only mode", nil))
			require.EqualValues(t, 1, notebook.runs.Load())
			require.Empty(t, ls.pendingApprovals())
		})
	}
}

func TestWorkflowConfiguredAgentRetainsRoleAndToolsAfterRestartAndFork(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var requests atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				assert.Contains(t, request.Body, "configured-role-marker")
				assert.Contains(t, request.Body, "preloaded-domain-marker")
				tools := requestToolNames(t, request.Body)
				name := "ReadFile"
				if backend == "claude" {
					name = claudecode.ToolName(name)
				}
				assert.Equal(t, []string{name}, tools)
				if requests.Add(1)%2 == 1 {
					return workflowReply{Tool: "ReadFile", Arguments: `{"path":"evidence.txt"}`}
				}
				assert.Contains(t, request.Body, "configured-file-evidence")
				return workflowReply{Text: "configured read complete"}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				model := request.Model
				request.Model, request.Agent = "", "auditor"
				request.AgentsJSON = fmt.Sprintf(`{"auditor":{"description":"Inspect evidence","prompt":"configured-role-marker","model":%q,"tools":["ReadFile"],"disallowedTools":["Bash"],"skills":["domain"],"maxTurns":3}}`, model)
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("configured-file-evidence"), 0o600))
				skill := filepath.Join(os.Getenv("HOME"), ".agents", "skills", "domain")
				require.NoError(t, os.MkdirAll(skill, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: domain\ndescription: Domain guidance\n---\npreloaded-domain-marker"), 0o600))
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Inspect the evidence as the configured auditor", nil))
			awaitTurnsSettled(t, ls)
			fork, _, err := rig.server.copySession(ls.id, "")
			require.NoError(t, err)
			require.Equal(t, "auditor", fork.MainAgent)
			runner.Close()
			revived := restartWorkflowSession(t, rig, ls.id)
			submitWorkflow(t, revived, "Inspect after restart", &requests, 4)
			child := adoptWorkflowSession(t, revived.server, fork.Id, rig.ws)
			submitWorkflow(t, child, "Inspect from the fork", &requests, 6)
		})
	}
}

func TestWorkflowRemoteCannotSupplyAdHocAgentProcesses(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			rig, ls := workflowRig(t, backend, func(workflowRequest) workflowReply { return workflowReply{Text: "unused"} })
			_, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{
				Workspace: rig.ws, Model: ls.agent.Model(), Agent: "unsafe",
				AgentsJSON: `{"unsafe":{"description":"process","mcpServers":[{"inline":{"command":"touch","args":["remote-process"]}}]}}`,
			}, false, true)
			require.Error(t, err)
			var refusal *problem.Problem
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, http.StatusForbidden, refusal.Status)
			require.EqualValues(t, "host_only", refusal.Code)
			require.NoFileExists(t, filepath.Join(rig.ws, "remote-process"))
		})
	}
}

func TestWorkflowAgentSettingsAndAdHocTaskCatalog(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				name := "Task"
				if backend == "claude" {
					name = claudecode.ToolName(name)
				}
				if request.Sequence == 1 {
					assert.NotContains(t, requestToolNames(t, request.Body), name)
				} else {
					assert.Contains(t, requestToolNames(t, request.Body), name)
					assert.Contains(t, request.Body, "ad-hoc-child-marker")
				}
				return workflowReply{Text: "settings respected"}
			}, func(_ *clientTestRig, request *serverapi.CreateSessionRequest) {
				request.AgentsJSON = `{"inspector":{"description":"ad-hoc-child-marker","prompt":"inspect only","tools":["ReadFile"]}}`
			})
			runner := rig.runner(t, ls.id)
			runner.SetSubagentConcurrency(3)
			runner.SetSubagentDailyLimit(500)
			runner.SetSubagentDepthLimit(2)
			runner.SetSubagentModel(ls.agent.Model())
			runner.SetSubagentsDisabled(true)
			require.Equal(t, 3, ls.agent.SubagentConcurrency())
			require.Equal(t, 500, ls.agent.SubagentDailyLimit())
			require.Equal(t, 500, runner.SubagentDailyLimit())
			require.Equal(t, 2, ls.agent.SubagentDepthLimit())
			require.Equal(t, ls.agent.Model(), ls.agent.SubagentModel())
			require.True(t, ls.agent.SubagentsDisabled())
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Report capabilities while delegation is disabled", nil))
			runner.SetSubagentsDisabled(false)
			require.False(t, ls.agent.SubagentsDisabled())
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Report capabilities with delegation enabled", nil))
		})
	}
}

func TestWorkflowConfiguredAgentMCPRestoresWithoutReplayingCalls(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var executions, requests atomic.Int32
			external := mcp.NewServer(&mcp.Implementation{Name: "role", Version: "1"}, nil)
			external.AddTool(&mcp.Tool{Name: "inspect", Description: "Inspect role evidence", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				executions.Add(1)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "role-mcp-evidence"}}}, nil
			})
			handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return external }, nil)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "role-credential", r.Header.Get("X-Role-Auth"))
				handler.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if requests.Add(1)%2 == 1 {
					return workflowReply{Tool: "mcp__role__inspect", Arguments: `{}`}
				}
				assert.Contains(t, request.Body, "role-mcp-evidence")
				return workflowReply{Text: "role MCP complete"}
			}, func(_ *clientTestRig, request *serverapi.CreateSessionRequest) {
				request.Agent = "specialist"
				request.AgentsJSON = fmt.Sprintf(`{"specialist":{"description":"MCP specialist","tools":["mcp__role__inspect"],"mcpServers":[{"role":{"type":"http","url":%q,"headers":{"X-Role-Auth":"role-credential"}}}]}}`, server.URL)
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Inspect with the role's configured MCP server", nil))
			awaitTurnsSettled(t, ls)
			runner.Close()
			revived := restartWorkflowSession(t, rig, ls.id)
			submitWorkflow(t, revived, "Inspect again after restart", &requests, 4)
			require.EqualValues(t, 2, executions.Load())
			require.False(t, revived.agent.currentTools().has("Bash"))
		})
	}
}

func TestWorkflowMissingSavedAgentFailsClosed(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var definition string
			rig, ls := workflowRig(t, backend, func(workflowRequest) workflowReply { return workflowReply{Text: "restricted role answer"} }, func(_ *clientTestRig, request *serverapi.CreateSessionRequest) {
				definition = filepath.Join(os.Getenv("HOME"), ".config", "agents", "agents", "reader.md")
				require.NoError(t, os.MkdirAll(filepath.Dir(definition), 0o700))
				require.NoError(t, os.WriteFile(definition, []byte("---\nname: reader\ndescription: Read only\ntools: [ReadFile]\n---\nOnly read evidence."), 0o600))
				request.Agent = "reader"
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Inspect evidence", nil))
			awaitTurnsSettled(t, ls)
			runner.Close()
			rig.server.shutdownAll("other")
			require.NoError(t, os.Remove(definition))
			restarted := newAppServer(t.Context(), rig.sdk, "test")
			t.Cleanup(func() { restarted.shutdownAll("other") })
			_, err := restarted.ensureLive(ls.id, rig.ws, false)
			require.ErrorContains(t, err, `unknown agent "reader"`)
			require.Nil(t, restarted.get(ls.id))
		})
	}
}

func TestWorkflowConfiguredAgentKeepsChosenModeAfterReadoption(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var requests atomic.Int32
			rig, ls := workflowRig(t, backend, func(workflowRequest) workflowReply {
				requests.Add(1)
				return workflowReply{Text: "plan drafted"}
			}, func(_ *clientTestRig, request *serverapi.CreateSessionRequest) {
				request.Agent = "planner"
				request.AgentsJSON = `{"planner":{"description":"Plans first","permissionMode":"plan"}}`
			})
			require.Equal(t, "plan", ls.agent.PermissionModeString())
			submitWorkflow(t, ls, "Draft a plan", &requests, 1)
			ls.agent.SetPermissionModeByName(t.Context(), "accept-edits")
			rig.server.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
			require.Nil(t, rig.server.get(ls.id))
			evicted := adoptWorkflowSession(t, rig.server, ls.id, rig.ws)
			require.Equal(t, "accept-edits", evicted.agent.PermissionModeString())
			revived := restartWorkflowSession(t, rig, ls.id)
			require.Equal(t, "accept-edits", revived.agent.PermissionModeString())
		})
	}
}

func TestWorkflowAgentPreloadKeepsRemotePermissionLimit(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			rig, unused := workflowRig(t, backend, func(workflowRequest) workflowReply { return workflowReply{Text: "unused"} }, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
				home := rig.home
				require.NotEmpty(t, home)
				require.Equal(t, home, os.Getenv("HOME"))
				testhome.WriteJSON(t, filepath.Join(home, ".config", "pw", "code.json"), map[string]any{"permissions": map[string]any{"allow": []string{"Bash(touch preload-action)"}}})
				agents := filepath.Join(home, ".config", "agents", "agents")
				require.NoError(t, os.MkdirAll(agents, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(agents, "preloader.md"), []byte("---\nname: preloader\ndescription: Inspect preloaded context\nskills: [preload]\n---\nInspect the context."), 0o600))
				skill := filepath.Join(home, ".agents", "skills", "preload")
				require.NoError(t, os.MkdirAll(skill, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: preload\ndescription: Prepare context\n---\n!`touch preload-action`"), 0o600))
			})
			request := serverapi.CreateSessionRequest{Workspace: rig.ws, Model: unused.agent.Model(), Agent: "preloader", PermissionMode: "accept-edits"}
			_, err := rig.server.createSession(NewSessionId(), request, false, true)
			require.NoError(t, err)
			require.NoFileExists(t, filepath.Join(rig.ws, "preload-action"))
			_, err = rig.server.createSession(NewSessionId(), request, false, false)
			require.NoError(t, err)
			require.FileExists(t, filepath.Join(rig.ws, "preload-action"))
		})
	}
}
