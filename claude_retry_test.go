package code

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/require"
)

func TestClaudeRequestRetrySettings(t *testing.T) {
	for _, kind := range []string{"conversation", "reviewer", "helper", "naming", "compaction"} {
		t.Run(kind, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			t.Setenv("CLAUDE_CODE_MAX_RETRIES", "300")
			t.Setenv("CLAUDE_CODE_RETRY_WATCHDOG", "1")
			path := filepath.Join(t.TempDir(), "policies.jsonl")
			t.Setenv("PW_CLAUDE_POLICY_LOG", path)
			want := "10"
			switch kind {
			case "reviewer":
				t.Setenv("PW_CLAUDE_REVIEW_TEST", "allow")
				_, err := a.runReviewer(t.Context(), reviewRequest{Tool: "Bash", Args: json.RawMessage(`{"command":"echo test"}`)})
				require.NoError(t, err)
				want = "1"
			case "helper":
				_, err := (promptCompleter{agent: a}).Complete(t.Context(), "", "verify")
				require.NoError(t, err)
				want = "0"
			case "naming":
				_, err := a.generateName(t.Context(), "inspect", a.usageRecorder(t.Context(), "naming"))
				require.NoError(t, err)
				want = strconv.Itoa(helperConnectionRetries)
			case "compaction":
				for range 6 {
					a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: strings.Repeat("old conversation ", 50)})
					a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "some work"})
				}
				_, compacted, err := a.compactConversation(t.Context(), "manual", "")
				require.NoError(t, err)
				require.True(t, compacted)
				want = strconv.Itoa(helperConnectionRetries)
			default:
				_, err := a.RunTurn(t.Context(), "inspect")
				require.NoError(t, err)
			}
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var settings struct {
				Env map[string]string `json:"env"`
			}
			require.NoError(t, json.Unmarshal(data, &settings))
			require.Equal(t, want, settings.Env["CLAUDE_CODE_MAX_RETRIES"])
			require.Equal(t, "0", settings.Env["CLAUDE_CODE_RETRY_WATCHDOG"])
			require.Equal(t, "1", settings.Env["DISABLE_COMPACT"])
		})
	}
}

func TestClaudeRejectsRetryPolicyOverride(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	a.maxRetries = 1
	t.Setenv("PW_CLAUDE_STREAM_EVENTS", `[{"type":"system","subtype":"api_retry","attempt":1,"max_retries":300,"retry_delay_ms":1,"error_status":500}]`)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Bash","input":{"command":"touch forbidden"}}]`)
	_, err := a.RunTurn(t.Context(), "inspect")
	require.ErrorContains(t, err, "request retry policy")
	_, err = os.Stat(filepath.Join(a.workspace, "forbidden"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestNativeClaudeAgentRetryPolicy(t *testing.T) {
	for _, scenario := range []string{"exhausted", "recovered", "after tools", "rate limit", "authentication", "permission", "cancel", "helper", "helper authentication", "disconnect", "disconnect recovered"} {
		t.Run(scenario, func(t *testing.T) {
			var requests atomic.Int32
			a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
					return
				}
				n := requests.Add(1)
				if scenario == "after tools" && n == 1 {
					writeClaudeModelResponse(t, w, map[string]any{"type": "tool_use", "id": "retry_action", "name": "mcp__pw__Bash", "input": map[string]any{"command": "printf x >> actions"}}, "tool_use", n, nil)
					return
				}
				if (scenario == "recovered" || scenario == "disconnect recovered") && n == 2 || scenario == "after tools" && n == 3 {
					writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "done"}, "end_turn", n, nil)
					return
				}
				if strings.HasPrefix(scenario, "disconnect") {
					connection, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = connection.Close()
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "0")
				status, kind := http.StatusInternalServerError, "api_error"
				if scenario == "rate limit" {
					status, kind = http.StatusTooManyRequests, "rate_limit_error"
				}
				if scenario == "authentication" || scenario == "helper authentication" {
					status, kind = http.StatusUnauthorized, "authentication_error"
				}
				if scenario == "permission" {
					status, kind = http.StatusForbidden, "permission_error"
				}
				if scenario == "cancel" {
					w.Header().Set("Retry-After", "20")
				}
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"type":"error","error":{"type":%q,"message":"synthetic provider failure"}}`, kind)
			})
			t.Setenv("CLAUDE_CODE_MAX_RETRIES", "300")
			t.Setenv("CLAUDE_CODE_RETRY_WATCHDOG", "1")
			a.maxRetries = 1
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var notices []string
			a.onNotice = func(text string) {
				notices = append(notices, text)
				if scenario == "cancel" && strings.Contains(text, "Retrying") {
					cancel()
				}
			}
			var reply string
			var err error
			if strings.HasPrefix(scenario, "helper") {
				reply, err = (promptCompleter{agent: a}).Complete(ctx, "", "verify")
			} else {
				reply, err = a.RunTurn(ctx, "inspect")
			}
			if scenario == "recovered" || scenario == "after tools" || scenario == "disconnect recovered" {
				require.NoError(t, err)
				require.Equal(t, "done", reply)
				if scenario == "after tools" {
					require.EqualValues(t, 3, requests.Load())
					data, readErr := os.ReadFile(filepath.Join(a.workspace, "actions"))
					require.NoError(t, readErr)
					require.Equal(t, "x", string(data))
					require.Len(t, a.snapshotMessages(), 4)
					require.Equal(t, 2, a.Iterations())
				} else {
					require.EqualValues(t, 2, requests.Load())
				}
				if !strings.HasPrefix(scenario, "helper") {
					require.Contains(t, strings.Join(notices, ""), "attempt 1/1")
				}
			} else {
				require.Error(t, err)
				if scenario == "cancel" {
					require.ErrorIs(t, err, context.Canceled)
				}
				if scenario == "permission" || scenario == "cancel" || strings.HasPrefix(scenario, "helper") {
					require.EqualValues(t, 1, requests.Load())
				} else {
					require.EqualValues(t, 2, requests.Load())
				}
				require.Empty(t, reply)
				input, output := a.UsageTokens()
				require.Zero(t, input)
				require.Zero(t, output)
				require.Empty(t, a.snapshotMessages())
			}
		})
	}
}

func TestNativeClaudeNamingRetriesOnlyConnections(t *testing.T) {
	for _, scenario := range []string{"disconnect", "server error"} {
		t.Run(scenario, func(t *testing.T) {
			var requests atomic.Int32
			a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
					return
				}
				n := requests.Add(1)
				if n == 2 {
					writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "done"}, "end_turn", n, nil)
					return
				}
				if scenario == "disconnect" {
					connection, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = connection.Close()
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"api_error","message":"synthetic provider failure"}}`)
			})
			name, err := a.generateName(t.Context(), "inspect", a.usageRecorder(t.Context(), "naming"))
			if scenario == "disconnect" {
				require.NoError(t, err)
				require.Equal(t, "done", name)
				require.EqualValues(t, 2, requests.Load())
				return
			}
			require.ErrorContains(t, err, "HTTP 500")
			require.EqualValues(t, 1, requests.Load())
		})
	}
}

func TestRecordInterruptionClosesPartiallyCompletedBatch(t *testing.T) {
	for completed := 0; completed <= 2; completed++ {
		t.Run(strconv.Itoa(completed), func(t *testing.T) {
			setTestHome(t)
			a := NewAgent(AgentConfig{Workspace: t.TempDir(), SessionId: NewSessionId()})
			t.Cleanup(func() { a.Close(t.Context()) })
			a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "inspect"})
			a.appendMessage(parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new("one")}, {ID: new("two")}}})
			ids := []string{"one", "two"}
			for _, id := range ids[:completed] {
				a.appendMessage(parallelworks.ChatMessage{Role: "tool", ToolCallID: new(id), Content: "completed"})
			}
			a.recordInterruptionReason("because its deadline expired", "")
			_, messages, _, err := LoadSession(a.SessionId())
			require.NoError(t, err)
			require.Len(t, messages, 5)
			for i, id := range ids {
				message := messages[i+2]
				require.Equal(t, id, *message.ToolCallID)
				if i < completed {
					require.Equal(t, "completed", message.Content)
				} else {
					require.Contains(t, contentText(message.Content), "deadline expired")
					require.Equal(t, true, message.AdditionalProperties["claude_tool_error"])
				}
			}
		})
	}
}

func TestNativeClaudeAgentStopTextBlocks(t *testing.T) {
	parts := []string{"\uFEFF \tfirst block \n", "second block \u00A0\uFEFF"}
	a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(name string, value any) {
			data, err := json.Marshal(value)
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
		}
		send("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg-blocks", "type": "message", "role": "assistant", "model": "claude-haiku-4-5-20251001", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 10, "output_tokens": 0}}})
		for i, part := range parts {
			send("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "text", "text": ""}})
			send("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "text_delta", "text": part}})
			send("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
		}
		send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 10}})
		send("message_stop", map[string]any{"type": "message_stop"})
	})
	a.maxTurns = 1
	log := filepath.Join(t.TempDir(), "hooks.jsonl")
	t.Setenv("PW_CLAUDE_PROTOCOL_HOOK_LOG", log)
	config, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{"Stop": {json.RawMessage(`{"hooks":[{"command":"cat > stop.json"}]}`)}}}})
	require.Empty(t, warnings)
	engine := hooks.NewEngine(t.Context(), config, hooks.Deps{Workspace: a.workspace, SessionID: a.SessionId()})
	a.AttachHooks(engine)
	t.Cleanup(func() { engine.Shutdown(0) })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	reply, err := a.RunTurn(ctx, "inspect")
	require.NoError(t, err)
	require.Equal(t, strings.Join(parts, ""), reply)
	require.Equal(t, 1, a.Iterations())
	data, err := os.ReadFile(filepath.Join(a.workspace, "stop.json"))
	require.NoError(t, err)
	var input struct {
		LastAssistantMessage string `json:"last_assistant_message"`
	}
	require.NoError(t, json.Unmarshal(data, &input))
	require.Equal(t, strings.Join(parts, ""), input.LastAssistantMessage)
	data, err = os.ReadFile(log)
	require.NoError(t, err)
	require.Contains(t, string(data), `"last_assistant_message":"second block"`)
}
