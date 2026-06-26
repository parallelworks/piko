package code

import (
	"fmt"
	"testing"
	"time"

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

// The /sessions message count reflects how many messages the user sent, not the
// total assistant and tool turns that followed.
func TestListSessionsCountsUserMessagesOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir reads USERPROFILE on Windows

	id := NewSessionId()
	if err := SaveSession(&Session{Id: id, Model: "test", UpdatedAt: time.Now()}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	msgs := []parallelworks.ChatMessage{
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "thinking", ToolCalls: []parallelworks.ToolCall{{ID: idPtr("c1"), Function: parallelworks.FunctionCall{Name: "Bash"}}}},
		{Role: "tool", ToolCallID: idPtr("c1"), Content: "ok"},
		{Role: "assistant", Content: "done"},
		{Role: "user", Content: "second"},
	}
	for _, m := range msgs {
		if err := AppendMessage(id, m); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}

	summaries, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("expected 1 session, got %d", len(summaries))
	}
	if summaries[0].Messages != 2 {
		t.Errorf("expected 2 user messages, got %d", summaries[0].Messages)
	}
}

// Each compaction injects a synthetic summary with Role "user". The /sessions
// count must exclude those summaries so it still reflects only the messages the
// user actually sent, no matter how many times the session was compacted.
func TestListSessionsExcludesCompactionSummaries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	id := NewSessionId()
	if err := SaveSession(&Session{Id: id, Model: "test", UpdatedAt: time.Now()}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	if err := AppendMessage(id, parallelworks.ChatMessage{Role: "user", Content: "real one"}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	const compactions = 3
	for i := 0; i < compactions; i++ {
		// Mirror the shape CompactMessages produces: a marker-prefixed summary
		// followed by the surviving real messages.
		summary := fmt.Sprintf("summary %d", i)
		compacted := []parallelworks.ChatMessage{
			{Role: "user", Content: compactSummaryMarker + "\n\n" + summary + "\n\n[End of summary. The conversation continues below with the most recent messages.]"},
			{Role: "user", Content: fmt.Sprintf("real %d", i)},
		}
		PersistCompaction(id, compacted, summary, 10)
	}

	summaries, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("expected 1 session, got %d", len(summaries))
	}
	// After the final compaction the surviving history is its summary + "real 2";
	// the summary must not be counted, leaving the single real user message.
	if summaries[0].Messages != 1 {
		t.Errorf("expected 1 user message excluding %d compaction summaries, got %d", compactions, summaries[0].Messages)
	}
}
