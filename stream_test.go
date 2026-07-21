package code

import (
	"encoding/json"
	"testing"

	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func marshalMessages(t *testing.T, messages []parallelworks.ChatMessage) string {
	t.Helper()
	out, err := json.Marshal(toAgentChatMessages(messages))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(out)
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

func TestCollectStreamCapturesAppliedEffort(t *testing.T) {
	ch := make(chan streamEvent, 3)
	ch <- streamEvent{AppliedEffort: "high"}
	ch <- streamEvent{Content: "hi"}
	ch <- streamEvent{Done: true}
	close(ch)

	result := collectStream(ch, nil)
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
