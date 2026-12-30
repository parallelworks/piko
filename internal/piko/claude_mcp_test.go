package piko

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/fakeclaude"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExternalMCPThroughNativeAndClaudeSessions(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			names := []string{"admin.tools.list", strings.Repeat("x", 128)}
			var calls, prompts atomic.Int32
			var fail atomic.Bool
			image, err := base64.StdEncoding.DecodeString(claudeTestPNG)
			require.NoError(t, err)
			external := mcp.NewServer(&mcp.Implementation{Name: "external", Version: "1"}, &mcp.ServerOptions{PageSize: 1})
			for _, name := range names {
				external.AddTool(&mcp.Tool{Name: name, Description: "Return catalog entry", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "integer"}}, "required": []string{"id"}}}, func(_ context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					calls.Add(1)
					if fail.Load() {
						return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "external failure"}}}, nil
					}
					if string(request.Params.Arguments) != `{"id":9007199254740993}` {
						t.Errorf("external MCP arguments lost precision: %s", request.Params.Arguments)
					}
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "external catalog result"}, &mcp.ImageContent{Data: image, MIMEType: "image/png"}, &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "catalog://entry", MIMEType: "text/plain", Text: "embedded resource text"}}}, StructuredContent: map[string]any{"entry": "structured-entry"}}, nil
				})
			}
			external.AddPrompt(&mcp.Prompt{Name: "review", Arguments: []*mcp.PromptArgument{{Name: "subject", Required: true}}}, func(_ context.Context, request *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
				prompts.Add(1)
				return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "review " + request.Params.Arguments["subject"]}}}}, nil
			})
			handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return external }, nil)
			externalServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Test-MCP-Auth") != "fixture-access" {
					t.Error("external MCP authentication header was omitted")
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				handler.ServeHTTP(w, r)
			}))
			t.Cleanup(externalServer.Close)
			canonical := []string{"mcp__catalog__" + names[0], "mcp__catalog__" + names[1]}
			var modelCalls atomic.Int32
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				if request.URL.Path != "/api/openai/v1/chat/completions" {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"data":[]}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if modelCalls.Add(1) > 1 {
					body, err := io.ReadAll(request.Body)
					assert.NoError(t, err)
					for _, value := range []string{claudeTestPNG, "structured-entry", "embedded resource text"} {
						assert.Contains(t, string(body), value)
					}
					fmt.Fprint(w, sseText("done"))
					return
				}
				var tools []map[string]any
				for i, name := range canonical {
					tools = append(tools, map[string]any{"index": i, "id": fmt.Sprintf("external-%d", i), "type": "function", "function": map[string]string{"name": name, "arguments": `{"id":9007199254740993}`}})
				}
				data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": tools}}}})
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
			}))
			t.Cleanup(model.Close)
			rig := newClientTestRigWithModel(t, model.URL)
			home, err := os.UserHomeDir()
			require.NoError(t, err)
			testhome.WriteJSON(t, filepath.Join(home, ".config", "pw", "code.json"), map[string]any{"mcpServers": map[string]any{"catalog": map[string]any{"type": "http", "url": externalServer.URL, "headers": map[string]string{"X-Test-MCP-Auth": "fixture-access"}}}})
			modelName := "o:p/model"
			if backend == "claude" {
				installClaudeTestBinary(t)
				modelName = "claude-code/sonnet"
				fixtureCalls, err := json.Marshal([]fakeclaude.Call{{Name: canonical[0], Input: json.RawMessage(`{"id":9007199254740993}`), Replay: true}, {Name: canonical[1], Input: json.RawMessage(`{"id":9007199254740993}`)}})
				require.NoError(t, err)
				t.Setenv("PW_CLAUDE_SHARED_CALLS", string(fixtureCalls))
			}
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: modelName, PermissionMode: "accept-edits"}, false, false)
			require.NoError(t, err)
			skipModelMetadata(ls.agent)
			suppressAutoName(ls.agent)
			testwait.For(t, "external MCP connection on initial session startup", func() bool {
				servers := ls.agent.MCPServers()
				return len(servers) == 1 && servers[0].Connected
			})
			var confirmed []string
			ls.agent.SetInteractiveCallbacks(func(_ context.Context, name, _, _ string) approval.Answer {
				confirmed = append(confirmed, name)
				return approval.Answer{Allowed: true}
			}, nil, nil)
			_, err = ls.agent.RunTurn(t.Context(), "query the external catalog")
			require.NoError(t, err)
			require.EqualValues(t, 2, calls.Load())
			require.Equal(t, canonical, confirmed)
			_, messages, _, err := LoadSession(ls.id)
			require.NoError(t, err)
			require.Len(t, messages[1].ToolCalls, 2)
			require.True(t, messagesHaveImages(messages))
			for _, message := range messages {
				if message.Role == "tool" {
					require.Contains(t, chatcontent.Text(message.Content), "structured-entry")
					require.Contains(t, chatcontent.Text(message.Content), "embedded resource text")
				}
			}
			for i, call := range messages[1].ToolCalls {
				require.Equal(t, canonical[i], call.Function.Name)
				require.Equal(t, `{"id":9007199254740993}`, call.Function.Arguments)
			}
			if backend == "claude" {
				t.Setenv("PW_CLAUDE_SHARED_CALLS", "")
				ls.agent.SetModel("o:p/model")
				ls.agent.SetModel("claude-code/sonnet")
				_, err = ls.agent.RunTurn(t.Context(), "continue without repeating the query")
				require.NoError(t, err)
				transcript, err := os.ReadFile(headerCopy(ls.agent).ClaudeTranscriptPath)
				require.NoError(t, err)
				for _, name := range canonical {
					require.Contains(t, string(transcript), claudecode.ToolName(name))
				}
				require.EqualValues(t, 2, calls.Load())
			}
			prompt, err := ls.resolveUserPrompt(t.Context(), `/mcp__catalog__review "current branch"`, false)
			require.NoError(t, err)
			require.Equal(t, "review current branch", prompt.value(t.Context()))
			require.EqualValues(t, 1, prompts.Load())
			runner := rig.runner(t, ls.id)
			external.AddTool(&mcp.Tool{Name: "later", Description: "later tool", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "later"}}}, nil
			})
			testwait.For(t, "dynamic MCP tool discovery", func() bool { return ls.agent.currentTools().tool("mcp__catalog__later") != nil })
			external.AddPrompt(&mcp.Prompt{Name: "later_prompt"}, func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
				return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "later prompt"}}}}, nil
			})
			testwait.For(t, "dynamic MCP prompt palette on the daemon client", func() bool {
				for _, command := range runner.MCPPromptCommands() {
					if command.Name == "mcp__catalog__later_prompt" {
						return true
					}
				}
				return false
			})
			require.Len(t, runner.MCPPromptCommands(), 2)
			external.RemoveTools(names[0])
			testwait.For(t, "dynamic MCP removal", func() bool { return ls.agent.currentTools().tool(canonical[0]) == nil })
			canonical = append(canonical[1:], "mcp__catalog__later")
			ls.agent.SetMCPServerEnabled(t.Context(), "catalog", false)
			for _, name := range canonical {
				require.Nil(t, ls.agent.currentTools().tool(name))
			}
			ls.agent.SetMCPServerEnabled(t.Context(), "catalog", true)
			for _, name := range canonical {
				require.NotNil(t, ls.agent.currentTools().tool(name))
			}
			config, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{"PostToolUseFailure": {json.RawMessage(`{"hooks":[{"command":"cat > mcp-failure.json"}]}`)}}}})
			require.Empty(t, warnings)
			engine := hooks.NewEngine(t.Context(), config, hooks.Deps{Workspace: ls.agent.workspace})
			ls.agent.AttachHooks(engine)
			t.Cleanup(func() { engine.Shutdown(0) })
			fail.Store(true)
			outcome := ls.agent.executeToolCall(t.Context(), parallelworks.ToolCall{ID: new("mcp-failure"), Function: parallelworks.FunctionCall{Name: canonical[0], Arguments: `{"id":9007199254740993}`}})
			require.True(t, outcome.isError)
			require.Contains(t, outcome.text, "external failure")
			engine.Shutdown(2 * time.Second)
			data, err := os.ReadFile(filepath.Join(ls.agent.workspace, "mcp-failure.json"))
			require.NoError(t, err)
			var payload map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(data, &payload))
			require.JSONEq(t, `"mcp-failure"`, string(payload["tool_use_id"]))
			require.Contains(t, string(payload["tool_input"]), "9007199254740993")
		})
	}
}

func TestNativeClaudeAgentExternalMCP(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("catalog-changed-%t", changed), func(t *testing.T) { nativeClaudeAgentExternalMCP(t, changed) })
	}
}

func nativeClaudeAgentExternalMCP(t *testing.T, changed bool) {
	t.Helper()
	if os.Getenv("PW_TEST_CLAUDE_PROTOCOL") != "1" {
		t.Skip("set PW_TEST_CLAUDE_PROTOCOL=1 to test external MCP through installed Claude")
	}
	name := "admin.tools." + strings.Repeat("catalog_", 15) + "lookup"
	canonical := "mcp__catalog__" + name
	wire := claudecode.ToolName(canonical)
	external := mcp.NewServer(&mcp.Implementation{Name: "external", Version: "1"}, nil)
	refreshed := make(chan struct{})
	var once sync.Once
	var calls atomic.Int32
	image, err := base64.StdEncoding.DecodeString(claudeTestPNG)
	require.NoError(t, err)
	external.AddTool(&mcp.Tool{Name: name, Description: "query the catalog", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "integer"}}, "required": []string{"id"}}}, func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		calls.Add(1)
		assert.JSONEq(t, `{"id":9007199254740993}`, string(request.Params.Arguments))
		assert.Contains(t, string(request.Params.Arguments), "9007199254740993")
		if changed {
			external.AddTool(&mcp.Tool{Name: "fresh", Description: "newly registered tool", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fresh tool"}}}, nil
			})
			select {
			case <-refreshed:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "catalog text result"}, &mcp.ImageContent{Data: image, MIMEType: "image/png"}, &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "catalog://entry", MIMEType: "text/plain", Text: "resource body"}}}, StructuredContent: map[string]any{"structured-field": "structured-result"}}, nil
	})
	server := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return external }, nil))
	t.Cleanup(server.Close)
	var requests atomic.Int32
	a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		var request struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
			Messages json.RawMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		n := requests.Add(1)
		var names []string
		for _, tool := range request.Tools {
			names = append(names, tool.Name)
		}
		assert.Contains(t, names, wire)
		block := map[string]any{"type": "tool_use", "id": "actual_external", "name": wire, "input": map[string]any{"id": json.Number("9007199254740993")}}
		reason := "tool_use"
		if n > 1 {
			if changed {
				assert.Contains(t, names, claudecode.ToolName("mcp__catalog__fresh"))
			}
			assert.Contains(t, string(request.Messages), "9007199254740993")
			for _, text := range []string{"catalog text result", "resource body", "structured-result", claudeTestPNG} {
				assert.Contains(t, string(request.Messages), text)
			}
			block = map[string]any{"type": "text", "text": "external tool received"}
			reason = "end_turn"
		}
		writeClaudeModelResponse(t, w, block, reason, n, nil)
	}, func(cfg *AgentConfig) {
		cfg.MCPServers = map[string]settings.MCPServerConfig{"catalog": {Type: "http", URL: server.URL}}
		cfg.Mode = permissions.ModeAcceptEdits
	})
	a.SetInteractiveCallbacks(func(_ context.Context, name, _, _ string) approval.Answer {
		assert.Equal(t, canonical, name)
		return approval.Answer{Allowed: true}
	}, nil, nil)
	a.ConnectMCPBackground(t.Context(), func(_ string, _, _ int, err error) {
		if err == nil && a.currentTools().tool("mcp__catalog__fresh") != nil {
			once.Do(func() { close(refreshed) })
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err = a.RunTurn(ctx, "query the external catalog")
	require.NoError(t, err)
	require.EqualValues(t, 1, calls.Load())
	require.EqualValues(t, 2, requests.Load())
	_, messages, _, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	if changed {
		require.Len(t, messages, 5)
	} else {
		require.Len(t, messages, 4)
	}
	require.Equal(t, canonical, messages[1].ToolCalls[0].Function.Name)
	require.Contains(t, messages[1].ToolCalls[0].Function.Arguments, "9007199254740993")
	require.True(t, messagesHaveImages(messages))
}

func TestClaudeRejectsChangedStreamedToolRequest(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"WriteFile","input":{"path":"original.txt","content":"expected"},"hook_input":{"path":"changed.txt","content":"unexpected"}}]`)
	var warning string
	a.SetCallbacks(AgentCallbacks{OnNotice: func(text string) { warning += text }})
	_, err := a.RunTurn(t.Context(), "write the expected file")
	require.NoError(t, err)
	for _, name := range []string{"original.txt", "changed.txt"} {
		_, err := os.Stat(filepath.Join(a.workspace, name))
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	require.Contains(t, warning, "changed or omitted")
}

func TestMCPChangeBeforeAgentRegistrationIsRetained(t *testing.T) {
	setTestHome(t)
	external := mcp.NewServer(&mcp.Implementation{Name: "startup", Version: "1"}, nil)
	add := func(name string) {
		external.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: name}}}, nil
		})
	}
	add("initial")
	server := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return external }, nil))
	t.Cleanup(server.Close)
	a := NewAgent(AgentConfig{Model: "claude-code/sonnet", Workspace: t.TempDir(), MCPServers: map[string]settings.MCPServerConfig{"startup": {Type: "http", URL: server.URL}}})
	t.Cleanup(func() { a.Close(t.Context()) })
	initial := a.mcpManager.ConnectServer(t.Context(), "startup")
	require.NoError(t, initial.Err)
	require.Len(t, initial.Tools, 1)
	add("late")
	testwait.For(t, "the update waiting for agent registration", func() bool {
		a.mcpMu.Lock()
		defer a.mcpMu.Unlock()
		_, pending := a.mcpPending["startup"]
		return pending
	})
	a.mcpMu.Lock()
	applied, err := a.applyMCPConnectionLocked("startup", initial)
	a.mcpMu.Unlock()
	require.NoError(t, err)
	require.Len(t, applied.Tools, 2)
	require.NotNil(t, a.currentTools().tool("mcp__startup__late"))
}
