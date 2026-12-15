package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeferredToolRequiresBoundaryAndJoinsAuthenticatedExecutionOnce(t *testing.T) {
	_, err := newPermissionHost(t.Context(), nil, Tool{Name: "Task", Deferred: true})
	require.ErrorContains(t, err, "requires a batch boundary")
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		tool := Tool{Name: "Task", Deferred: true, Execute: func(context.Context, ToolRequest) (ToolResult, error) {
			calls.Add(1)
			<-release
			return ToolResult{Text: "actual task result"}, nil
		}}
		host := &permissionHost{ctx: t.Context(), receipts: map[string]*toolReceipt{}}
		request := ToolRequest{Name: ToolName("Task"), ID: "task-call", Input: json.RawMessage(`{"prompt":"work"}`)}
		require.NoError(t, host.recordTool(request))
		for _, input := range []struct{ id, args string }{
			{"", `{"prompt":"work"}`},
			{"other-call", `{"prompt":"work"}`},
			{"task-call", `{"prompt":"different"}`},
		} {
			_, err := host.executeTool(tool, input.id, json.RawMessage(input.args))
			require.Error(t, err)
		}
		require.Zero(t, calls.Load())
		for range 8 {
			result, err := host.executeTool(tool, request.ID, request.Input)
			require.NoError(t, err)
			require.Equal(t, DeferredToolResult, result.Text)
		}
		joined := make(chan error, 1)
		boundary := BoundaryRequest{Event: "PostToolBatch", Calls: []ToolRequest{request}}
		go func() { joined <- host.joinDeferred(&boundary) }()
		synctest.Wait()
		require.EqualValues(t, 1, calls.Load())
		select {
		case err := <-joined:
			t.Fatalf("the batch boundary returned before the task completed: %v", err)
		default:
		}
		close(release)
		synctest.Wait()
		require.NoError(t, <-joined)
		require.True(t, boundary.Deferred)
		require.Equal(t, "actual task result", host.receipts[request.ID].result.Text)
	})
}

func TestDeferredToolFailureAndCancellationReachTheBatchBoundary(t *testing.T) {
	for _, scenario := range []string{"error", "panic", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				tool := Tool{Name: "Task", Deferred: true, Execute: func(ctx context.Context, _ ToolRequest) (ToolResult, error) {
					switch scenario {
					case "panic":
						panic("task failed")
					case "cancel":
						<-ctx.Done()
						return ToolResult{}, ctx.Err()
					default:
						return ToolResult{}, errors.New("task failed")
					}
				}}
				host := &permissionHost{ctx: ctx, receipts: map[string]*toolReceipt{}}
				request := ToolRequest{Name: ToolName("Task"), ID: "task-call", Input: json.RawMessage(`{}`)}
				require.NoError(t, host.recordTool(request))
				_, err := host.executeTool(tool, request.ID, request.Input)
				require.NoError(t, err)
				synctest.Wait()
				if scenario == "cancel" {
					cancel()
				}
				boundary := BoundaryRequest{Event: "PostToolBatch", Calls: []ToolRequest{request}}
				err = host.joinDeferred(&boundary)
				if scenario == "cancel" {
					require.ErrorIs(t, err, context.Canceled)
				} else {
					require.ErrorContains(t, err, "task failed")
				}
			})
		})
	}
}

func TestToolExecutionRequiresMatchingPermissionReceipt(t *testing.T) {
	var calls atomic.Int32
	tool := Tool{Name: "WriteFile", Parameters: map[string]any{"type": "object"}, Execute: func(_ context.Context, request ToolRequest) (ToolResult, error) {
		calls.Add(1)
		assert.Equal(t, "call-1", request.ID)
		return ToolResult{Text: "written"}, nil
	}}
	host, err := newPermissionHost(t.Context(), func(_ context.Context, request ToolRequest) (Decision, error) {
		return Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
	}, tool)
	require.NoError(t, err)
	defer host.close()
	t.Setenv("PW_CODE_CLAUDE_HOOK_URL", host.url+"/hook")
	t.Setenv("PW_CODE_CLAUDE_HOOK_TOKEN", host.token)
	require.NoError(t, ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"SessionStart"}`), io.Discard))
	_, err = host.executeTool(tool, "call-1", json.RawMessage(`{"path":"file","content":"original"}`))
	require.Error(t, err)
	require.Zero(t, calls.Load())
	require.NoError(t, ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"PreToolUse","tool_name":"mcp__pw__WriteFile","tool_use_id":"call-1","tool_input":{"path":"file","content":"original"}}`), io.Discard))
	for _, request := range []struct {
		name, id, args string
	}{
		{"WriteFile", "", `{"path":"file","content":"original"}`},
		{"WriteFile", "other-call", `{"path":"file","content":"original"}`},
		{"ReadFile", "call-1", `{"path":"file","content":"original"}`},
		{"WriteFile", "call-1", `{"path":"file","content":"changed"}`},
		{"WriteFile", "call-1", `{"path":"file"} {"content":"original"}`},
	} {
		_, err := host.executeTool(Tool{Name: request.name, Execute: tool.Execute}, request.id, json.RawMessage(request.args))
		require.Error(t, err)
	}
	require.Zero(t, calls.Load())
	var workers sync.WaitGroup
	results := make(chan struct {
		result ToolResult
		err    error
	}, 8)
	for range 8 {
		workers.Go(func() {
			result, err := host.executeTool(tool, "call-1", json.RawMessage(`{ "content": "original", "path": "file" }`))
			results <- struct {
				result ToolResult
				err    error
			}{result, err}
		})
	}
	workers.Wait()
	close(results)
	for execution := range results {
		require.NoError(t, execution.err)
		require.Equal(t, "written", execution.result.Text)
	}
	require.EqualValues(t, 1, calls.Load())
}

func TestToolReceiptRejectsIDReuseAndPreservesJSONNumbers(t *testing.T) {
	host, err := newPermissionHost(t.Context(), func(context.Context, ToolRequest) (Decision, error) { return Decision{Behavior: "allow"}, nil })
	require.NoError(t, err)
	defer host.close()
	request := ToolRequest{ID: "call", Name: ToolPrefix + "Number", Input: json.RawMessage(`{"value":9007199254740992}`)}
	require.NoError(t, host.recordTool(request))
	request.Input = json.RawMessage(`{"value":9007199254740993}`)
	require.Error(t, host.recordTool(request))
	request.Input = json.RawMessage(`{"value":9007199254740992}`)
	request.Name = ToolPrefix + "Other"
	require.Error(t, host.recordTool(request))
	request.ID = ""
	require.Error(t, host.recordTool(request))
}

func TestToolReceiptExecutesOriginalInputOnce(t *testing.T) {
	var calls atomic.Int32
	tool := Tool{Name: "Exact", Parameters: map[string]any{"type": "object"}, Execute: func(_ context.Context, request ToolRequest) (ToolResult, error) {
		calls.Add(1)
		require.Equal(t, `{"id":9007199254740993}`, string(request.Input))
		return ToolResult{Text: "exact input"}, nil
	}}
	host, err := newPermissionHost(t.Context(), func(context.Context, ToolRequest) (Decision, error) { return Decision{Behavior: "allow"}, nil }, tool)
	require.NoError(t, err)
	defer host.close()
	request := ToolRequest{Name: ToolName(tool.Name), ID: "exact", Input: json.RawMessage(`{"id":9007199254740992}`)}
	require.NoError(t, host.recordToolInput(request, json.RawMessage(`{"id":9007199254740993}`)))
	for range 2 {
		result, err := host.executeTool(tool, request.ID, request.Input)
		require.NoError(t, err)
		require.Equal(t, "exact input", result.Text)
	}
	require.EqualValues(t, 1, calls.Load())
	require.Error(t, host.recordToolInput(request, json.RawMessage(`{"id":9007199254740994}`)))
}

func TestToolCompletionStopsAtThePostToolHook(t *testing.T) {
	tool := Tool{Name: "EndTurn", Parameters: map[string]any{"type": "object"}, Execute: func(context.Context, ToolRequest) (ToolResult, error) {
		return ToolResult{Text: "done", EndTurn: true, EndReason: "The PW hook stopped this turn"}, nil
	}}
	host, err := newPermissionHost(t.Context(), func(context.Context, ToolRequest) (Decision, error) { return Decision{Behavior: "allow"}, nil }, tool)
	require.NoError(t, err)
	defer host.close()
	t.Setenv("PW_CODE_CLAUDE_HOOK_URL", host.url+"/hook")
	t.Setenv("PW_CODE_CLAUDE_HOOK_TOKEN", host.token)
	require.NoError(t, ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"SessionStart"}`), io.Discard))
	require.NoError(t, ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"PreToolUse","tool_name":"mcp__pw__EndTurn","tool_use_id":"stop","tool_input":{}}`), io.Discard))
	_, err = host.executeTool(tool, "stop", json.RawMessage(`{}`))
	require.NoError(t, err)
	for _, event := range []string{"PostToolUse", "PostToolUseFailure"} {
		var output bytes.Buffer
		input, err := json.Marshal(map[string]string{"hook_event_name": event, "tool_use_id": "stop"})
		require.NoError(t, err)
		require.NoError(t, ForwardHook(t.Context(), bytes.NewReader(input), &output))
		var result map[string]any
		require.NoError(t, json.Unmarshal(output.Bytes(), &result))
		require.Equal(t, false, result["continue"])
		require.Equal(t, "The PW hook stopped this turn", result["stopReason"])
	}
}

func TestBoundaryFailureCancelsTheRuntime(t *testing.T) {
	for _, scenario := range []string{"error", "panic"} {
		t.Run(scenario, func(t *testing.T) {
			host, err := newSessionPermissionHost(t.Context(), func(context.Context, ToolRequest) (Decision, error) { return Decision{Behavior: "allow"}, nil }, nil, func(context.Context, BoundaryRequest) (Decision, error) {
				if scenario == "panic" {
					panic("boundary failed")
				}
				return Decision{}, errors.New("boundary failed")
			}, nil)
			require.NoError(t, err)
			defer host.close()
			t.Setenv("PW_CODE_CLAUDE_HOOK_URL", host.url+"/hook")
			t.Setenv("PW_CODE_CLAUDE_HOOK_TOKEN", host.token)
			require.NoError(t, ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"SessionStart"}`), io.Discard))
			var response bytes.Buffer
			require.NoError(t, ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"PostToolBatch","tool_calls":[]}`), &response))
			require.Contains(t, response.String(), `"continue":false`)
			require.ErrorIs(t, host.ctx.Err(), context.Canceled)
			host.mu.Lock()
			failure := host.boundaryErr
			host.mu.Unlock()
			require.ErrorContains(t, failure, "boundary failed")
		})
	}
}

func TestPostToolHookForwardsALargeToolResponse(t *testing.T) {
	tool := Tool{Name: "Image", Parameters: map[string]any{"type": "object"}, Execute: func(context.Context, ToolRequest) (ToolResult, error) {
		return ToolResult{EndTurn: true, EndReason: "stopped"}, nil
	}}
	host, err := newPermissionHost(t.Context(), func(_ context.Context, request ToolRequest) (Decision, error) {
		return Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
	}, tool)
	require.NoError(t, err)
	defer host.close()
	t.Setenv("PW_CODE_CLAUDE_HOOK_URL", host.url+"/hook")
	t.Setenv("PW_CODE_CLAUDE_HOOK_TOKEN", host.token)
	require.NoError(t, ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"SessionStart"}`), io.Discard))
	require.NoError(t, ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"PreToolUse","tool_name":"mcp__pw__Image","tool_use_id":"image","tool_input":{}}`), io.Discard))
	_, err = host.executeTool(tool, "image", json.RawMessage(`{}`))
	require.NoError(t, err)
	input, err := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "tool_use_id": "image", "tool_response": strings.Repeat("a", 8<<20)})
	require.NoError(t, err)
	var output bytes.Buffer
	require.NoError(t, ForwardHook(t.Context(), bytes.NewReader(input), &output))
	var result map[string]any
	require.NoError(t, json.Unmarshal(output.Bytes(), &result))
	require.Equal(t, false, result["continue"])
}

func postHook(t *testing.T, host *permissionHost, token string, body []byte) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, host.url+"/hook", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil}}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, data
}

func TestHookHostAnswersEveryFailureWithAnErrorStatus(t *testing.T) {
	authorized := 0
	host, err := newSessionPermissionHost(t.Context(), func(_ context.Context, request ToolRequest) (Decision, error) {
		authorized++
		switch request.ID {
		case "unencodable":
			return Decision{Behavior: "allow", UpdatedInput: json.RawMessage(`{"command":`), Context: "mode changed"}, nil
		case "failed":
			return Decision{}, errors.New("approval failed")
		}
		return Decision{Behavior: "ask"}, nil
	}, nil, func(context.Context, BoundaryRequest) (Decision, error) { return Decision{}, nil }, nil)
	require.NoError(t, err)
	defer host.close()
	for _, event := range []string{"PreToolUse", "PostToolUse", "PostToolUseFailure", "PostToolBatch", "Stop"} {
		status, _ := postHook(t, host, host.token, []byte(`{"hook_event_name":"`+event+`","tool_name":"Bash","tool_use_id":"early","tool_input":{}}`))
		require.Equal(t, http.StatusConflict, status, "%s before SessionStart", event)
	}
	require.Zero(t, authorized)
	status, _ := postHook(t, host, host.token, []byte(`{"hook_event_name":"SessionStart"}`))
	require.Equal(t, http.StatusOK, status)
	for name, failure := range map[string]struct {
		token, body string
		status      int
	}{
		"wrong token":   {"wrong", `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"call","tool_input":{}}`, http.StatusUnauthorized},
		"malformed":     {host.token, `{"hook_event_name":"PreToolUse",`, http.StatusBadRequest},
		"unknown event": {host.token, `{"hook_event_name":"UserPromptSubmit","prompt":"hi"}`, http.StatusBadRequest},
		"unencodable":   {host.token, `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"unencodable","tool_input":{"command":"true"}}`, http.StatusInternalServerError},
	} {
		status, body := postHook(t, host, failure.token, []byte(failure.body))
		require.Equal(t, failure.status, status, "%s answered %s", name, body)
	}
	for _, id := range []string{"failed", "ask"} {
		status, body := postHook(t, host, host.token, []byte(`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_use_id":"`+id+`","tool_input":{}}`))
		require.Equal(t, http.StatusOK, status)
		var decision struct {
			Output struct {
				Decision string `json:"permissionDecision"`
			} `json:"hookSpecificOutput"`
		}
		require.NoError(t, json.Unmarshal(body, &decision))
		require.Equal(t, "deny", decision.Output.Decision, id)
	}
}

func TestHookHostTakesFullToolResponses(t *testing.T) {
	image := []map[string]any{{"type": "image", "source": map[string]string{"type": "base64", "media_type": "image/png", "data": strings.Repeat("A", 32<<20)}}}
	hook := func(event string, fields map[string]any) []byte {
		body := map[string]any{"hook_event_name": event, "session_id": "session", "transcript_path": "/transcript.jsonl", "cwd": "/workspace", "permission_mode": "default"}
		maps.Copy(body, fields)
		data, err := json.Marshal(body)
		require.NoError(t, err)
		return data
	}
	for _, event := range []string{"PostToolUse", "PostToolBatch"} {
		t.Run(event, func(t *testing.T) {
			tool := Tool{Name: "Image", Parameters: map[string]any{"type": "object"}, Execute: func(context.Context, ToolRequest) (ToolResult, error) {
				return ToolResult{EndTurn: true, EndReason: "stopped"}, nil
			}}
			var batch BoundaryRequest
			var boundary func(context.Context, BoundaryRequest) (Decision, error)
			if event == "PostToolBatch" {
				boundary = func(_ context.Context, request BoundaryRequest) (Decision, error) {
					batch = request
					return Decision{}, nil
				}
			}
			host, err := newSessionPermissionHost(t.Context(), func(_ context.Context, request ToolRequest) (Decision, error) {
				return Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
			}, nil, boundary, nil, tool)
			require.NoError(t, err)
			defer host.close()
			status, _ := postHook(t, host, host.token, hook("SessionStart", nil))
			require.Equal(t, http.StatusOK, status)
			status, _ = postHook(t, host, host.token, hook("PreToolUse", map[string]any{"tool_name": "mcp__pw__Image", "tool_use_id": "image", "tool_input": map[string]any{}}))
			require.Equal(t, http.StatusOK, status)
			_, err = host.executeTool(tool, "image", json.RawMessage(`{}`))
			require.NoError(t, err)
			call := map[string]any{"tool_name": "mcp__pw__Image", "tool_use_id": "image", "tool_input": map[string]any{}, "tool_response": image}
			body := hook(event, call)
			if event == "PostToolBatch" {
				body = hook(event, map[string]any{"tool_calls": []map[string]any{call}})
			}
			status, response := postHook(t, host, host.token, body)
			require.Equal(t, http.StatusOK, status, "%s", response)
			if event == "PostToolBatch" {
				require.Len(t, batch.Calls, 1)
				require.Equal(t, ToolRequest{Name: "mcp__pw__Image", ID: "image", Input: json.RawMessage(`{}`)}, batch.Calls[0])
				return
			}
			var result map[string]any
			require.NoError(t, json.Unmarshal(response, &result))
			require.Equal(t, false, result["continue"])
		})
	}
}

// Claude Code runs an MCP tool's calls alongside other read-only calls only when its readOnlyHint says so.
func TestReadOnlyToolsCarryTheReadOnlyHint(t *testing.T) {
	host, err := newPermissionHost(t.Context(), nil, Tool{Name: "ReadFile", ReadOnly: true}, Tool{Name: "Bash"})
	require.NoError(t, err)
	defer host.close()
	client := &http.Client{Transport: roundTripper(func(request *http.Request) (*http.Response, error) {
		request.Header.Set("Authorization", "Bearer "+host.token)
		return http.DefaultTransport.RoundTrip(request)
	})}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: host.url + "/mcp", HTTPClient: client, DisableStandaloneSSE: true}, nil)
	require.NoError(t, err)
	defer session.Close()

	readOnly := map[string]bool{}
	for tool, err := range session.Tools(t.Context(), nil) {
		require.NoError(t, err)
		readOnly[tool.Name] = tool.Annotations != nil && tool.Annotations.ReadOnlyHint
	}
	require.Equal(t, map[string]bool{"ReadFile": true, "Bash": false, "approve": false}, readOnly)
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }
