package code

import (
	"testing"

	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func idPtr(s string) *string { return &s }

// A session interrupted mid-tool-call leaves an assistant tool_calls message with
// no matching tool responses. repairToolCallPairing must strip the dangling
// tool_calls (keeping the assistant text) so the resumed history is a valid
// request, while leaving answered pairings intact.
func TestRepairToolCallPairingStripsDangling(t *testing.T) {
	messages := []parallelworks.ChatMessage{
		{Role: "user", Content: "hi"},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: idPtr("call_1"), Function: parallelworks.FunctionCall{Name: "ReadFile"}}}},
		{Role: "tool", ToolCallID: idPtr("call_1"), Content: "ok"},
		{Role: "assistant", Content: "working...", ToolCalls: []parallelworks.ToolCall{{ID: idPtr("call_2"), Function: parallelworks.FunctionCall{Name: "Bash"}}}},
	}

	out := repairToolCallPairing(messages)

	if len(out[1].ToolCalls) != 1 {
		t.Errorf("answered tool call should survive, got %+v", out[1].ToolCalls)
	}
	if out[2].Role != "tool" {
		t.Errorf("answered tool result should survive, got role %q", out[2].Role)
	}
	last := out[len(out)-1]
	if last.Role != "assistant" || len(last.ToolCalls) != 0 {
		t.Errorf("dangling tool_calls should be stripped, got %+v", last)
	}
	if last.Content != "working..." {
		t.Errorf("assistant text should be preserved, got %v", last.Content)
	}
}

// A tool message with no preceding assistant tool_call (e.g. from a truncated
// line) is an orphan and must be dropped.
func TestRepairToolCallPairingDropsOrphanToolMessage(t *testing.T) {
	messages := []parallelworks.ChatMessage{
		{Role: "user", Content: "hi"},
		{Role: "tool", ToolCallID: idPtr("ghost"), Content: "stale"},
		{Role: "assistant", Content: "answer"},
	}

	out := repairToolCallPairing(messages)

	for _, m := range out {
		if m.Role == "tool" {
			t.Errorf("orphan tool message should be dropped, got %+v", m)
		}
	}
	if len(out) != 2 {
		t.Errorf("expected user+assistant to remain, got %d messages", len(out))
	}
}
