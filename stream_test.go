package code

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func marshalMessages(t *testing.T, messages []parallelworks.ChatMessage) string {
	t.Helper()
	out, err := json.Marshal(toAgentChatMessages(messages))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(out)
}

func TestStartStreamEmptyBodyIsUnexpectedEOF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	defer srv.Close()

	result := collectStream(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""), nil, nil, nil)
	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
}

func TestStartStreamDoneWithoutChunksCompletes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	result := collectStream(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""), nil, nil, nil)
	require.NoError(t, result.Err)
}

func TestStartStreamDoneAfterChunksCompletes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"done"}}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	result := collectStream(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""), nil, nil, nil)
	require.NoError(t, result.Err)
	require.Equal(t, "done", result.Content)
}

func TestStartStreamFinishReasonAllowsCleanEOF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}` + "\n\n"))
	}))
	defer srv.Close()

	result := collectStream(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""), nil, nil, nil)
	require.NoError(t, result.Err)
	require.Equal(t, "done", result.Content)
}

func TestStartStreamPartialCleanEOFIsUnexpectedEOF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"partial"}}]}` + "\n\n"))
	}))
	defer srv.Close()

	result := collectStream(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""), nil, nil, nil)
	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
	require.Equal(t, "partial", result.Content)
}

func TestAgentChatRequestReasoningEffort(t *testing.T) {
	withEffort, err := json.Marshal(agentChatRequest{Model: "m", ReasoningEffort: "high"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(withEffort, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if raw["reasoning_effort"] != "high" {
		t.Errorf("reasoning_effort = %v, want high", raw["reasoning_effort"])
	}

	without, err := json.Marshal(agentChatRequest{Model: "m"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var rawWithout map[string]any
	if err := json.Unmarshal(without, &rawWithout); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := rawWithout["reasoning_effort"]; ok {
		t.Error("empty effort must omit reasoning_effort")
	}
}

func TestCollectStreamUsesCompletedToolCallArguments(t *testing.T) {
	idx := int64(0)
	callID := "call-1"
	callType := "function"
	ch := make(chan streamEvent, 3)
	ch <- streamEvent{ToolCallDeltas: []parallelworks.ToolCall{{
		Index: &idx, ID: &callID, Type: &callType,
		Function: parallelworks.FunctionCall{Name: "ReadFile"},
	}}}
	ch <- streamEvent{CompletedToolCalls: []parallelworks.ToolCall{{
		ID: &callID, Type: &callType,
		Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":"README.md"}`},
	}}}
	ch <- streamEvent{Done: true}
	close(ch)

	result := collectStream(ch, nil, nil, nil)
	require.Len(t, result.ToolCalls, 1)
	require.JSONEq(t, `{"path":"README.md"}`, result.ToolCalls[0].Function.Arguments)
}

func TestCollectStreamCapturesAppliedEffort(t *testing.T) {
	ch := make(chan streamEvent, 3)
	ch <- streamEvent{AppliedEffort: "high"}
	ch <- streamEvent{Content: "hi"}
	ch <- streamEvent{Done: true}
	close(ch)

	result := collectStream(ch, nil, nil, nil)
	if result.AppliedEffort != "high" {
		t.Errorf("AppliedEffort = %q, want high", result.AppliedEffort)
	}
	if result.Content != "hi" {
		t.Errorf("Content = %q, want hi", result.Content)
	}
}

func TestToAgentChatMessagesStringContent(t *testing.T) {
	got := marshalMessages(t, []parallelworks.ChatMessage{{Role: "user", Content: "hello"}})
	want := `[{"role":"user","content":"hello"}]`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestToAgentChatMessagesEmptyContentOmitted(t *testing.T) {
	got := marshalMessages(t, []parallelworks.ChatMessage{{Role: "assistant", Content: ""}})
	want := `[{"role":"assistant"}]`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestToAgentChatMessagesMultimodalContent(t *testing.T) {
	content := []contentPart{
		{Type: "text", Text: "what is this? [Image #1]"},
		{Type: "image_url", ImageURL: &imageURLPart{URL: "data:image/png;base64,aGk="}},
	}
	got := marshalMessages(t, []parallelworks.ChatMessage{{Role: "user", Content: content}})
	want := `[{"role":"user","content":[{"type":"text","text":"what is this? [Image #1]"},{"type":"image_url","image_url":{"url":"data:image/png;base64,aGk="}}]}]`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestToAgentChatMessagesReloadedArrayContent(t *testing.T) {
	// The shape a multimodal message has after a session JSONL round-trip.
	content := []any{
		map[string]any{"type": "text", "text": "hi"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,aGk="}},
	}
	got := marshalMessages(t, []parallelworks.ChatMessage{{Role: "user", Content: content}})
	want := `[{"role":"user","content":[{"text":"hi","type":"text"},{"image_url":{"url":"data:image/png;base64,aGk="},"type":"image_url"}]}]`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestToAgentChatMessagesUnknownContentDropped(t *testing.T) {
	got := marshalMessages(t, []parallelworks.ChatMessage{{Role: "user", Content: 42}})
	want := `[{"role":"user"}]`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestContentText(t *testing.T) {
	cases := []struct {
		name    string
		content any
		want    string
	}{
		{"string", "plain", "plain"},
		{"parts", []contentPart{
			{Type: "text", Text: "a"},
			{Type: "image_url", ImageURL: &imageURLPart{URL: "data:image/png;base64,x"}},
			{Type: "text", Text: "b"},
		}, "ab"},
		{"reloaded", []any{
			map[string]any{"type": "text", "text": "hello"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "u"}},
		}, "hello"},
		{"nil", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := contentText(tc.content); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStartStreamSeparatesReasoningFromContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"reasoning_content":"let me "}}]}` + "\n\n" +
			`data: {"choices":[{"delta":{"reasoning_content":"think"}}]}` + "\n\n" +
			`data: {"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	var chunks, thoughts []string
	result := collectStream(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""),
		func(s string) { chunks = append(chunks, s) },
		func(s string) { thoughts = append(thoughts, s) },
		nil)
	require.NoError(t, result.Err)
	require.Equal(t, "answer", result.Content)
	require.Equal(t, "let me think", result.Reasoning)
	require.Positive(t, result.ReasoningDuration)
	require.Equal(t, []string{"answer"}, chunks)
	require.Equal(t, []string{"let me ", "think"}, thoughts)
}

func TestToAgentChatMessagesEchoesReasoningContent(t *testing.T) {
	reasoning := "why"
	out := marshalMessages(t, []parallelworks.ChatMessage{
		{Role: "assistant", Content: "x", ReasoningContent: &reasoning},
		{Role: "assistant", Content: "y"},
	})
	require.Contains(t, out, `"reasoning_content":"why"`)
	require.Equal(t, 1, strings.Count(out, "reasoning_content"))
}

// A provider that numbers no calls still has each one told apart: by an id it gives, else by a name starting the next.
func TestCallsWithoutAnIndexAreToldApart(t *testing.T) {
	delta := func(id, name, args string) parallelworks.ToolCall {
		tc := parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: name, Arguments: args}}
		if id != "" {
			tc.ID = &id
		}
		return tc
	}
	for name, deltas := range map[string][]parallelworks.ToolCall{
		"by id": {
			delta("a", "ReadFile", `{"path":`), delta("", "", `"a.go"}`),
			delta("b", "ReadFile", `{"path":"b.go"}`),
		},
		"by name": {
			delta("", "ReadFile", `{"path":`), delta("", "", `"a.go"}`),
			delta("", "ReadFile", `{"path":"b.go"}`),
		},
	} {
		acc := newToolCallAccumulator()
		for _, d := range deltas {
			acc.Accumulate(d)
		}
		calls := acc.Complete()
		require.Len(t, calls, 2, name)
		require.JSONEq(t, `{"path":"a.go"}`, calls[0].Function.Arguments, name)
		require.JSONEq(t, `{"path":"b.go"}`, calls[1].Function.Arguments, name)
	}
}

// A call the provider gives no id gets one of pw's, the same mid-reply as when the reply ends, so it runs once and its
// result names it.
func TestACallWithoutAnIDGetsOneOfPws(t *testing.T) {
	first, second := int64(0), int64(1)
	var told []parallelworks.ToolCall
	ch := make(chan streamEvent, 2)
	ch <- streamEvent{ToolCallDeltas: []parallelworks.ToolCall{{Index: &first, Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{}`}}}}
	ch <- streamEvent{ToolCallDeltas: []parallelworks.ToolCall{{Index: &second, Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{}`}}}}
	close(ch)
	acc := newToolCallAccumulator()
	ready := newCallReadiness(acc, func(tc parallelworks.ToolCall) { told = append(told, tc) })
	for evt := range ch {
		for _, d := range evt.ToolCallDeltas {
			idx := acc.place(d)
			ready.starting(idx)
			acc.add(idx, d)
		}
		ready.tell()
	}
	calls := acc.Complete()
	require.Len(t, told, 1)
	require.Len(t, calls, 2)
	require.True(t, strings.HasPrefix(toolUseID(calls[0]), "call_"))
	require.Equal(t, toolUseID(told[0]), toolUseID(calls[0]), "the call that started isn't the one the reply ended with")
	require.NotEqual(t, toolUseID(calls[0]), toolUseID(calls[1]))
}
