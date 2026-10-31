package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
			})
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

func TestHostTypesExternalSchemasAsObjects(t *testing.T) {
	host, err := newPermissionHost(t.Context(), func(_ context.Context, request ToolRequest) (Decision, error) {
		return Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
	}, Tool{Name: "Untyped", Parameters: map[string]any{"properties": map[string]any{}}}, Tool{Name: "Missing"}, Tool{Name: "Array", Parameters: map[string]any{"type": "array"}}, Tool{Name: "Valid", Parameters: map[string]any{"type": "object"}})
	require.NoError(t, err)
	defer host.close()
	t.Setenv("PW_CODE_CLAUDE_HOOK_URL", host.url+"/hook")
	t.Setenv("PW_CODE_CLAUDE_HOOK_TOKEN", host.token)
	require.NoError(t, ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"SessionStart"}`), io.Discard))
	for name, recorded := range map[string]bool{"Untyped": true, "Missing": true, "Array": false, "Valid": true} {
		input := `{"hook_event_name":"PreToolUse","tool_name":"mcp__pw__` + name + `","tool_use_id":"` + name + `","tool_input":{}}`
		require.NoError(t, ForwardHook(t.Context(), strings.NewReader(input), io.Discard))
		host.mu.Lock()
		_, ok := host.receipts[name]
		host.mu.Unlock()
		require.Equal(t, recorded, ok, name)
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
