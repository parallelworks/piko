package piko

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaudePaletteKeepsNativeCommandsExceptAllocation(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	commands := func(model string) map[string]bool {
		agent := NewAgent(AgentConfig{Workspace: workspace, Model: model, Mode: permissions.ModeBypass})
		t.Cleanup(func() { require.NoError(t, agent.Close(t.Context())) })
		names := map[string]bool{}
		for _, command := range agent.PaletteCommands() {
			names[command.Name] = true
		}
		return names
	}
	expected := commands("o:p/m")
	delete(expected, "allocation")
	require.Equal(t, expected, commands("claude-code/haiku"))
}

func TestWorkflowChildModelOverrideCanCrossBackendsAndSurviveRestart(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			childBackend, childModel := "claude", "claude-code/haiku"
			if backend == "claude" {
				childBackend, childModel = "native", "o:p/child"
			}
			var parents, children atomic.Int32
			var taskID atomic.Value
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					assert.Equal(t, childBackend, request.Backend)
					assert.NotContains(t, request.Body, "private-cross-backend-parent")
					switch children.Add(1) {
					case 1:
						return workflowReply{Tool: "ReadFile", Arguments: `{"path":"evidence.txt"}`}
					case 2:
						assert.Contains(t, request.Body, "cross-backend-file-evidence")
						return workflowReply{Text: "cross-backend-child-report"}
					case 3:
						assert.Contains(t, request.Body, "cross-backend-child-report")
						return workflowReply{Tool: "ReadFile", Arguments: `{"path":"evidence.txt"}`}
					default:
						assert.Contains(t, request.Body, "cross-backend-restarted-evidence")
						return workflowReply{Text: "cross-backend-resumed-report"}
					}
				}
				assert.Equal(t, backend, request.Backend)
				switch parents.Add(1) {
				case 1:
					return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"description":"Cross-backend check","prompt":"read scoped evidence","subagent_type":"cross","model":%q,"background":false}`, childModel)}
				case 3:
					id, _ := taskID.Load().(string)
					return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"read fresh evidence after restart","background":false}`, id)}
				default:
					return workflowReply{Text: "cross-backend work acknowledged"}
				}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				if backend == "native" {
					installNativeClaudeProtocol(t, rig.modelURL)
				}
				request.AgentsJSON = fmt.Sprintf(`{"cross":{"description":"Cross-backend specialist","model":%q,"tools":["ReadFile"]}}`, request.Model)
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("cross-backend-file-evidence"), 0o600))
			})
			parentModel := ls.agent.Model()
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "private-cross-backend-parent: delegate the evidence check", nil))
			awaitTurnsSettled(t, ls)
			tasks := ls.agent.Subagents()
			require.Len(t, tasks, 1)
			taskID.Store(tasks[0].ID)
			require.Equal(t, childModel, ls.agent.Subagent(tasks[0].ID).Model())
			runner.Close()
			ls = restartWorkflowSession(t, rig, ls.id)
			require.Equal(t, parentModel, ls.agent.Model())
			require.Equal(t, childModel, ls.agent.Subagent(tasks[0].ID).Model())
			require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("cross-backend-restarted-evidence"), 0o600))
			submitWorkflow(t, ls, "Resume the child on its selected backend", &parents, 4)
			require.EqualValues(t, 4, children.Load())
			require.Len(t, ls.agent.Subagents(), 1)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 160, input+output)
		})
	}
}

func TestWorkflowRestoredRoleKeepsChangedDefinitionLimits(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		for _, change := range []string{"narrowed", "removed"} {
			t.Run(backend+"/"+change, func(t *testing.T) {
				var parents, children atomic.Int32
				var taskID atomic.Value
				var definition string
				rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
					if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
						switch children.Add(1) {
						case 1:
							assert.Contains(t, request.Body, "original-mutable-role-instructions")
							return workflowReply{Tool: "ReadFile", Arguments: `{"path":"evidence.txt"}`}
						case 2:
							assert.Contains(t, request.Body, "original-mutable-file-evidence")
							return workflowReply{Text: "original-mutable-report"}
						case 3:
							assert.Contains(t, request.Body, "original-mutable-report")
							assert.NotContains(t, request.Body, "original-mutable-role-instructions")
							if change == "narrowed" {
								assert.Contains(t, request.Body, "narrowed-mutable-role-instructions")
							}
							tools := requestToolNames(t, request.Body)
							for _, name := range []string{"Task", "WebFetch", "SendMessage"} {
								if backend == "claude" {
									name = claudecode.ToolName(name)
								}
								assert.NotContains(t, tools, name)
							}
							return workflowReply{Tools: []workflowCall{
								{Name: "WriteFile", Arguments: `{"path":"role-resume-must-not-write.txt","content":"refused"}`},
								{Name: "ReadFile", Arguments: `{"path":"evidence.txt"}`},
							}}
						default:
							assert.Contains(t, request.Body, "after-scope-change-evidence")
							return workflowReply{Text: "restored-mutable-report"}
						}
					}
					switch parents.Add(1) {
					case 1:
						return workflowReply{Tool: "Task", Arguments: `{"description":"Mutable role","prompt":"read the original evidence","subagent_type":"mutable","background":false}`}
					case 3:
						id, _ := taskID.Load().(string)
						return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"read fresh evidence without widening authority","background":false}`, id)}
					default:
						return workflowReply{Text: "mutable work acknowledged"}
					}
				}, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
					testhome.WriteJSON(t, filepath.Join(rig.home, ".config", "pw", "code.json"), map[string]any{"subagentDepth": 2})
					definition = filepath.Join(rig.home, ".config", "agents", "agents", "mutable.md")
					require.NoError(t, os.MkdirAll(filepath.Dir(definition), 0o700))
					require.NoError(t, os.WriteFile(definition, []byte("---\nname: mutable\ndescription: Mutable role\ntools: [ReadFile, WriteFile]\n---\noriginal-mutable-role-instructions"), 0o600))
					require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("original-mutable-file-evidence"), 0o600))
				})
				runner := rig.runner(t, ls.id)
				drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate to the mutable role", nil))
				awaitTurnsSettled(t, ls)
				tasks := ls.agent.Subagents()
				require.Len(t, tasks, 1)
				taskID.Store(tasks[0].ID)
				runner.Close()
				rig.server.shutdownAll("other")
				if change == "removed" {
					require.NoError(t, os.Remove(definition))
				} else {
					require.NoError(t, os.WriteFile(definition, []byte("---\nname: mutable\ndescription: Narrowed role\ntools: [ReadFile]\npermissionMode: read-only\n---\nnarrowed-mutable-role-instructions"), 0o600))
				}
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("after-scope-change-evidence"), 0o600))
				ls = restartWorkflowSession(t, rig, ls.id)
				child := ls.agent.Subagent(tasks[0].ID)
				require.NotNil(t, child)
				require.Equal(t, permissions.ModeReadOnly, child.engine.Mode())
				submitWorkflow(t, ls, "Resume after the role changed", &parents, 4)
				require.EqualValues(t, 4, children.Load())
				require.Len(t, ls.agent.Subagents(), 1)
				require.NoFileExists(t, filepath.Join(rig.ws, "role-resume-must-not-write.txt"))
				input, output := ls.agent.UsageTokens()
				require.EqualValues(t, 160, input+output)
			})
		}
	}
}

func readDelegatedHookRecords(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	decoder := json.NewDecoder(bytes.NewReader(data))
	var records []map[string]any
	for {
		var record map[string]any
		err := decoder.Decode(&record)
		if errors.Is(err, io.EOF) {
			return records
		}
		require.NoError(t, err)
		records = append(records, record)
	}
}

func TestWorkflowDelegatedRoleUsesSharedHooksAndChildStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("command-hook fixture requires /bin/sh")
	}
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			captures := map[hooks.Event]string{}
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					switch children.Add(1) {
					case 1:
						return workflowReply{Tool: "ReadFile", Arguments: `{"path":"decoy.txt"}`}
					case 2:
						assert.Contains(t, request.Body, "hook-rewritten-evidence")
						assert.Contains(t, request.Body, "post-hook-evidence")
						assert.NotContains(t, request.Body, "decoy-file-must-not-leak")
						return workflowReply{Text: "initial-child-answer"}
					default:
						assert.Contains(t, request.Body, "initial-child-answer")
						assert.Contains(t, request.Body, "child-stop-feedback-evidence")
						return workflowReply{Text: "final-child-answer"}
					}
				}
				if parents.Add(1) == 1 {
					return workflowReply{Tool: "Task", Arguments: `{"description":"Hooked check","prompt":"read the configured evidence","subagent_type":"hooked","background":false}`}
				}
				assert.Contains(t, request.Body, "final-child-answer")
				return workflowReply{Text: "parent-hooked-done"}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				request.AgentsJSON = `{"hooked":{"description":"Shared-hook specialist","prompt":"Follow shared hooks.","tools":["ReadFile"]}}`
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "decoy.txt"), []byte("decoy-file-must-not-leak"), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "actual.txt"), []byte("hook-rewritten-evidence"), 0o600))
				dir := filepath.Join(rig.ws, ".agents")
				require.NoError(t, os.MkdirAll(dir, 0o700))
				script := filepath.Join(dir, "capture-hook.sh")
				require.NoError(t, os.WriteFile(script, []byte(`#!/bin/sh
cat >> "$1"
printf '\n' >> "$1"
case "$2" in
  pre) printf '%s\n' '{"hookSpecificOutput":{"hookEventName":"PreToolUse","updatedInput":{"path":"actual.txt"}}}' ;;
  post) printf '%s\n' '{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"post-hook-evidence"}}' ;;
  child-stop)
    if [ -f "$3" ]; then printf '%s\n' '{}'
    else
      : > "$3"
      printf '%s\n' '{"decision":"block","reason":"child-stop-feedback-evidence"}'
    fi ;;
  *) printf '%s\n' '{}' ;;
esac
`), 0o600))
				events := map[hooks.Event][]hooks.MatcherGroup{}
				for _, event := range []struct {
					name    hooks.Event
					matcher string
					mode    string
				}{
					{hooks.SubagentStart, "hooked", "capture"},
					{hooks.PreToolUse, "ReadFile", "pre"},
					{hooks.PostToolUse, "ReadFile", "post"},
					{hooks.SubagentStop, "hooked", "child-stop"},
					{hooks.Stop, "", "capture"},
				} {
					capture := filepath.Join(dir, string(event.name)+".jsonl")
					captures[event.name] = capture
					events[event.name] = []hooks.MatcherGroup{{Matcher: event.matcher, Hooks: []hooks.HookDef{{
						Command: "/bin/sh", Args: []string{script, capture, event.mode, filepath.Join(dir, "blocked-once")},
					}}}}
				}
				testhome.WriteJSON(t, filepath.Join(dir, "settings.json"), map[string]any{"hooks": events})
				workspace := fspath.Canonicalize(rig.ws)
				require.NoError(t, hooks.SaveTrustedFingerprint(workspace, hooks.ProjectFingerprint(config.Now(workspace).HookLayers())))
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate the shared-hook check", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 2, parents.Load())
			require.EqualValues(t, 3, children.Load())
			tasks := ls.agent.Subagents()
			require.Len(t, tasks, 1)
			testwait.Within(t, 5*time.Second, "the asynchronous SubagentStart capture to finish", func() bool {
				data, err := os.ReadFile(captures[hooks.SubagentStart])
				return err == nil && json.Valid(data)
			})
			start := readDelegatedHookRecords(t, captures[hooks.SubagentStart])
			require.Len(t, start, 1)
			require.Equal(t, tasks[0].ID, start[0]["agent_id"])
			require.Equal(t, "hooked", start[0]["agent_type"])
			pre := readDelegatedHookRecords(t, captures[hooks.PreToolUse])
			post := readDelegatedHookRecords(t, captures[hooks.PostToolUse])
			require.Len(t, pre, 1)
			require.Len(t, post, 1)
			require.Equal(t, pre[0]["tool_use_id"], post[0]["tool_use_id"])
			require.NotEmpty(t, pre[0]["tool_use_id"])
			stops := readDelegatedHookRecords(t, captures[hooks.SubagentStop])
			require.Len(t, stops, 2)
			for _, stop := range stops {
				require.Equal(t, tasks[0].ID, stop["agent_id"])
				require.Equal(t, "hooked", stop["agent_type"])
			}
			require.Equal(t, "initial-child-answer", stops[0]["last_assistant_message"])
			require.Equal(t, false, stops[0]["stop_hook_active"])
			require.Equal(t, "final-child-answer", stops[1]["last_assistant_message"])
			require.Equal(t, true, stops[1]["stop_hook_active"])
			rootStops := readDelegatedHookRecords(t, captures[hooks.Stop])
			require.Len(t, rootStops, 1)
			require.Equal(t, "parent-hooked-done", rootStops[0]["last_assistant_message"])
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 100, input+output)
		})
	}
}

type mcpFixture struct {
	server *mcp.Server
	url    string
	calls  atomic.Int32
}

func newDelegatedMCPFixture(t *testing.T, name string) *mcpFixture {
	t.Helper()
	return newMCPFixture(t, name, mcp.Tool{Name: "inspect", Description: "Inspect delegated evidence"}, "X-Role-Auth", name+"-auth", func() *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: name + "-delegated-mcp-evidence"}}}
	})
}

func newMCPFixture(t *testing.T, name string, tool mcp.Tool, header, credential string, result func() *mcp.CallToolResult) *mcpFixture {
	t.Helper()
	fixture := &mcpFixture{server: mcp.NewServer(&mcp.Implementation{Name: name, Version: "1"}, nil)}
	tool.InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
	fixture.server.AddTool(&tool, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fixture.calls.Add(1)
		return result(), nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return fixture.server }, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(header) != credential {
			t.Errorf("%s MCP request omitted its configured authentication", name)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	fixture.url = server.URL
	return fixture
}

func (f *mcpFixture) sessions() int {
	count := 0
	for range f.server.Sessions() {
		count++
	}
	return count
}

func TestWorkflowDelegatedRoleKeepsSkillsAndMCPScopeAfterRestart(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			shared := newDelegatedMCPFixture(t, "shared")
			inline := newDelegatedMCPFixture(t, "inline")
			var parents, children atomic.Int32
			var taskID atomic.Value
			var resource string
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					assert.Contains(t, request.Body, "delegated-specialization-evidence")
					assert.Contains(t, request.Body, "preloaded-child-skill-evidence")
					assert.NotContains(t, request.Body, "hidden-role-skill-must-not-leak")
					assert.NotContains(t, request.Body, "private-parent-only-role")
					tools := []string{"ReadFile", "mcp__shared__inspect", "mcp__inline__inspect"}
					if backend == "claude" {
						for i := range tools {
							tools[i] = claudecode.ToolName(tools[i])
						}
					}
					assert.ElementsMatch(t, tools, requestToolNames(t, request.Body))
					if children.Add(1)%2 == 1 {
						return workflowReply{Tools: []workflowCall{
							{Name: "ReadFile", Arguments: fmt.Sprintf(`{"path":%q}`, resource)},
							{Name: "mcp__shared__inspect", Arguments: `{}`},
							{Name: "mcp__inline__inspect", Arguments: `{}`},
							{Name: "WriteFile", Arguments: `{"path":"role-must-not-write.txt","content":"refused"}`},
						}}
					}
					assert.Contains(t, request.Body, "preloaded-child-resource-evidence")
					assert.Contains(t, request.Body, "shared-delegated-mcp-evidence")
					assert.Contains(t, request.Body, "inline-delegated-mcp-evidence")
					return workflowReply{Text: "delegated-role-report"}
				}
				assert.NotContains(t, request.Body, "preloaded-child-skill-evidence")
				name := "mcp__inline__inspect"
				if backend == "claude" {
					name = claudecode.ToolName(name)
				}
				assert.NotContains(t, requestToolNames(t, request.Body), name)
				switch parents.Add(1) {
				case 1:
					return workflowReply{Tool: "Task", Arguments: `{"description":"Specialist check","prompt":"inspect the specialist evidence","subagent_type":"specialist","background":false}`}
				case 3:
					id, _ := taskID.Load().(string)
					return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"continue the same specialist work","background":false}`, id)}
				default:
					assert.Contains(t, request.Body, "delegated-role-report")
					return workflowReply{Text: "specialist work acknowledged"}
				}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				testhome.WriteJSON(t, filepath.Join(rig.home, ".config", "pw", "code.json"), map[string]any{"mcpServers": map[string]any{
					"shared": map[string]any{"type": "http", "url": shared.url, "headers": map[string]string{"X-Role-Auth": "shared-auth"}},
				}})
				request.AgentsJSON = fmt.Sprintf(`{"specialist":{"description":"Delegated specialist","prompt":"delegated-specialization-evidence","tools":["ReadFile","mcp__shared__inspect","mcp__inline__inspect"],"skills":["domain","hidden","missing"],"mcpServers":["shared",{"inline":{"type":"http","url":%q,"headers":{"X-Role-Auth":"inline-auth"}}}]}}`, inline.url)
				skills := filepath.Join(rig.home, ".agents", "skills")
				dir := writeSkill(t, skills, "domain", "preloaded-child-skill-evidence. Read reference.md for supporting evidence.")
				writeSkill(t, skills, "hidden", "---\ndisable-model-invocation: true\n---\nhidden-role-skill-must-not-leak")
				resource = filepath.Join(dir, "reference.md")
				require.NoError(t, os.WriteFile(resource, []byte("preloaded-child-resource-evidence"), 0o600))
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "private-parent-only-role: delegate the specialist check", nil))
			awaitTurnsSettled(t, ls)
			tasks := ls.agent.Subagents()
			require.Len(t, tasks, 1)
			taskID.Store(tasks[0].ID)
			require.EqualValues(t, 1, shared.calls.Load())
			require.EqualValues(t, 1, inline.calls.Load())
			require.Equal(t, 1, shared.sessions())
			require.Equal(t, 1, inline.sessions())
			require.False(t, ls.agent.hasTool("mcp__inline__inspect"))
			require.NoFileExists(t, filepath.Join(rig.ws, "role-must-not-write.txt"))
			runner.Close()
			ls = restartWorkflowSession(t, rig, ls.id)
			child := ls.agent.Subagent(tasks[0].ID)
			require.NotNil(t, child)
			require.False(t, child.hasTool("mcp__inline__inspect"))
			testwait.Within(t, 5*time.Second, "the old child's inline MCP connection to close", func() bool { return inline.sessions() == 0 })
			submitWorkflow(t, ls, "Resume the specialist after restart", &parents, 4)
			require.EqualValues(t, 4, children.Load())
			require.EqualValues(t, 2, shared.calls.Load())
			require.EqualValues(t, 2, inline.calls.Load())
			require.True(t, child.hasTool("mcp__inline__inspect"))
			require.False(t, ls.agent.hasTool("mcp__inline__inspect"))
			require.NoFileExists(t, filepath.Join(rig.ws, "role-must-not-write.txt"))
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 160, input+output)
			ls.agent.ClearSubagents(t.Context())
			testwait.Within(t, 5*time.Second, "clearing the child to close its inline MCP connection", func() bool { return inline.sessions() == 0 })
			require.Equal(t, 1, shared.sessions(), "child cleanup closed the shared root MCP connection")
		})
	}
}

func TestWorkflowSubtaskForkKeepsItsSnapshotAndGuardAfterRestart(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			var taskID atomic.Value
			started, release := make(chan struct{}), make(chan struct{})
			var released sync.Once
			releaseChild := func() { released.Do(func() { close(release) }) }
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					assert.Contains(t, request.Body, "You are a fork of the session's conversation")
					assert.Contains(t, request.Body, "prior-parent-private-context")
					assert.Contains(t, request.Body, "prior-parent-answer")
					assert.Contains(t, request.Body, "fork-read-evidence")
					assert.NotContains(t, request.Body, "later-parent-private-context")
					switch children.Add(1) {
					case 1:
						assert.Contains(t, request.Body, "fork-delegated-directive")
						close(started)
						select {
						case <-release:
						case <-request.Context.Done():
							return workflowReply{Text: "cancelled"}
						}
						return workflowReply{Tool: "Task", Arguments: `{"description":"Recursive fork","prompt":"must not launch","subagent_type":"fork","background":false}`}
					case 2:
						assert.Contains(t, request.Body, "a fork cannot spawn another fork")
						return workflowReply{Text: "fork-child-final-evidence"}
					case 3:
						assert.Contains(t, request.Body, "fork-child-final-evidence")
						assert.Contains(t, request.Body, "followup-fork-evidence")
						return workflowReply{Tool: "Task", Arguments: `{"description":"Revived recursive fork","prompt":"must still not launch","subagent_type":"fork","background":false}`}
					default:
						assert.Contains(t, request.Body, "a fork cannot spawn another fork")
						return workflowReply{Text: "fork-resumed-final-evidence"}
					}
				}
				switch parents.Add(1) {
				case 1:
					return workflowReply{Tools: []workflowCall{
						{Name: "Bash", Arguments: `{"command":"printf parent-action-once >> marker.txt"}`},
						{Name: "ReadFile", Arguments: `{"path":"evidence.txt"}`},
					}}
				case 2:
					assert.Contains(t, request.Body, "fork-read-evidence")
					return workflowReply{Text: "prior-parent-answer"}
				case 3:
					assert.Contains(t, request.Body, "later-parent-private-context")
					assert.NotContains(t, request.Body, "fork-child-final-evidence")
					return workflowReply{Text: "the parent continues independently"}
				case 4:
					assert.Equal(t, 1, strings.Count(request.Body, "fork-child-final-evidence"))
					return workflowReply{Text: "fork report acknowledged"}
				case 5:
					id, _ := taskID.Load().(string)
					return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"followup-fork-evidence","background":false}`, id)}
				default:
					assert.Contains(t, request.Body, "fork-resumed-final-evidence")
					return workflowReply{Text: "resumed fork acknowledged"}
				}
			}, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
				testhome.WriteJSON(t, filepath.Join(rig.home, ".config", "pw", "code.json"), map[string]any{"subagentDepth": 2})
				require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "evidence.txt"), []byte("fork-read-evidence"), 0o600))
			})
			t.Cleanup(releaseChild)
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "prior-parent-private-context", nil))
			awaitTurnsSettled(t, ls)
			out, err := runner.HandleSlashCommand(t.Context(), "subtask", "fork-delegated-directive")
			require.NoError(t, err)
			require.Contains(t, out, "forked into background subagent")
			var visible bool
			for _, command := range ls.agent.PaletteCommands() {
				visible = visible || command.Name == "subtask"
			}
			require.True(t, visible)
			testwait.Within(t, 10*time.Second, "the forked child to start", func() bool {
				select {
				case <-started:
					return true
				default:
					return false
				}
			})
			tasks := ls.agent.Subagents()
			require.Len(t, tasks, 1)
			taskID.Store(tasks[0].ID)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "later-parent-private-context", nil))
			awaitTurnsSettled(t, ls)
			releaseChild()
			testwait.Within(t, 15*time.Second, "the fork result to wake its parent", func() bool {
				return parents.Load() >= 4 && !ls.goalBusy() && !ls.agent.PendingSubagentWork()
			})
			runner.Close()
			ls = restartWorkflowSession(t, rig, ls.id)
			child := ls.agent.Subagent(tasks[0].ID)
			require.NotNil(t, child)
			require.True(t, child.isFork)
			submitWorkflow(t, ls, "Resume the fork after restarting", &parents, 6)
			require.EqualValues(t, 4, children.Load())
			require.Len(t, ls.agent.Subagents(), 1)
			marker, err := os.ReadFile(filepath.Join(rig.ws, "marker.txt"))
			require.NoError(t, err)
			require.Equal(t, "parent-action-once", string(marker))
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 200, input+output)
		})
	}
}
