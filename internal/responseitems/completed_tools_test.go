package responseitems_test

import (
	"encoding/json"
	"testing"

	"github.com/openai/openai-go/v4/responses"
	"github.com/parallelworks/piko/internal/responseitems"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func decodeOutput(t *testing.T, raw string) []responses.ResponseOutputItemUnion {
	t.Helper()
	var output []responses.ResponseOutputItemUnion
	require.NoError(t, json.Unmarshal([]byte(raw), &output))
	return output
}

func TestCompletedToolCallsPreservesOrderAndCallIDs(t *testing.T) {
	output := decodeOutput(t, `[
		{"type":"function_call","id":"item_1","call_id":"call_b","name":"ReadFile","arguments":"{ \"path\": \"a.txt\" }"},
		{"type":"mcp_call","call_id":"ignored","name":"ReadFile","arguments":"{}"},
		{"type":"function_call","id":"item_2","call_id":"call_a","name":"ReadFile","arguments":{"path":"b.txt"}},
		{"type":"function_call","id":"item_3","call_id":"call_a","name":"ReadFile","arguments":"{"},
		{"type":"function_call","id":"item_4","call_id":"call_b","name":"ReadFile","arguments":""}
	]`)

	require.Equal(t, []parallelworks.ToolCall{
		{ID: new("call_b"), Type: new("function"), Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{ "path": "a.txt" }`}},
		{ID: new("call_a"), Type: new("function"), Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: "{"}},
		{ID: new("call_b"), Type: new("function"), Function: parallelworks.FunctionCall{Name: "ReadFile"}},
	}, responseitems.CompletedToolCalls(output))
}

func TestCompletedToolCallsAllowsMissingAndNullArguments(t *testing.T) {
	output := decodeOutput(t, `[
		{"type":"function_call","call_id":"call_a","name":"ReadFile"},
		{"type":"function_call","call_id":"call_b","name":"ReadFile","arguments":null}
	]`)

	require.Equal(t, []parallelworks.ToolCall{
		{ID: new("call_a"), Type: new("function"), Function: parallelworks.FunctionCall{Name: "ReadFile"}},
		{ID: new("call_b"), Type: new("function"), Function: parallelworks.FunctionCall{Name: "ReadFile"}},
	}, responseitems.CompletedToolCalls(output))
}

func TestCompletedToolCallsReturnsNilWithoutValidCalls(t *testing.T) {
	require.Nil(t, responseitems.CompletedToolCalls(nil))
	output := decodeOutput(t, `[
		{"type":"message","call_id":"ignored","name":"ReadFile"},
		{"type":"function_call","id":"item_1","name":"ReadFile","arguments":"{}"},
		{"type":"function_call","id":"item_2","call_id":"call_b","name":"","arguments":"{}"},
		{"type":"function_call","id":"item_3","call_id":"call_c","name":42,"arguments":"{}"}
	]`)
	// SDK fields alone cannot stand in for a parsed raw item.
	output = append(output, responses.ResponseOutputItemUnion{Type: "function_call", CallID: "call_d", Name: "ReadFile"})
	require.Nil(t, responseitems.CompletedToolCalls(output))
}
