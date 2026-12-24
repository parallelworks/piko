package piko

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/process"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeClaudeAgentTaskTiming(t *testing.T) {
	for _, scenario := range []string{"stalled", "progress", "deadline", "stalled tool"} {
		t.Run(scenario, func(t *testing.T) {
			const budget = 5 * time.Second
			var requests atomic.Int32
			root := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
					return
				}
				n := requests.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				if scenario == "stalled tool" {
					if n > 1 {
						assert.Contains(t, string(body), "stopped making progress")
						assert.Contains(t, string(body), `"is_error":true`)
						writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "resumed"}, "end_turn", n, nil)
						return
					}
					writeClaudeModelResponse(t, w, map[string]any{"type": "tool_use", "id": "timed_tool", "name": "mcp__pw__Bash", "input": map[string]any{"command": `printf '%s' "$$" > tool.pid; exec sleep 60`}}, "tool_use", n, nil)
					return
				}
				if scenario != "progress" {
					<-r.Context().Done()
					return
				}
				writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "working "}, "end_turn", n, func() {
					ticker := time.NewTicker(200 * time.Millisecond)
					defer ticker.Stop()
					finish := time.NewTimer(budget + time.Second)
					defer finish.Stop()
					for {
						select {
						case <-r.Context().Done():
							return
						case <-ticker.C:
							_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"progress \"}}\n\n")
							w.(http.Flusher).Flush()
						case <-finish.C:
							_, _ = fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":10}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
							return
						}
					}
				})
			})
			child := root.newChildAgent(root, childSpec{taskId: "timed-task", sessionId: NewSessionId(), model: root.Model(), workspace: root.workspace, mode: permissions.ModeBypass, ceiling: permissions.ModeBypass, stallTimeout: budget, maxTurns: 3})
			t.Cleanup(func() { child.Close(t.Context()) })
			var ended atomic.Pointer[AgentStreamEvent]
			root.setSubagentEmit(func(event AgentStreamEvent) bool {
				if event.Type == "subagent_end" {
					ended.Store(&event)
				}
				return true
			})
			defer root.setSubagentEmit(nil)
			limit := 30 * time.Second
			if scenario == "deadline" {
				limit = budget
				child.stallTimeout = 0
			}
			ctx, cancel := context.WithTimeout(t.Context(), limit)
			defer cancel()
			start := time.Now()
			content, err := runChildTurn(root, child, ctx, SubagentRequest{ID: "timed-task", Description: scenario, Prompt: "inspect", Background: true}, taskFromMainMarker, nil)
			require.EqualValues(t, 1, requests.Load())
			require.NotNil(t, ended.Load())
			if scenario == "progress" {
				require.NoError(t, err)
				require.Contains(t, content, "working")
				require.Greater(t, time.Since(start), budget)
				require.False(t, ended.Load().IsError)
			} else {
				if scenario == "deadline" {
					require.ErrorIs(t, err, context.DeadlineExceeded)
				} else {
					require.ErrorIs(t, err, errSubagentStalled)
				}
				require.True(t, ended.Load().IsError)
				require.False(t, ended.Load().Interrupted)
			}
			if scenario == "stalled tool" {
				data, readErr := os.ReadFile(filepath.Join(child.workspace, "tool.pid"))
				require.NoError(t, readErr)
				pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
				require.NoError(t, parseErr)
				testwait.For(t, "the stopped task's shell process", func() bool { return !process.Alive(pid) })
				pending := map[string]bool{}
				for _, message := range child.Messages() {
					for _, call := range message.ToolCalls {
						pending[toolUseID(call)] = true
					}
					if message.ToolCallID != nil {
						delete(pending, *message.ToolCallID)
					}
				}
				require.Empty(t, pending, "a stopped task must resume without orphaned tool calls")
				_, saved, _, loadErr := LoadSession(child.SessionId())
				require.NoError(t, loadErr)
				require.Contains(t, chatcontent.Text(saved[len(saved)-1].Content), "stopped making progress")
				reply, resumeErr := runChildTurn(root, child, ctx, SubagentRequest{ID: "timed-task", Prompt: "resume and verify the interruption"}, taskFromMainMarker, nil)
				require.NoError(t, resumeErr)
				require.Equal(t, "resumed", reply)
				require.EqualValues(t, 2, requests.Load())
				after, readErr := os.ReadFile(filepath.Join(child.workspace, "tool.pid"))
				require.NoError(t, readErr)
				require.Equal(t, data, after)
			}
		})
	}
}
