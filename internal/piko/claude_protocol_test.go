package piko

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/host/hosttest"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testrace"
	"github.com/parallelworks/piko/ossandbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	ossandbox.DispatchHelper()
	host.Set(hosttest.DevelopmentBuild)
	loginSessionEnded = func() bool { return false }
	if os.Getenv("PW_CLAUDE_PROTOCOL_HOOK") == "1" && slices.Equal(os.Args[1:], host.Current().Args("claude-hook")) {
		ctx, cancel := context.WithTimeout(context.TODO(), 30*time.Second)
		defer cancel()
		var input io.Reader = os.Stdin
		if path := os.Getenv("PW_CLAUDE_PROTOCOL_HOOK_LOG"); path != "" {
			data, err := io.ReadAll(os.Stdin)
			if err != nil {
				os.Exit(3)
			}
			file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				os.Exit(3)
			}
			_ = json.NewEncoder(file).Encode(json.RawMessage(data))
			_ = file.Close()
			input = bytes.NewReader(data)
		}
		if err := claudecode.ForwardHook(ctx, input, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Exit(0)
	}
	if slices.Equal(os.Args[1:], commandRunnerArgs()) {
		if err := runBackgroundCommand(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if folder := os.Getenv(commandParentTestEnv); folder != "" {
		runCommandParent(folder)
	}
	if os.Getenv(handoffTestDaemonEnv) == "1" && slices.Equal(os.Args[1:], daemonRunArgs()) {
		runHandoffTestDaemon()
	}
	if os.Getenv(handoffTestDaemonEnv) == "1" && slices.Equal(os.Args[1:], daemonBackendsArgs()) {
		runHandoffTestBackends()
	}
	if os.Getenv(whereServerEnv) == "1" {
		serveWhere()
	}
	testrace.NoExitSleep()
	// No test writes the developer's own pw state, such as an isolated subagent's worktree; setTestHome moves it again per test.
	state, err := os.MkdirTemp("", "pw-code-test-state-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = os.Setenv("XDG_STATE_HOME", state) //nolint:forbidigo // TestMain has no t; set once before any test runs, so every order sees it, and t.Setenv restores to it
	removeFakeBinaries := prepareFakeBinaries()
	code := m.Run()
	removeFakeBinaries()
	_ = os.RemoveAll(state)
	os.Exit(code)
}

func nativeClaudeAgent(t *testing.T, handler http.HandlerFunc, configure ...func(*AgentConfig)) *Agent {
	t.Helper()
	setTestHome(t)
	model := httptest.NewServer(handler)
	t.Cleanup(model.Close)
	installNativeClaudeProtocol(t, model.URL)
	cfg := AgentConfig{Client: orgSettingsServer(t, http.StatusOK, `{"settings":{"disableClaudeCode":false}}`), Model: "claude-code/haiku", Workspace: t.TempDir(), SessionId: NewSessionId(), Mode: permissions.ModeBypass}
	for _, apply := range configure {
		apply(&cfg)
	}
	a := NewAgent(cfg)
	suppressAutoName(a)
	t.Cleanup(func() { a.Close(t.Context()) })
	return a
}

func installNativeClaudeProtocol(t *testing.T, modelURL string) {
	t.Helper()
	if os.Getenv("PW_TEST_CLAUDE_PROTOCOL") != "1" {
		t.Skip("set PW_TEST_CLAUDE_PROTOCOL=1 to test the complete PW bridge with installed Claude")
	}
	binary, err := exec.LookPath("claude")
	require.NoError(t, err)
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	dir, profile := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
	script := "#!/bin/sh\nif [ \"$1\" = auth ]; then printf '%s\\n' '{\"loggedIn\":true,\"authMethod\":\"claude.ai\"}'; exit 0; fi\nexport ANTHROPIC_API_KEY=pw-protocol-not-a-credential\nexport ANTHROPIC_BASE_URL=" + quote(modelURL) + "\nexport ANTHROPIC_CUSTOM_HEADERS=\"X-PW-Test-Claude-Profile: $CLAUDE_CONFIG_DIR\"\nexport CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1\nexec " + quote(binary) + " \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PW_CLAUDE_PROTOCOL_HOOK", "1")
}

func writeClaudeModelResponse(t *testing.T, w http.ResponseWriter, block map[string]any, reason string, sequence int32, wait func(), initialUsage ...map[string]int) {
	t.Helper()
	writeClaudeModelBlocks(t, w, []map[string]any{block}, reason, sequence, wait, nil, initialUsage...)
}

func writeClaudeModelBlocks(t *testing.T, w http.ResponseWriter, blocks []map[string]any, reason string, sequence int32, wait, between func(), initialUsage ...map[string]int) {
	t.Helper()
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(name string, data any) {
		encoded, err := json.Marshal(data)
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, encoded)
	}
	usage := map[string]int{"input_tokens": 10, "output_tokens": 0}
	if len(initialUsage) > 0 {
		usage = initialUsage[0]
	}
	send("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": fmt.Sprintf("msg_%d", sequence), "type": "message", "role": "assistant", "model": "claude-haiku-4-5-20251001", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": usage}})
	for index, block := range blocks {
		start := map[string]any{"type": block["type"]}
		var delta map[string]any
		if block["type"] == "tool_use" {
			start["id"], start["name"], start["input"] = block["id"], block["name"], map[string]any{}
			input := block["input"]
			if input == nil {
				input = map[string]any{}
			}
			arguments, _ := json.Marshal(input)
			delta = map[string]any{"type": "input_json_delta", "partial_json": string(arguments)}
		} else {
			start["text"] = ""
			delta = map[string]any{"type": "text_delta", "text": block["text"]}
		}
		send("content_block_start", map[string]any{"type": "content_block_start", "index": index, "content_block": start})
		send("content_block_delta", map[string]any{"type": "content_block_delta", "index": index, "delta": delta})
		if wait != nil {
			w.(http.Flusher).Flush()
			wait()
			return
		}
		send("content_block_stop", map[string]any{"type": "content_block_stop", "index": index})
		if between != nil && index < len(blocks)-1 {
			w.(http.Flusher).Flush()
			between()
		}
	}
	send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": reason, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 10}})
	send("message_stop", map[string]any{"type": "message_stop"})
}

func TestNativeClaudeAgentWorkLimits(t *testing.T) {
	for _, scenario := range []string{"steps across steering", "finalizer tool", "finalizer cancellation", "tokens"} {
		t.Run(scenario, func(t *testing.T) {
			var requests atomic.Int32
			a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
					return
				}
				var request struct {
					System   json.RawMessage `json:"system"`
					Messages json.RawMessage `json:"messages"`
					Tools    []struct {
						Name string `json:"name"`
					} `json:"tools"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					return
				}
				n := requests.Add(1)
				steps := int32(1)
				if scenario == "steps across steering" {
					steps = 2
				}
				if n <= steps {
					usage := map[string]int{"input_tokens": 10, "output_tokens": 0}
					if scenario == "tokens" {
						usage = map[string]int{"input_tokens": 80, "cache_read_input_tokens": 20, "cache_creation_input_tokens": 10, "output_tokens": 0}
					}
					writeClaudeModelResponse(t, w, map[string]any{"type": "tool_use", "id": fmt.Sprintf("action_%d", n), "name": "mcp__pw__Bash", "input": map[string]any{"command": "printf x >> actions"}}, "tool_use", n, nil, usage)
					return
				}
				assert.Contains(t, string(request.System), limitSummaryInstruction)
				assert.Contains(t, string(request.Messages), "tool_result")
				for _, tool := range request.Tools {
					assert.Equal(t, "mcp__pw__approve", tool.Name)
				}
				if scenario == "finalizer tool" {
					writeClaudeModelResponse(t, w, map[string]any{"type": "tool_use", "id": "forbidden_final", "name": "mcp__pw__Bash", "input": map[string]any{"command": "touch forbidden-finalizer-action"}}, "tool_use", n, nil)
					return
				}
				if scenario == "finalizer cancellation" {
					writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "partial summary"}, "end_turn", n, func() { <-r.Context().Done() })
					return
				}
				assert.Contains(t, string(request.Messages), "direction-marker")
				writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "Completed two checks; verification remains."}, "end_turn", n, nil)
			}, func(cfg *AgentConfig) {
				cfg.MaxTurns = 1
				if scenario == "steps across steering" {
					cfg.MaxTurns = 2
				}
				if scenario == "tokens" {
					cfg.MaxTurnTokens = 100
					cfg.MaxTurns = 0
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			previous, release := a.beginTurn()
			require.Nil(t, previous)
			defer release()
			var completed int
			a.onToolEnd = func(_, _, _, _ string, _ bool) {
				completed++
				if scenario == "steps across steering" && completed == 1 {
					_, delivered := a.Steer("direction-marker: continue with the same turn limits")
					require.True(t, delivered)
				}
			}
			if scenario == "finalizer cancellation" {
				a.onContent = func(text string) {
					if strings.Contains(text, "partial summary") {
						cancel()
					}
				}
			}
			reply, err := a.RunTurn(ctx, "inspect")
			if scenario == "finalizer cancellation" {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				require.NoError(t, err)
			}
			require.True(t, a.turnHitLimit)
			actions, readErr := os.ReadFile(filepath.Join(a.workspace, "actions"))
			require.NoError(t, readErr)
			if scenario == "steps across steering" {
				require.EqualValues(t, 3, requests.Load())
				require.Equal(t, "xx", string(actions))
				require.Contains(t, reply, "Completed two checks")
			} else {
				require.Equal(t, "x", string(actions))
				if scenario == "tokens" {
					require.EqualValues(t, 1, requests.Load())
					require.Contains(t, reply, "per-turn token budget")
					input, output := a.usage.ownSnapshot()
					require.EqualValues(t, 110, input)
					require.EqualValues(t, 10, output)
				} else {
					require.EqualValues(t, 2, requests.Load())
				}
			}
			if scenario == "finalizer tool" {
				require.Contains(t, reply, "before a final summary was produced")
				_, statErr := os.Stat(filepath.Join(a.workspace, "forbidden-finalizer-action"))
				require.ErrorIs(t, statErr, os.ErrNotExist)
			}
		})
	}
}

func TestNativeClaudeAgentPromptLifecycle(t *testing.T) {
	feedback := "stop-context-marker " + strings.Repeat("retain the full hook context ", 600)
	var requests atomic.Int32
	a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		var request struct {
			System   json.RawMessage `json:"system"`
			Messages json.RawMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		n := requests.Add(1)
		assert.Contains(t, string(request.System), "# Using Tools")
		assert.Contains(t, string(request.System), "PW-system-suffix")
		assert.Contains(t, string(request.System), "deploy safely")
		assert.Contains(t, string(request.Messages), "Deploy preview")
		assert.Contains(t, string(request.Messages), "prompt-context-marker")
		if n > 1 {
			assert.Contains(t, string(request.Messages), feedback)
		}
		writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": fmt.Sprintf("answer %d", n)}, "end_turn", n, nil)
	})
	a.systemPromptSuffix = "\nPW-system-suffix"
	_, prompt := pendingTestSkill(t, a)
	require.NoError(t, os.WriteFile(filepath.Join(a.workspace, "feedback.json"), []byte(`{"hookSpecificOutput":{"hookEventName":"Stop","additionalContext":`+strconv.Quote(feedback)+`}}`), 0600))
	config, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{
		"UserPromptExpansion": {json.RawMessage(`{"hooks":[{"command":"echo '{\"hookSpecificOutput\":{\"hookEventName\":\"UserPromptExpansion\",\"additionalContext\":\"prompt-context-marker\"}}'"}]}`)},
		"Stop":                {json.RawMessage(`{"hooks":[{"command":"if [ ! -f once ]; then touch once; cat feedback.json; fi"}]}`)},
	}}})
	require.Empty(t, warnings)
	engine := hooks.NewEngine(t.Context(), config, hooks.Deps{Workspace: a.workspace, SessionID: a.SessionId()})
	a.AttachHooks(engine)
	t.Cleanup(func() { engine.Shutdown(0) })
	_, err := a.RunTurn(t.Context(), prompt)
	require.NoError(t, err)
	require.EqualValues(t, 2, requests.Load())
	_, messages, activations, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	require.Len(t, activations, 1)
	require.True(t, messageHasSkillActivation(messages[0], activations[0]))
	require.Len(t, messages, 4)
	require.Equal(t, "answer 2", chatcontent.Text(messages[3].Content))
}

func TestNativeClaudeAgentSteering(t *testing.T) {
	note := "direction-marker " + strings.Repeat("preserve all the words ", 700)
	var requests atomic.Int32
	a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		var request struct {
			Messages json.RawMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		var block map[string]any
		reason := "end_turn"
		if requests.Add(1) == 1 {
			block = map[string]any{"type": "tool_use", "id": "actual_slow", "name": "mcp__pw__Slow", "input": map[string]any{}}
			reason = "tool_use"
		} else {
			// Claude Code trims the end of a message it takes mid-turn.
			assert.Contains(t, string(request.Messages), strings.TrimSpace(note))
			assert.Contains(t, string(request.Messages), "page body")
			assert.NotContains(t, string(request.Messages), "No response requested")
			block = map[string]any{"type": "text", "text": "direction received"}
		}
		writeClaudeModelResponse(t, w, block, reason, requests.Load(), nil)
	})
	slow := slowTool{started: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(slow.release) })
	defer release()
	a.currentTools().register(slow)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	events := a.RunTurnStreaming(ctx, "start the work")
	select {
	case <-slow.started:
	case <-ctx.Done():
		t.Fatal("the official CLI did not reach the native PW tool")
	}
	_, delivered := a.Steer(note)
	require.True(t, delivered)
	release()
	for event := range events {
		if event, ok := event.(AgentStreamEvent); ok {
			require.NotEqual(t, "error", event.Type, event.Content)
		}
	}
	require.EqualValues(t, 2, requests.Load())
	messages := a.snapshotMessages()
	require.Len(t, messages, 5)
	require.Equal(t, "tool", messages[2].Role)
	require.Equal(t, note, messages[3].Content)
	require.Equal(t, "direction received", messages[4].Content)
	require.NotEmpty(t, headerCopy(a).ClaudeSessionID, "Claude Code echoed the note after the reply that carried it")
}

func TestNativeClaudeAgentSendNow(t *testing.T) {
	var requests atomic.Int32
	a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		var request struct {
			Messages json.RawMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		n := requests.Add(1)
		if n == 1 {
			writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "partial reply"}, "end_turn", n, func() { <-r.Context().Done() })
			return
		}
		assert.Contains(t, string(request.Messages), "partial reply")
		assert.Contains(t, string(request.Messages), "new direction")
		writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "followup done"}, "end_turn", n, nil)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	steered := false
	for event := range a.RunTurnStreaming(ctx, "start a reply") {
		if event, ok := event.(AgentStreamEvent); ok {
			require.NotEqual(t, "error", event.Type, event.Content)
			if event.Type == "chunk" && !steered {
				steered = true
				_, delivered := a.Steer("new direction")
				require.True(t, delivered)
				a.SendNow()
			}
		}
	}
	require.True(t, steered)
	require.EqualValues(t, 2, requests.Load())
	messages := a.snapshotMessages()
	require.Len(t, messages, 4)
	require.Equal(t, "partial reply", messages[1].Content)
	require.Equal(t, "new direction", messages[2].Content)
	require.Equal(t, "followup done", messages[3].Content)
}
