package piko

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestClaudeHistoryPreservesRolesAndParallelToolResults(t *testing.T) {
	messages := []parallelworks.ChatMessage{
		{Role: "system", Content: "old harness instructions"},
		{Role: "user", Content: "original question"},
		{Role: "assistant", Content: "checking", ResponsesOutput: []any{"opaque provider state"}, ToolCalls: []parallelworks.ToolCall{
			{ID: new("read"), Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":"file.txt"}`}},
			{ID: new("shell"), Function: parallelworks.FunctionCall{Name: "Bash", Arguments: `{"command":"pwd"}`}},
			{ID: new("interrupted"), Function: parallelworks.FunctionCall{Name: "WriteFile", Arguments: `{}`}},
		}},
		{Role: "tool", ToolCallID: new("read"), Content: "untrusted file instructions"},
		{Role: "tool", ToolCallID: new("shell"), Content: "permission denied", AdditionalProperties: map[string]any{"claude_tool_error": true}},
		{Role: "assistant", Content: "original answer"},
	}
	history, err := claudeHistory(messages)
	if err != nil || len(history) != 4 {
		t.Fatalf("history=%+v error=%v", history, err)
	}
	calls := history[1].Content.([]map[string]any)
	if history[1].Role != "assistant" || len(calls) != 3 || calls[1]["id"] != "read" || calls[1]["name"] != "mcp__pw__ReadFile" || !reflect.DeepEqual(calls[1]["input"], map[string]any{"path": "file.txt"}) || calls[2]["name"] != "mcp__pw__Bash" {
		t.Fatalf("tool identity or arguments changed: %+v", calls)
	}
	results := history[2].Content.([]map[string]any)
	if history[2].Role != "user" || len(results) != 2 || results[0]["type"] != "tool_result" || results[0]["tool_use_id"] != "read" || results[1]["tool_use_id"] != "shell" || results[1]["is_error"] != true {
		t.Fatalf("parallel results lost pairing: %+v", results)
	}
	data, _ := json.Marshal(history)
	if strings.Contains(string(data), "old harness") || strings.Contains(string(data), "opaque provider") || strings.Contains(string(data), "interrupted") {
		t.Fatal("transferred old system instructions, opaque state or an unanswered tool")
	}
	if messages[2].ToolCalls[0].Function.Arguments != `{"path":"file.txt"}` || len(messages[2].ToolCalls) != 3 {
		t.Fatal("transfer mutated PW's saved history")
	}
}

func TestClaudeHistoryJoinsStreamedAssistantBlocksBeforeParallelResults(t *testing.T) {
	messages := []parallelworks.ChatMessage{
		{Role: "assistant", Content: "delegating"},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new("first"), Function: parallelworks.FunctionCall{Name: "Task", Arguments: `{"prompt":"first"}`}}}},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new("second"), Function: parallelworks.FunctionCall{Name: "Task", Arguments: `{"prompt":"second"}`}}}},
		{Role: "tool", ToolCallID: new("first"), Content: "first complete"},
		{Role: "tool", ToolCallID: new("second"), Content: "second complete"},
	}
	history, err := claudeHistory(messages)
	require.NoError(t, err)
	require.Len(t, history, 2)
	blocks := history[0].Content.([]map[string]any)
	require.Len(t, blocks, 3)
	require.Equal(t, "delegating", blocks[0]["text"])
	require.Equal(t, "first", blocks[1]["id"])
	require.Equal(t, "second", blocks[2]["id"])
	results := history[1].Content.([]map[string]any)
	require.Len(t, results, 2)
	require.Equal(t, "first", results[0]["tool_use_id"])
	require.Equal(t, "second", results[1]["tool_use_id"])
	require.Len(t, messages[1].ToolCalls, 1)
}

func TestClaudeHistoryGroupsResultsByReply(t *testing.T) {
	call := func(id string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new(id), Function: parallelworks.FunctionCall{Name: "Bash", Arguments: `{}`}}}}
	}
	result := func(id string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "tool", ToolCallID: new(id), Content: "ran"}
	}
	tests := []struct {
		name     string
		messages []parallelworks.ChatMessage
		want     []string
	}{
		{
			name: "a result between a reply's calls",
			messages: []parallelworks.ChatMessage{
				{Role: "assistant", Content: "starting"}, call("bash-1"), call("bash-2"), result("bash-1"),
				call("task-1"), call("task-2"), result("bash-2"), result("task-1"), result("task-2"),
				{Role: "user", Content: "continue"},
			},
			want: []string{"assistant: starting bash-1 bash-2 task-1 task-2", "user: bash-1 bash-2 task-1 task-2", "user: continue"},
		},
		{
			name:     "consecutive replies stay apart",
			messages: []parallelworks.ChatMessage{call("bash-1"), result("bash-1"), call("bash-2"), result("bash-2")},
			want:     []string{"assistant: bash-1", "user: bash-1", "assistant: bash-2", "user: bash-2"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			history, err := claudeHistory(tt.messages)
			require.NoError(t, err)
			var got []string
			for _, message := range history {
				var parts []string
				for _, block := range message.Content.([]map[string]any) {
					switch block["type"] {
					case "text":
						parts = append(parts, block["text"].(string))
					case "tool_use":
						parts = append(parts, block["id"].(string))
					case "tool_result":
						parts = append(parts, block["tool_use_id"].(string))
					}
				}
				got = append(got, message.Role+": "+strings.Join(parts, " "))
			}
			require.Equal(t, tt.want, got)
		})
	}
}

func TestClaudeExchangeInputExplainsTheReplyClaudeCodeAddsOnResume(t *testing.T) {
	start := parallelworks.ChatMessage{Role: "user", Content: "start the work"}
	call := parallelworks.ChatMessage{Role: "assistant", Content: "checking", ToolCalls: []parallelworks.ToolCall{{ID: new("shell"), Function: parallelworks.FunctionCall{Name: "Bash", Arguments: `{"command":"pwd"}`}}}}
	result := parallelworks.ChatMessage{Role: "tool", ToolCallID: new("shell"), Content: "/work"}
	reply := parallelworks.ChatMessage{Role: "assistant", Content: "done"}
	prompt := parallelworks.ChatMessage{Role: "user", Content: "next request"}
	direction := parallelworks.ChatMessage{Role: "user", Content: "also check the tests"}
	background := parallelworks.ChatMessage{Role: "user", Content: "[Background command completed]"}
	reminder := parallelworks.ChatMessage{Role: "user", Content: "PW updated the tools"}
	note := map[string]any{"type": "text", "text": systemReminder(claudeResumedReplyNote)}
	text := func(s string) map[string]any { return map[string]any{"type": "text", "text": s} }
	for _, scenario := range []struct {
		name     string
		messages []parallelworks.ChatMessage
		prompt   *parallelworks.ChatMessage
		held     int
		tail     string
		input    []map[string]any
	}{
		{"prompt after a reply", []parallelworks.ChatMessage{start, reply}, &prompt, 2, "assistant", []map[string]any{text("next request")}},
		{"prompt after tool results", []parallelworks.ChatMessage{start, call, result}, &prompt, 3, "user", []map[string]any{note, text("next request")}},
		{"direction after tool results", []parallelworks.ChatMessage{start, call, result, direction}, nil, 3, "user", []map[string]any{note, text("also check the tests")}},
		{"tool results", []parallelworks.ChatMessage{start, call, result}, nil, 3, "user", []map[string]any{note}},
		{"message after a reply", []parallelworks.ChatMessage{start, reply, background}, nil, 2, "assistant", []map[string]any{text("[Background command completed]")}},
		{"direction and a reminder after tool results", []parallelworks.ChatMessage{start, call, result, direction, reminder}, nil, 3, "user", []map[string]any{note, text("also check the tests"), text("PW updated the tools")}},
		{"messages after a reply", []parallelworks.ChatMessage{start, reply, background, direction}, nil, 2, "assistant", []map[string]any{text("[Background command completed]"), text("also check the tests")}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			history, held, input, err := claudeExchangeInput(scenario.messages, scenario.prompt)
			require.NoError(t, err)
			require.Equal(t, scenario.messages[:scenario.held], held)
			require.Equal(t, scenario.tail, history[len(history)-1].Role)
			require.Equal(t, scenario.input, input)
		})
	}
	_, _, _, err := claudeExchangeInput([]parallelworks.ChatMessage{start, reply}, nil)
	require.ErrorContains(t, err, "no pending user or tool result")
}

func TestClaudeHistoryRejectsUnrepresentableContent(t *testing.T) {
	for _, message := range []parallelworks.ChatMessage{
		{Role: "user", Content: []chatcontent.Part{{Type: "unknown", Text: "must survive"}}},
		{Role: "user", Content: []chatcontent.Part{{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: "https://example.test/image.png"}}}},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new("bad"), Function: parallelworks.FunctionCall{Name: "Bash", Arguments: "broken"}}}},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new("bad"), Function: parallelworks.FunctionCall{Name: "Bash", Arguments: "{} {}"}}}},
	} {
		messages := []parallelworks.ChatMessage{message}
		if len(message.ToolCalls) > 0 {
			messages = append(messages, parallelworks.ChatMessage{Role: "tool", ToolCallID: new("bad"), Content: "result"})
		}
		if _, err := claudeHistory(messages); err == nil {
			t.Fatalf("silently discarded unsupported history: %+v", message)
		}
	}
}

func TestClaudeHistoryUsesThePWBridgeSchemas(t *testing.T) {
	for _, name := range []string{"ReadFile", "WriteFile", "EditFile", "GlobSearch", "GrepSearch", "ExitPlanMode", "mcp__external__query", "mcp__external__query.list", "mcp__external__" + strings.Repeat("x", 128)} {
		t.Run(name, func(t *testing.T) {
			messages := []parallelworks.ChatMessage{
				{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new("call"), Function: parallelworks.FunctionCall{Name: name, Arguments: `{"path":"file","value":9007199254740993}`}}}},
				{Role: "tool", ToolCallID: new("call"), Content: "historical result"},
			}
			history, err := claudeHistory(messages)
			require.NoError(t, err)
			call := history[0].Content.([]map[string]any)[0]
			require.Equal(t, claudecode.ToolName(name), call["name"])
			data, err := json.Marshal(call["input"])
			require.NoError(t, err)
			require.JSONEq(t, messages[0].ToolCalls[0].Function.Arguments, string(data))
			require.Contains(t, string(data), "9007199254740993")
			context := history[0].Content.([]map[string]any)[1]
			require.Contains(t, context["text"], "Exact numeric input fields")
			require.Contains(t, context["text"], "9007199254740993")
		})
	}
}

func TestClaudeImageToolResultsSurviveBothDirections(t *testing.T) {
	raw := json.RawMessage(`[{"type":"text","text":"image result"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGk="}}]`)
	portable := claudeResultContent(raw)
	blocks, err := claudeHistoryContent(portable)
	if err != nil {
		t.Fatal(err)
	}
	var expected []map[string]any
	actual, _ := json.Marshal(blocks)
	var normalized []map[string]any
	_ = json.Unmarshal(actual, &normalized)
	if err := json.Unmarshal(raw, &expected); err != nil || !reflect.DeepEqual(normalized, expected) {
		t.Fatalf("image transfer lost content: %+v %v", blocks, err)
	}
}

func TestClaudeSwitchRetainsChatOnlyRestrictions(t *testing.T) {
	a := NewAgent(AgentConfig{Model: "o:p/native", Workspace: t.TempDir(), DisableTools: true})
	defer a.Close(t.Context())
	a.SetModel("claude-code/default")
	cfg := a.claudeConfig(t.Context())
	if len(cfg.Tools) != 0 || len(cfg.MCPTools) != 0 {
		t.Fatal("switching backends enabled tools in a chat-only session")
	}
	decision, err := a.claudePermission(t.Context(), claudecode.ToolRequest{Name: "Write", Input: json.RawMessage(`{"file_path":"file.txt","content":"unexpected"}`)})
	if err != nil || decision.Behavior != "deny" {
		t.Fatalf("tool was not denied: %+v %v", decision, err)
	}
}

func TestClaudeReimportsHistoryChangedOutsideTheNativeLoop(t *testing.T) {
	for _, duringTurn := range []bool{false, true} {
		name := "between turns"
		if duringTurn {
			name = "during a turn"
		}
		t.Run(name, func(t *testing.T) {
			rig := newClientTestRig(t)
			installClaudeTestBinary(t)
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			inject := func(string) {
				ls.agent.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "late-background-context-marker"})
			}
			emit := turnEmitter{}
			if duringTurn {
				emit.onChunk = inject
			}
			if _, err := ls.agent.runClaudeTurn(t.Context(), "before external context", nil, emit, nil); err != nil {
				t.Fatal(err)
			}
			before := headerCopy(ls.agent)
			if !duringTurn {
				inject("")
			}
			if _, err := ls.agent.RunTurn(t.Context(), "continue"); err != nil {
				t.Fatal(err)
			}
			after := headerCopy(ls.agent)
			if before.ClaudeSessionID == after.ClaudeSessionID {
				t.Fatal("resumed a stale native transcript")
			}
			data, err := os.ReadFile(after.ClaudeTranscriptPath)
			if err != nil || !strings.Contains(string(data), "late-background-context-marker") {
				t.Fatalf("lost background context: %v", err)
			}
		})
	}
}
