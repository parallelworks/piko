package inference

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/chatcontent"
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

	result := Collect(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""), nil, nil, nil)
	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
}

func TestStartStreamDoneWithoutChunksCompletes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	result := Collect(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""), nil, nil, nil)
	require.NoError(t, result.Err)
}

func TestStartStreamDoneAfterChunksCompletes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"done"}}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	result := Collect(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""), nil, nil, nil)
	require.NoError(t, result.Err)
	require.Equal(t, "done", result.Content)
}

func TestStartStreamFinishReasonAllowsCleanEOF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}` + "\n\n"))
	}))
	defer srv.Close()

	result := Collect(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""), nil, nil, nil)
	require.NoError(t, result.Err)
	require.Equal(t, "done", result.Content)
}

func TestStartStreamPartialCleanEOFIsUnexpectedEOF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"partial"}}]}` + "\n\n"))
	}))
	defer srv.Close()

	result := Collect(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""), nil, nil, nil)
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
	ch := make(chan Event, 3)
	ch <- Event{ToolCallDeltas: []parallelworks.ToolCall{{
		Index: &idx, ID: &callID, Type: &callType,
		Function: parallelworks.FunctionCall{Name: "ReadFile"},
	}}}
	ch <- Event{CompletedToolCalls: []parallelworks.ToolCall{{
		ID: &callID, Type: &callType,
		Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":"README.md"}`},
	}}}
	ch <- Event{Done: true}
	close(ch)

	result := Collect(ch, nil, nil, nil)
	require.Len(t, result.ToolCalls, 1)
	require.JSONEq(t, `{"path":"README.md"}`, result.ToolCalls[0].Function.Arguments)
}

func TestCollectStreamCapturesAppliedEffort(t *testing.T) {
	ch := make(chan Event, 3)
	ch <- Event{AppliedEffort: "high"}
	ch <- Event{Content: "hi"}
	ch <- Event{Done: true}
	close(ch)

	result := Collect(ch, nil, nil, nil)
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
	content := []chatcontent.Part{
		{Type: "text", Text: "what is this? [Image #1]"},
		{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: "data:image/png;base64,aGk="}},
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

func TestStartStreamSeparatesReasoningFromContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"reasoning_content":"let me "}}]}` + "\n\n" +
			`data: {"choices":[{"delta":{"reasoning_content":"think"}}]}` + "\n\n" +
			`data: {"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	var chunks, thoughts []string
	result := Collect(startStream(t.Context(), parallelworks.NewClient(srv.URL), "model", nil, nil, "", ""),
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

func TestCollectStreamKeepsPartialCallsOnError(t *testing.T) {
	ch := make(chan Event, 2)
	ch <- Event{ToolCallDeltas: []parallelworks.ToolCall{
		{Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{}`}},
		{Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":`}},
	}}
	ch <- Event{Err: io.ErrUnexpectedEOF}
	close(ch)

	result := Collect(ch, nil, nil, nil)
	require.ErrorIs(t, result.Err, io.ErrUnexpectedEOF)
	require.Len(t, result.ToolCalls, 2)
	require.Equal(t, `{"path":`, result.ToolCalls[1].Function.Arguments)
	for _, tc := range result.ToolCalls {
		require.Regexp(t, `^call_[0-9a-f]{24}$`, *tc.ID)
	}
	require.NotEqual(t, *result.ToolCalls[0].ID, *result.ToolCalls[1].ID)
}

func TestCollectCallsTellsItsHooks(t *testing.T) {
	ch, wake := make(chan Event), make(chan struct{})
	var ready []string
	pumped := 0
	go func() {
		defer close(ch)
		idx, id := int64(0), "a"
		ch <- Event{ToolCallDeltas: []parallelworks.ToolCall{{Index: &idx, ID: &id, Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":`}}}}
		ch <- Event{ToolCallDeltas: []parallelworks.ToolCall{{Index: &idx, Function: parallelworks.FunctionCall{Arguments: `"a.go"}`}}}}
		wake <- struct{}{}
		next, other := int64(1), "b"
		ch <- Event{ToolCallDeltas: []parallelworks.ToolCall{{Index: &next, ID: &other, Function: parallelworks.FunctionCall{Name: "ReadFile"}}}}
		wake <- struct{}{}
		ch <- Event{Done: true}
	}()
	result := CollectCalls(ch, nil, nil, nil, CallHooks{
		Ready: func(tc parallelworks.ToolCall) { ready = append(ready, *tc.ID+" "+tc.Function.Arguments) },
		Wake:  wake,
		Pump:  func() { pumped++ },
	})
	require.NoError(t, result.Err)
	require.Len(t, result.ToolCalls, 2)
	require.Equal(t, []string{`a {"path":"a.go"}`}, ready, "a call is ready once the next one starts, and the last waits for the reply to end")
	require.Equal(t, 2, pumped)
}
