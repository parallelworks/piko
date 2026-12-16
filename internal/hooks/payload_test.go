package hooks

import (
	"encoding/json"
	"testing"
)

// TestPayloadFieldNames pins the wire-level field names hook scripts read, so a
// rename, which breaks every script reading the old name, is never an accident.
func TestPayloadFieldNames(t *testing.T) {
	deps := Deps{Workspace: "/ws", SessionID: "s1", TranscriptPath: "/ws/t.jsonl"}

	tests := []struct {
		name string
		ev   Event
		in   Input
		want map[string]any
		// absent lists keys that must not appear at all.
		absent []string
	}{
		{
			name: "PreToolUse carries tool_use_id",
			ev:   PreToolUse,
			in:   PreToolUseInput("Bash", "toolu_01", json.RawMessage(`{"command":"ls"}`)),
			want: map[string]any{"tool_name": "Bash", "tool_use_id": "toolu_01"},
		},
		{
			name:   "empty tool_use_id is omitted, not blank",
			ev:     PreToolUse,
			in:     PreToolUseInput("Bash", "", nil),
			absent: []string{"tool_use_id"},
		},
		{
			name: "PostToolUse uses tool_response",
			ev:   PostToolUse,
			in:   PostToolUseInput("Edit", "toolu_02", nil, "written"),
			want: map[string]any{"tool_response": "written", "tool_use_id": "toolu_02"},
		},
		{
			name: "PermissionDenied carries reason and tool_use_id",
			ev:   PermissionDenied,
			in:   PermissionDeniedInput("Bash", "toolu_03", nil, "not allowed", "mode"),
			want: map[string]any{"reason": "not allowed", "tool_use_id": "toolu_03"},
		},
		{
			name: "StopFailure puts the type in error and the message in error_details",
			ev:   StopFailure,
			in:   StopFailureInput("rate_limit", "429 Too Many Requests"),
			want: map[string]any{
				"error":                  "rate_limit",
				"error_details":          "429 Too Many Requests",
				"last_assistant_message": "429 Too Many Requests",
			},
			absent: []string{"error_type"},
		},
		{
			name: "UserPromptExpansion uses command_name and command_args",
			ev:   UserPromptExpansion,
			in:   UserPromptExpansionInput("review", "--fix", "/review --fix"),
			want: map[string]any{
				"expansion_type": "slash_command",
				"command_name":   "review",
				"command_args":   "--fix",
				"prompt":         "/review --fix",
			},
			absent: []string{"command", "args"},
		},
		{
			name: "SubagentStop carries the child's own transcript path",
			ev:   SubagentStop,
			in:   SubagentStopInput("task1", "explore", "/ws/subagents/agent-task1.jsonl", "done", false),
			want: map[string]any{"agent_transcript_path": "/ws/subagents/agent-task1.jsonl"},
		},
		{
			name: "PostCompact carries compact_summary",
			ev:   PostCompact,
			in:   PostCompactInput("auto", "we refactored the parser", 40, 8),
			want: map[string]any{"trigger": "auto", "compact_summary": "we refactored the parser"},
		},
		{
			name: "MessageDisplay exposes delta/final alongside message",
			ev:   MessageDisplay,
			in:   MessageDisplayInput("hello"),
			want: map[string]any{"delta": "hello", "message": "hello", "final": true},
		},
		{
			name: "FileChanged exposes event alongside change_type",
			ev:   FileChanged,
			in:   FileChangedInput("/ws/a.go", "modified", "EditFile"),
			want: map[string]any{"event": "modified", "change_type": "modified"},
		},
		{
			name:   "Notification does not send a spurious type key",
			ev:     Notification,
			in:     NotificationInput("idle_prompt", "waiting"),
			want:   map[string]any{"notification_type": "idle_prompt", "message": "waiting"},
			absent: []string{"type"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := deps.envelope(tc.ev, tc.in)
			if err != nil {
				t.Fatalf("envelope: %v", err)
			}
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			// Every payload carries the common envelope.
			if got["hook_event_name"] != string(tc.ev) {
				t.Errorf("hook_event_name = %v, want %s", got["hook_event_name"], tc.ev)
			}
			for k, want := range tc.want {
				if got[k] != want {
					t.Errorf("%s = %#v, want %#v", k, got[k], want)
				}
			}
			for _, k := range tc.absent {
				if _, ok := got[k]; ok {
					t.Errorf("key %q should not be present, got %#v", k, got[k])
				}
			}
		})
	}
}

// TestBatchToolCallShape pins the PostToolBatch entry shape.
func TestBatchToolCallShape(t *testing.T) {
	raw, err := json.Marshal(BatchToolCall{ToolName: "Bash", ToolUseID: "toolu_09", IsError: true})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for k, want := range map[string]any{"tool_name": "Bash", "tool_use_id": "toolu_09", "is_error": true} {
		if got[k] != want {
			t.Errorf("%s = %#v, want %#v", k, got[k], want)
		}
	}
	// An id-less call must omit the key rather than send "".
	raw, _ = json.Marshal(BatchToolCall{ToolName: "Bash"})
	if got := string(raw); got != `{"tool_name":"Bash","is_error":false}` {
		t.Errorf("id-less entry = %s", got)
	}
}
