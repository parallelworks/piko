package inference

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/chatcontent"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func marshalRoundTrip(t *testing.T, v any) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	return raw
}

// requestJSON marshals the typed request the way the transport sends it and
// returns the decoded body, so tests assert on the actual wire shape.
func requestJSON(t *testing.T, messages []parallelworks.ChatMessage, tools []parallelworks.Tool) map[string]any {
	t.Helper()
	body, err := marshalResponsesRequest(buildResponsesRequest("owner:prov/gpt-5", messages, tools, "", false))
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(body, &raw))
	return raw
}

func inputItems(t *testing.T, raw map[string]any) []any {
	t.Helper()
	items, ok := raw["input"].([]any)
	require.True(t, ok, "request must carry an input item list")
	return items
}

func TestBuildResponsesRequest_ReasoningEffort(t *testing.T) {
	messages := []parallelworks.ChatMessage{{Role: "user", Content: "hi"}}

	body, err := marshalResponsesRequest(buildResponsesRequest("owner:prov/gpt-5", messages, nil, "xhigh", false))
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(body, &raw))
	assert.Equal(t, map[string]any{"effort": "xhigh"}, raw["reasoning"])

	unset := requestJSON(t, messages, nil)
	assert.NotContains(t, unset, "reasoning", "no effort must leave the provider default")
}

func TestBuildResponsesRequest_ReasoningSummary(t *testing.T) {
	messages := []parallelworks.ChatMessage{{Role: "user", Content: "hi"}}

	reasoning := func(effort string, summary bool) any {
		body, err := marshalResponsesRequest(buildResponsesRequest("owner:prov/gpt-5", messages, nil, effort, summary))
		require.NoError(t, err)
		var raw map[string]any
		require.NoError(t, json.Unmarshal(body, &raw))
		return raw["reasoning"]
	}
	assert.Equal(t, map[string]any{"summary": "auto"}, reasoning("", true))
	assert.Equal(t, map[string]any{"effort": "high", "summary": "auto"}, reasoning("high", true))
	assert.Nil(t, reasoning("", false))
}

func TestBuildResponsesRequest_SystemToInstructions(t *testing.T) {
	raw := requestJSON(t, []parallelworks.ChatMessage{
		{Role: "system", Content: "You are piko."},
		{Role: "user", Content: "hello"},
	}, nil)

	assert.Equal(t, "You are piko.", raw["instructions"])
	assert.Equal(t, false, raw["store"])
	assert.Equal(t, true, raw["stream"])
	assert.Equal(t, []any{"reasoning.encrypted_content"}, raw["include"])

	items := inputItems(t, raw)
	require.Len(t, items, 1)
	msg := items[0].(map[string]any)
	assert.Equal(t, "user", msg["role"])
	assert.Equal(t, "hello", msg["content"])
}

func TestBuildResponsesRequest_AssistantToolCallsAndResult(t *testing.T) {
	callID := "call_1"
	callType := "function"
	raw := requestJSON(t, []parallelworks.ChatMessage{
		{Role: "user", Content: "read the file"},
		{Role: "assistant", Content: "", ToolCalls: []parallelworks.ToolCall{{
			ID:       &callID,
			Type:     &callType,
			Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":"a.txt"}`},
		}}},
		{Role: "tool", ToolCallID: &callID, Content: "file contents"},
	}, nil)

	items := inputItems(t, raw)
	require.Len(t, items, 3)

	fc := items[1].(map[string]any)
	assert.Equal(t, "function_call", fc["type"])
	assert.Equal(t, "call_1", fc["call_id"])
	assert.Equal(t, "ReadFile", fc["name"])
	assert.JSONEq(t, `{"path":"a.txt"}`, fc["arguments"].(string))

	out := items[2].(map[string]any)
	assert.Equal(t, "function_call_output", out["type"])
	assert.Equal(t, "call_1", out["call_id"])
	assert.Equal(t, "file contents", out["output"])
}

func TestBuildResponsesRequest_MultimodalToolResult(t *testing.T) {
	callID := "call_img"
	raw := requestJSON(t, []parallelworks.ChatMessage{
		{Role: "tool", ToolCallID: &callID, Content: []chatcontent.Part{
			{Type: "text", Text: "Read image file"},
			{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: "data:image/png;base64,abc"}},
		}},
	}, nil)

	items := inputItems(t, raw)
	require.Len(t, items, 1)
	out := items[0].(map[string]any)
	assert.Equal(t, "function_call_output", out["type"])

	parts, ok := out["output"].([]any)
	require.True(t, ok, "image-bearing tool results must be sent as content parts")
	require.Len(t, parts, 2)
	text := parts[0].(map[string]any)
	assert.Equal(t, "input_text", text["type"])
	assert.Equal(t, "Read image file", text["text"])
	img := parts[1].(map[string]any)
	assert.Equal(t, "input_image", img["type"])
	assert.Equal(t, "data:image/png;base64,abc", img["image_url"])
}

func TestBuildResponsesRequest_ReloadedMultimodalContent(t *testing.T) {
	// Session JSONL reload turns []chatcontent.Part into []any of maps.
	raw := requestJSON(t, []parallelworks.ChatMessage{
		{Role: "user", Content: []any{
			map[string]any{"type": "text", "text": "look at this"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,xyz"}},
		}},
	}, nil)

	items := inputItems(t, raw)
	require.Len(t, items, 1)
	msg := items[0].(map[string]any)
	parts, ok := msg["content"].([]any)
	require.True(t, ok)
	require.Len(t, parts, 2)
	assert.Equal(t, "input_text", parts[0].(map[string]any)["type"])
	assert.Equal(t, "input_image", parts[1].(map[string]any)["type"])
}

func TestBuildResponsesRequest_ToolsReshaped(t *testing.T) {
	desc := "Reads a file"
	raw := requestJSON(t, []parallelworks.ChatMessage{
		{Role: "user", Content: "hi"},
	}, []parallelworks.Tool{{
		Type: "function",
		Function: parallelworks.Function{
			Name:        "ReadFile",
			Description: &desc,
			Parameters:  map[string]any{"type": "object"},
		},
	}})

	tools, ok := raw["tools"].([]any)
	require.True(t, ok)
	require.Len(t, tools, 1)
	tool := tools[0].(map[string]any)
	assert.Equal(t, "function", tool["type"])
	assert.Equal(t, "ReadFile", tool["name"])
	assert.Equal(t, "Reads a file", tool["description"])
	assert.Equal(t, false, tool["strict"])
	assert.Equal(t, "auto", raw["tool_choice"])
}

func TestBuildResponsesRequest_MidConversationSystemStaysPositional(t *testing.T) {
	raw := requestJSON(t, []parallelworks.ChatMessage{
		{Role: "system", Content: "Leading."},
		{Role: "user", Content: "hi"},
		{Role: "system", Content: "Mid-stream directive."},
	}, nil)

	assert.Equal(t, "Leading.", raw["instructions"])
	items := inputItems(t, raw)
	require.Len(t, items, 2)
	mid := items[1].(map[string]any)
	assert.Equal(t, "system", mid["role"])
}

func TestBuildResponsesRequest_ReplaysResponsesOutput(t *testing.T) {
	callID := "call_1"
	raw := requestJSON(t, []parallelworks.ChatMessage{
		{Role: "user", Content: "do the thing"},
		{
			Role:    "assistant",
			Content: "",
			ToolCalls: []parallelworks.ToolCall{{
				ID:       &callID,
				Function: parallelworks.FunctionCall{Name: "Bash", Arguments: "{}"},
			}},
			ResponsesOutput: []any{
				map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}, "encrypted_content": "opaque-blob"},
				map[string]any{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "Bash", "arguments": "{}"},
			},
		},
		{Role: "tool", ToolCallID: &callID, Content: "done"},
	}, nil)

	items := inputItems(t, raw)
	require.Len(t, items, 4, "replayed items must replace the synthesized assistant turn")

	reasoning := items[1].(map[string]any)
	assert.Equal(t, "reasoning", reasoning["type"])
	assert.Equal(t, "rs_1", reasoning["id"])
	assert.Equal(t, "opaque-blob", reasoning["encrypted_content"], "encrypted reasoning must survive replay byte-exact")

	fc := items[2].(map[string]any)
	assert.Equal(t, "function_call", fc["type"])
	assert.Equal(t, "call_1", fc["call_id"])

	out := items[3].(map[string]any)
	assert.Equal(t, "function_call_output", out["type"])
}

func TestBuildResponsesRequest_ReplaysAssistantMessageContent(t *testing.T) {
	raw := requestJSON(t, []parallelworks.ChatMessage{
		{Role: "user", Content: "describe this"},
		{
			Role:    "assistant",
			Content: "a red square",
			ResponsesOutput: []any{
				map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}, "encrypted_content": "opaque-blob"},
				map[string]any{
					"type":   "message",
					"id":     "msg_1",
					"role":   "assistant",
					"status": "completed",
					"phase":  "final_answer",
					"content": []any{
						map[string]any{"type": "output_text", "text": "a red square", "annotations": []any{}},
					},
				},
			},
		},
		{Role: "user", Content: "and now?"},
	}, nil)

	items := inputItems(t, raw)
	require.Len(t, items, 4)

	msg := items[2].(map[string]any)
	assert.Equal(t, "message", msg["type"])
	assert.Equal(t, "msg_1", msg["id"])
	assert.Equal(t, "completed", msg["status"])
	assert.Equal(t, "final_answer", msg["phase"], "codex models degrade when phase is dropped from replayed messages")
	content, ok := msg["content"].([]any)
	require.True(t, ok, "replayed assistant message must carry its content: %v", msg)
	require.Len(t, content, 1)
	part := content[0].(map[string]any)
	assert.Equal(t, "output_text", part["type"])
	assert.Equal(t, "a red square", part["text"])
}

func collectSSE(t *testing.T, sse string) Result {
	t.Helper()
	ch := make(chan Event, 64)
	go func() {
		defer close(ch)
		readResponsesStream(strings.NewReader(sse), ch)
	}()
	return Collect(ch, nil, nil, nil)
}

func TestReadResponsesStream_TextAndUsage(t *testing.T) {
	result := collectSSE(t, strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`,
		``,
		`data: {"type":"response.output_text.delta","output_index":0,"delta":"Hello"}`,
		``,
		`data: {"type":"response.output_text.delta","output_index":0,"delta":" world"}`,
		``,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":7},"output_tokens":4,"output_tokens_details":{"reasoning_tokens":2},"total_tokens":14}}}`,
		``,
	}, "\n"))

	require.NoError(t, result.Err)
	assert.Equal(t, "Hello world", result.Content)
	require.NotNil(t, result.Usage)
	assert.Equal(t, int64(10), result.Usage.PromptTokens)
	assert.Equal(t, int64(4), result.Usage.CompletionTokens)
	require.NotNil(t, result.Usage.PromptTokensDetails)
	assert.Equal(t, int64(7), result.Usage.PromptTokensDetails.CachedTokens)
	assert.Equal(t, int64(2), result.ReasoningTokens)
}

func TestReadResponsesStream_ToolCallAccumulation(t *testing.T) {
	result := collectSSE(t, strings.Join([]string{
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"item_1","call_id":"call_a","name":"ReadFile","arguments":""}}`,
		``,
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"item_1","delta":"{\"path\":"}`,
		``,
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"item_1","delta":"\"a.txt\"}"}`,
		``,
		`data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"item_2","call_id":"call_b","name":"Bash","arguments":""}}`,
		``,
		`data: {"type":"response.function_call_arguments.delta","output_index":1,"item_id":"item_2","delta":"{}"}`,
		``,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":5,"output_tokens":3,"total_tokens":8}}}`,
		``,
	}, "\n"))

	require.NoError(t, result.Err)
	require.Len(t, result.ToolCalls, 2)
	first := result.ToolCalls[0]
	require.NotNil(t, first.ID)
	assert.Equal(t, "call_a", *first.ID)
	assert.Equal(t, "ReadFile", first.Function.Name)
	assert.JSONEq(t, `{"path":"a.txt"}`, first.Function.Arguments)
	second := result.ToolCalls[1]
	require.NotNil(t, second.ID)
	assert.Equal(t, "call_b", *second.ID)
	assert.Equal(t, "{}", second.Function.Arguments)
}

func TestReadResponsesStream_CompletedOutputRepairsMissingArgumentDeltas(t *testing.T) {
	result := collectSSE(t, strings.Join([]string{
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"item_1","call_id":"call_a","name":"ReadFile","arguments":""}}`,
		``,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"function_call","id":"item_1","call_id":"call_a","name":"ReadFile","arguments":"{\"path\":\"README.md\"}"}]}}`,
		``,
	}, "\n"))

	require.NoError(t, result.Err)
	require.Len(t, result.ToolCalls, 1)
	assert.JSONEq(t, `{"path":"README.md"}`, result.ToolCalls[0].Function.Arguments)
}

func TestReadResponsesStream_CapturesOutputItemsForReplay(t *testing.T) {
	result := collectSSE(t, strings.Join([]string{
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"blob"},{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hi","annotations":[]}]},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"Bash","arguments":"{}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
		``,
	}, "\n"))

	require.NoError(t, result.Err)
	require.Len(t, result.ResponsesOutput, 3)
	first := marshalRoundTrip(t, result.ResponsesOutput[0])
	assert.Equal(t, "reasoning", first["type"])
	assert.Equal(t, "blob", first["encrypted_content"], "captured items must be byte-exact")
	second := marshalRoundTrip(t, result.ResponsesOutput[1])
	assert.Equal(t, "message", second["type"])
	third := marshalRoundTrip(t, result.ResponsesOutput[2])
	assert.Equal(t, "function_call", third["type"])
}

func TestReadResponsesStream_TruncatedBeforeTerminalEvent(t *testing.T) {
	result := collectSSE(t, strings.Join([]string{
		`data: {"type":"response.output_text.delta","output_index":0,"delta":"partial"}`,
		``,
	}, "\n"))

	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
	assert.Equal(t, "partial", result.Content)
}

func TestReadResponsesStream_ReadError(t *testing.T) {
	ch := make(chan Event, 2)
	go func() {
		defer close(ch)
		readResponsesStream(errorReader{err: io.ErrUnexpectedEOF}, ch)
	}()
	result := Collect(ch, nil, nil, nil)

	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
}

type errorReader struct {
	err error
}

func (r errorReader) Read([]byte) (int, error) {
	return 0, r.err
}

func TestReadResponsesStream_TerminalEventCompletes(t *testing.T) {
	result := collectSSE(t, strings.Join([]string{
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`,
		``,
	}, "\n"))

	require.NoError(t, result.Err)
	assert.NotErrorIs(t, result.Err, io.ErrUnexpectedEOF)
}

func TestReadResponsesStream_FailedSurfacesError(t *testing.T) {
	result := collectSSE(t, strings.Join([]string{
		`data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"server_error","message":"upstream exploded"}}}`,
		``,
	}, "\n"))

	require.Error(t, result.Err)
	assert.Contains(t, result.Err.Error(), "upstream exploded")
}

func TestReadResponsesStream_NestedErrorSurfacesDetails(t *testing.T) {
	result := collectSSE(t, strings.Join([]string{
		`data: {"type":"error","error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"Your input exceeds the context window of this model.","param":"input"}}`,
		``,
	}, "\n"))

	var streamErr *ResponseError
	require.ErrorAs(t, result.Err, &streamErr)
	assert.Equal(t, "context_length_exceeded", streamErr.Code)
	assert.Equal(t, "Your input exceeds the context window of this model.", streamErr.Message)
}

func TestReadResponsesStream_HousekeepingEventsIgnored(t *testing.T) {
	result := collectSSE(t, strings.Join([]string{
		`data: {"type":"response.in_progress","response":{"id":"resp_1","status":"in_progress"}}`,
		``,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1"}}`,
		``,
		`data: {"type":"response.output_text.done","output_index":0,"text":"Hello"}`,
		``,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`,
		``,
	}, "\n"))

	require.NoError(t, result.Err)
	assert.Empty(t, result.Content, "done/housekeeping events must not double-count content")
	assert.Nil(t, result.Usage)
}

func TestReadResponsesStream_ReasoningDeltas(t *testing.T) {
	result := collectSSE(t, strings.Join([]string{
		`data: {"type":"response.reasoning_summary_part.added","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""}}`,
		``,
		`data: {"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"First"}`,
		``,
		`data: {"type":"response.reasoning_summary_part.added","output_index":0,"summary_index":1,"part":{"type":"summary_text","text":""}}`,
		``,
		`data: {"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":1,"delta":"Second"}`,
		``,
		`data: {"type":"response.reasoning_text.delta","output_index":0,"content_index":0,"delta":" raw"}`,
		``,
		`data: {"type":"response.output_text.delta","output_index":1,"delta":"Hello"}`,
		``,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`,
		``,
	}, "\n"))

	require.NoError(t, result.Err)
	assert.Equal(t, "First\n\nSecond raw", result.Reasoning)
	assert.Equal(t, "Hello", result.Content)
}

func TestReadResponsesStream_ReasoningItemStartsThinking(t *testing.T) {
	ch := make(chan Event, 64)
	go func() {
		defer close(ch)
		readResponsesStream(strings.NewReader(strings.Join([]string{
			`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}`,
			``,
			`data: {"type":"response.output_text.delta","output_index":1,"delta":"Hello"}`,
			``,
			`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`,
			``,
		}, "\n")), ch)
	}()
	var thoughts []string
	result := Collect(ch, nil, func(s string) { thoughts = append(thoughts, s) }, nil)

	require.NoError(t, result.Err)
	assert.True(t, result.Thinking)
	assert.Empty(t, result.Reasoning)
	assert.Equal(t, []string{""}, thoughts, "the item start must open the thinking block before any summary text")
	assert.Equal(t, "Hello", result.Content)
}

func TestReadResponsesStreamTellsADoneCall(t *testing.T) {
	ch := make(chan Event, 8)
	go func() {
		defer close(ch)
		readResponsesStream(strings.NewReader(`data: {"type":"response.output_item.done","output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"c1","name":"ReadFile","arguments":"{\"path\":\"a.go\"}"}}`+"\n\n"), ch)
	}()
	var done []parallelworks.ToolCall
	for evt := range ch {
		done = append(done, evt.DoneToolCalls...)
	}
	require.Len(t, done, 1)
	require.Equal(t, "c1", *done[0].ID)
	require.Equal(t, int64(2), *done[0].Index)
	require.JSONEq(t, `{"path":"a.go"}`, done[0].Function.Arguments)
}
