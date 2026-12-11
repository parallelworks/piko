package code

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/inference"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedClaudeCompactionHistory(a *Agent) {
	for _, message := range dropLeadingSystem(compactTestMessages(strings.Repeat("accepted-history-marker ", 300), 14)) {
		a.appendMessage(message)
	}
}

func TestClaudeAutomaticCompactionAtToolBoundary(t *testing.T) {
	a, log := claudeCompletionAgent(t)
	skill, prompt := pendingTestSkill(t, a)
	_, err := a.RunTurn(t.Context(), prompt)
	require.NoError(t, err)
	old := headerCopy(a).ClaudeSessionID
	seedClaudeCompactionHistory(a)
	a.compactAt = 50_000
	t.Setenv("PW_CLAUDE_STREAM_EVENTS", `[{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_boundary","model":"sonnet-id","usage":{"input_tokens":60000,"output_tokens":1}}}},{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":20}}}]`)
	t.Setenv("PW_CLAUDE_STREAM_ONCE", filepath.Join(t.TempDir(), "stream-once"))
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"WriteFile","input":{"path":"data.txt","content":"after"}}]`)
	t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(t.TempDir(), "tool-once"))
	t.Setenv("PW_CLAUDE_COMPLETION_REPLY", "PW summary marker: preserve the completed file change")
	config, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{
		"PreCompact":  {json.RawMessage(`{"hooks":[{"command":"cat > pre.json; echo '{\"hookSpecificOutput\":{\"hookEventName\":\"PreCompact\",\"additionalContext\":\"focus-hook-marker\"}}'"}]}`)},
		"PostCompact": {json.RawMessage(`{"hooks":[{"command":"cat > post.json"}]}`)},
	}}})
	require.Empty(t, warnings)
	engine := hooks.NewEngine(t.Context(), config, hooks.Deps{Workspace: a.workspace, SessionID: a.SessionId()})
	a.AttachHooks(engine)
	t.Cleanup(func() { engine.Shutdown(0) })
	var notices strings.Builder
	a.onNotice = func(s string) { notices.WriteString(s) }
	_, err = a.RunTurn(t.Context(), "continue the accepted task")
	require.NoError(t, err)
	require.True(t, a.Compacted())
	require.Equal(t, "\n✻ Conversation compacted\n", notices.String())
	require.NotEqual(t, old, headerCopy(a).ClaudeSessionID)
	data, err := os.ReadFile(filepath.Join(a.workspace, "data.txt"))
	require.NoError(t, err)
	require.Equal(t, "after", string(data))
	data, err = os.ReadFile(log)
	require.NoError(t, err)
	require.Len(t, strings.Split(strings.TrimSpace(string(data)), "\n"), 1)
	require.Contains(t, string(data), "focus-hook-marker")
	data, err = os.ReadFile(headerCopy(a).ClaudeTranscriptPath)
	require.NoError(t, err)
	require.Contains(t, string(data), "PW summary marker")
	require.Contains(t, string(data), "data.txt")
	require.Contains(t, string(data), "tool_result")
	for _, file := range []string{"pre.json", "post.json"} {
		var input map[string]any
		testwait.For(t, "the compaction hook input", func() bool {
			data, err := os.ReadFile(filepath.Join(a.workspace, file))
			return err == nil && json.Unmarshal(data, &input) == nil
		})
		require.Equal(t, "auto", input["trigger"])
	}
	header, messages, activations, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	require.Len(t, activations, 1)
	restored := NewSkillRuntime(a.workspace, a.SessionId(), nil)
	restored.RestoreActive(activations, a.skillsSnapshot(), messages)
	require.True(t, restored.IsActive(skill.Name))
	require.True(t, restored.AllowsResourceRead(filepath.Join(skill.Dir, "reference.md")))
	require.Equal(t, "work", header.ClaudeAccount)
}

func TestClaudePrunesStaleOutputBeforeContinuing(t *testing.T) {
	a, log := claudeCompletionAgent(t)
	a.SetPermissionMode(t.Context(), permissions.ModeBypass)
	a.currentTools().AddTools([]ToolImpl{contextHeavyTool{}})
	for _, message := range dropLeadingSystem(compactToolTestMessages(strings.Repeat("o", 40_000), 8)) {
		a.appendMessage(message)
	}
	a.compactAt = 100_000
	t.Setenv("PW_CLAUDE_STREAM_EVENTS", `[{"type":"stream_event","event":{"type":"message_start","message":{"id":"pruning-step","usage":{"input_tokens":95000,"output_tokens":1000}}}}]`)
	t.Setenv("PW_CLAUDE_STREAM_ONCE", filepath.Join(t.TempDir(), "stream-once"))
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"ContextHeavy","input":{}}]`)
	t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(t.TempDir(), "tool-once"))
	_, err := a.RunTurn(t.Context(), "continue after pruning")
	require.NoError(t, err)
	require.False(t, a.Compacted())
	data, err := os.ReadFile(headerCopy(a).ClaudeTranscriptPath)
	require.NoError(t, err)
	require.Contains(t, string(data), "tool output pruned")
	require.Contains(t, string(data), "tool-output-start")
	require.Contains(t, string(data), "tool_result")
	_, err = os.Stat(log)
	require.ErrorIs(t, err, os.ErrNotExist, "pruning should not pay for a summary")
	_, messages, _, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	for _, message := range messages {
		require.NotContains(t, promptText(message), "tool output pruned")
	}
}

func TestClaudePreInputCompactionDoesNotCommitRejectedSkill(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	seedClaudeCompactionHistory(a)
	a.compactAt = 30_000
	a.usage.SetLiveContext(40_000, false)
	skill, prompt := pendingTestSkill(t, a)
	t.Setenv("PW_CLAUDE_COMPLETION_REPLY", "accepted history only")
	t.Setenv("PW_CLAUDE_INPUT_ERROR", "1")
	_, err := a.RunTurn(t.Context(), prompt)
	require.ErrorContains(t, err, "image rejected")
	require.True(t, a.Compacted())
	require.True(t, a.promptDropped)
	require.False(t, a.skillRuntime.IsActive(skill.Name))
	require.False(t, a.skillRuntime.AllowsResourceRead(filepath.Join(skill.Dir, "reference.md")))
	_, messages, activations, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	require.Empty(t, activations)
	for _, message := range messages {
		require.NotContains(t, promptText(message), "Deploy preview")
	}
}

func TestClaudeCompactionFailureAndBlockPreserveHistory(t *testing.T) {
	for _, scenario := range []string{"empty summary", "hook block"} {
		t.Run(scenario, func(t *testing.T) {
			a, log := claudeCompletionAgent(t)
			seedClaudeCompactionHistory(a)
			a.compactAt = 30_000
			a.usage.SetLiveContext(40_000, false)
			before := a.snapshotMessages()
			if scenario == "empty summary" {
				t.Setenv("PW_CLAUDE_COMPLETION_REPLY", " ")
			} else {
				config, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{"PreCompact": {json.RawMessage(`{"hooks":[{"command":"echo 'keep full history' >&2; exit 2"}]}`)}}}})
				require.Empty(t, warnings)
				engine := hooks.NewEngine(t.Context(), config, hooks.Deps{Workspace: a.workspace, SessionID: a.SessionId()})
				a.AttachHooks(engine)
				t.Cleanup(func() { engine.Shutdown(0) })
			}
			_, err := a.RunTurn(t.Context(), "new accepted input")
			require.NoError(t, err)
			require.False(t, a.Compacted())
			require.Equal(t, before, a.snapshotMessages()[:len(before)])
			data, err := os.ReadFile(log)
			if scenario == "empty summary" {
				require.NoError(t, err)
				require.Len(t, strings.Split(strings.TrimSpace(string(data)), "\n"), 1, "failed summary retried within the same turn")
			} else {
				require.ErrorIs(t, err, os.ErrNotExist)
			}
		})
	}
}

// A compaction an outage failed is tried again at the next chance, while one that failed for any other reason stays off
// for the rest of the turn rather than paying for a failed summary at every step. One a context overflow forced leaves
// an outage for the turn to wait out and report, rather than reporting it here.
func TestClaudeCompactionTriesAgainAfterAnOutage(t *testing.T) {
	for _, test := range []struct {
		name, events, failure string
		outage                bool
	}{
		{name: "overloaded", events: claudeRetried(529), outage: true},
		{name: "connection lost", events: claudeRetried(0), failure: "API Error: Can't reach the API server", outage: true},
		{name: "connection retried, then refused", events: fmt.Sprintf(`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":%d,"retry_delay_ms":1,"error_status":0}`, helperConnectionRetries), failure: "API Error: invalid request"},
		{name: "unauthorized", events: claudeRetried(http.StatusUnauthorized)},
		{name: "failed without retrying", failure: "API Error: Can't reach the API server"},
	} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/force=%t", test.name, force), func(t *testing.T) {
				a, log := claudeCompletionAgent(t)
				seedClaudeCompactionHistory(a)
				t.Setenv("PW_CLAUDE_COMPLETION_EVENTS", test.events)
				t.Setenv("PW_CLAUDE_COMPLETION_ERROR", test.failure)
				var notices strings.Builder
				emit := turnEmitter{onNotice: func(s string) { notices.WriteString(s) }}
				compaction := new(claudeCompaction)
				// Past any threshold, so an unforced compaction runs too.
				const pending = 10_000_000

				_, compacted := compaction.maybe(t.Context(), a, pending, force, emit)
				require.False(t, compacted)
				require.Equal(t, !test.outage, compaction.failed)
				if force && test.outage {
					require.Empty(t, notices.String(), "the failure was reported before the turn chose to wait it out")
					require.True(t, outageFailure(compaction.outage), "the turn was not handed the outage: %v", compaction.outage)
				} else {
					next := "use /compact to retry"
					if test.outage {
						next = "trying again after the next response"
					}
					require.Contains(t, notices.String(), "Context was not reduced; "+next+".")
					require.NoError(t, compaction.outage)
				}

				t.Setenv("PW_CLAUDE_COMPLETION_EVENTS", "")
				t.Setenv("PW_CLAUDE_COMPLETION_ERROR", "")
				_, compacted = compaction.maybe(t.Context(), a, pending, force, emit)
				require.Equal(t, test.outage, compacted, "whether the compaction was tried again")
				require.NoError(t, compaction.outage)
				data, err := os.ReadFile(log)
				require.NoError(t, err)
				requests := map[bool]int{false: 1, true: 2}[test.outage]
				require.Len(t, strings.Split(strings.TrimSpace(string(data)), "\n"), requests)
			})
		}
	}
}

// A compaction a context overflow forces, which Claude's outage fails, waits the outage out and sends the request again,
// which overflows again and compacts then, rather than ending the turn on the overflow. An unattended turn ends at once.
func TestClaudeOverflowCompactionWaitsOutAnOutage(t *testing.T) {
	for _, unattended := range []bool{false, true} {
		t.Run(fmt.Sprintf("unattended=%t", unattended), func(t *testing.T) {
			a, log := claudeCompletionAgent(t)
			seedClaudeCompactionHistory(a)
			t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "prompt is too long")
			t.Setenv("PW_CLAUDE_COMPLETION_EVENTS", claudeRetried(529))
			t.Setenv("PW_CLAUDE_COMPLETION_ONCE", filepath.Join(t.TempDir(), "outage-once"))
			t.Setenv("PW_CLAUDE_COMPLETION_REPLY", "overflow summary marker")
			var notices strings.Builder
			a.onNotice = func(s string) { notices.WriteString(s) }
			waits := stubOutageWait(t, nil)

			_, err := a.RunTurn(withUnattendedTurn(t.Context(), unattended), "keep working marker")
			// Every request overflows, so once a compaction got through, the next overflow ends the turn.
			require.ErrorContains(t, err, "prompt is too long")
			data, readErr := os.ReadFile(log)
			require.NoError(t, readErr)
			helpers := len(strings.Split(strings.TrimSpace(string(data)), "\n"))
			if unattended {
				require.Empty(t, *waits)
				require.Equal(t, 1, helpers)
				require.False(t, a.Compacted())
				require.Contains(t, notices.String(), "Context was not reduced; use /compact to retry.")
				return
			}
			require.Len(t, *waits, 1)
			require.Equal(t, 2, helpers, "the compaction was not tried again after the wait")
			require.True(t, a.Compacted())
			require.Contains(t, notices.String(), "The conversation is too long to send, and compacting it failed (")
			require.Contains(t, notices.String(), "Trying again in about 1m. Stop the turn to cancel.")
			require.NotContains(t, notices.String(), "Context was not reduced", "the failure was reported twice")
		})
	}
}

func TestClaudeContextOverflowRetriesUnreadSkillOnce(t *testing.T) {
	for _, retryFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "retry accepted", true: "retry rejected"}[retryFails], func(t *testing.T) {
			a, log := claudeCompletionAgent(t)
			seedClaudeCompactionHistory(a)
			skill, prompt := pendingTestSkill(t, a)
			t.Setenv("PW_CLAUDE_COMPLETION_REPLY", "overflow summary marker")
			t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "prompt is too long")
			if !retryFails {
				t.Setenv("PW_CLAUDE_CONTEXT_ONCE", filepath.Join(t.TempDir(), "reject-once"))
			}
			exchanges := filepath.Join(t.TempDir(), "exchanges.jsonl")
			t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchanges)
			image, err := base64.StdEncoding.DecodeString(claudeTestPNG)
			require.NoError(t, err)
			_, err = a.RunTurn(t.Context(), prompt, ImageAttachment{Mime: "image/png", Data: image})
			if retryFails {
				require.ErrorContains(t, err, "prompt is too long")
			} else {
				require.NoError(t, err)
			}
			require.True(t, a.Compacted())
			require.Equal(t, retryFails, a.promptDropped)
			require.Equal(t, !retryFails, a.skillRuntime.IsActive(skill.Name))
			data, err := os.ReadFile(log)
			require.NoError(t, err)
			require.Len(t, strings.Split(strings.TrimSpace(string(data)), "\n"), 1)
			data, err = os.ReadFile(exchanges)
			require.NoError(t, err)
			require.Len(t, strings.Split(strings.TrimSpace(string(data)), "\n"), 2)
			_, messages, activations, err := LoadSession(a.SessionId())
			require.NoError(t, err)
			if retryFails {
				require.Empty(t, activations)
			} else {
				require.Len(t, activations, 1)
				require.True(t, messagesHaveImages(messages))
			}
			invocations := 0
			for _, message := range messages {
				if skillActivationMessageMarker(message) != "" {
					invocations++
				}
			}
			require.Equal(t, map[bool]int{false: 1, true: 0}[retryFails], invocations)
		})
	}
}

func TestClaudeUnexpectedRuntimeCompactionStopsLaterTools(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	t.Setenv("PW_CLAUDE_STREAM_EVENTS", `[{"type":"system","subtype":"compact_boundary"}]`)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"WriteFile","input":{"path":"never.txt","content":"must not execute"}}]`)
	_, err := a.RunTurn(t.Context(), "retain PW's history")
	require.ErrorContains(t, err, "compacted outside PW")
	_, err = os.Stat(filepath.Join(a.workspace, "never.txt"))
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Empty(t, a.snapshotMessages())
	require.Empty(t, headerCopy(a).ClaudeSessionID)
}

func TestClaudeLiveContextAndUsageHaveSeparateScopes(t *testing.T) {
	for _, test := range []struct{ name, result string }{
		{"completed", `{"type":"result","usage":{"input_tokens":200,"cache_read_input_tokens":55,"cache_creation_input_tokens":10,"output_tokens":23},"modelUsage":{"sonnet-id":{"contextWindow":200000},"other-model":{"contextWindow":1000000}}}`},
		{"zeroed crash result", `{"type":"result","is_error":true,"usage":{}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := test.result
			a, _ := claudeCompletionAgent(t)
			usage := claudeExchangeUsage{account: a.ClaudeAccount()}
			for _, frame := range []string{
				`{"type":"stream_event","event":{"type":"message_start","message":{"id":"first","model":"sonnet-id","usage":{"input_tokens":100,"cache_read_input_tokens":50,"cache_creation_input_tokens":10,"output_tokens":1}}}}`,
				`{"type":"stream_event","event":{"type":"message_delta","usage":{"input_tokens":120,"cache_read_input_tokens":null,"output_tokens":20}}}`,
				`{"type":"assistant","message":{"id":"first","model":"sonnet-id","usage":{"input_tokens":100,"cache_read_input_tokens":50,"cache_creation_input_tokens":10,"output_tokens":1}}}`,
				`{"type":"assistant","message":{"id":"first","model":"sonnet-id","usage":{"input_tokens":100,"cache_read_input_tokens":50,"cache_creation_input_tokens":10,"output_tokens":1}}}`,
				`{"type":"stream_event","event":{"type":"message_start","message":{"id":"second","model":"sonnet-id","usage":{"input_tokens":80,"cache_read_input_tokens":5,"output_tokens":1}}}}`,
				`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":3}}}`,
				result,
			} {
				var event claudecode.Event
				require.NoError(t, json.Unmarshal([]byte(frame), &event))
				usage.observe(a, event)
			}
			require.EqualValues(t, 88, a.usage.LiveContextTokens())
			usage.finish(t.Context(), a, a.Model(), claudecode.Config{})
			require.EqualValues(t, 88, a.usage.LiveContextTokens())
			input, output := a.UsageTokens()
			require.EqualValues(t, 265, input)
			require.EqualValues(t, 23, output)
			header, _, _, err := LoadSession(a.SessionId())
			require.NoError(t, err)
			require.Len(t, header.usageRecords, 1)
			require.EqualValues(t, 55, cachedTokens(&header.usageRecords[0].Usage))
			require.Equal(t, strings.Contains(result, "is_error"), header.usageRecords[0].Estimated)
			if !strings.Contains(result, "is_error") {
				require.EqualValues(t, 200_000, a.platformContextWindow())
			}
		})
	}
}

func TestClaudeAutoCompactControlsUsePWSettings(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	require.NoError(t, err)
	require.NoError(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{AutoCompactWindow: new(int64(100_000))}, false))
	require.EqualValues(t, 100_000, ls.agent.AutoCompactWindow())
	runner := rig.runner(t, ls.id)
	var names []string
	for _, command := range runner.PaletteCommands() {
		names = append(names, command.Name)
	}
	require.Contains(t, names, "autocompact")
	output, err := runner.HandleSlashCommand(t.Context(), "autocompact", "150k")
	require.NoError(t, err)
	require.Contains(t, output, "150")
	require.EqualValues(t, 150_000, ls.agent.AutoCompactWindow())
}

func TestClaudeContextWindowFollowsTheSelectedAccount(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	var event claudecode.Event
	require.NoError(t, json.Unmarshal([]byte(`{"type":"result","modelUsage":{"sonnet":{"contextWindow":200000}}}`), &event))
	usage := claudeExchangeUsage{account: a.ClaudeAccount()}
	usage.observe(a, event)
	usage.finish(t.Context(), a, a.Model(), claudecode.Config{})
	require.EqualValues(t, 200_000, a.platformContextWindow())
	a.noteContextOverflow(a.Model(), 100_000)
	require.EqualValues(t, 90_000, a.platformContextWindow())
	a.changeTurnSettings(serverapi.SessionSettingsPatch{ClaudeAccount: new("personal")})
	require.Zero(t, a.platformContextWindow())
	require.NotContains(t, a.contextWindows, a.Model())
	require.NotContains(t, a.learnedWindows, a.Model())
	usage.finish(t.Context(), a, a.Model(), claudecode.Config{})
	require.Zero(t, a.platformContextWindow(), "an old account's result replaced the selected account's window")
	a.contextWindows["o:p/native"] = 300_000
	a.SetModel("o:p/native")
	a.changeTurnSettings(serverapi.SessionSettingsPatch{ClaudeAccount: new("work")})
	require.EqualValues(t, 300_000, a.platformContextWindow(), "account selection changed a platform model's window")
}

func TestClaudeParentDoesNotMaskOtherModelMetadata(t *testing.T) {
	parent, _ := claudeCompletionAgent(t)
	var result claudecode.Event
	require.NoError(t, json.Unmarshal([]byte(`{"type":"result","modelUsage":{"sonnet":{"contextWindow":200000}}}`), &result))
	usage := claudeExchangeUsage{account: parent.ClaudeAccount()}
	usage.observe(parent, result)
	usage.finish(t.Context(), parent, parent.Model(), claudecode.Config{})
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/openai/v1/models", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"data":[{"id":"o:p/platform","context_window":128000,"supports_responses":true,"tool_calling_mode":"native"}]}`)
	}))
	t.Cleanup(platform.Close)
	require.NoError(t, inference.Add("lab", inference.Endpoint{URL: "http://host-only.invalid/v1", Models: []inference.Model{{ID: "coder", ContextWindow: new(int64(32000)), SupportsResponses: new(true)}}}))
	for model, window := range map[string]int64{"o:p/platform": 128_000, "inference-server/lab/coder": 32_000} {
		child := NewAgent(AgentConfig{Client: parallelworks.NewClient(platform.URL), Model: model, Workspace: parent.workspace})
		t.Cleanup(func() { child.Close(t.Context()) })
		parent.shareModelMetadata(child)
		require.False(t, child.modelMetadataLoaded, model)
		require.True(t, child.modelUsesResponses(t.Context()), model)
		require.Equal(t, window, child.platformContextWindow(), model)
	}
	child := NewAgent(AgentConfig{Model: parent.Model(), ClaudeAccount: parent.ClaudeAccount(), Workspace: parent.workspace})
	t.Cleanup(func() { child.Close(t.Context()) })
	parent.shareModelMetadata(child)
	require.True(t, child.modelMetadataLoaded)
	require.EqualValues(t, 200_000, child.platformContextWindow())
}

func TestNativeClaudeAgentCompactionRecoveryAndCancellation(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "context limit after a tool", true: "cancel during summary"}[canceled], func(t *testing.T) {
			var mainCalls, helperCalls atomic.Int32
			started := make(chan struct{}, 1)
			a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
					return
				}
				var request struct {
					Messages json.RawMessage   `json:"messages"`
					Tools    []json.RawMessage `json:"tools"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					return
				}
				if len(request.Tools) == 0 {
					helperCalls.Add(1)
					assert.Contains(t, string(request.Messages), "Summarize the following conversation concisely")
					if canceled {
						select {
						case started <- struct{}{}:
						default:
						}
						<-r.Context().Done()
						return
					}
					writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "recovered-summary-marker"}, "end_turn", 100, nil)
					return
				}
				n := mainCalls.Add(1)
				if n == 1 {
					input := 10
					if canceled {
						input = 60_000
					}
					writeClaudeModelResponse(t, w, map[string]any{"type": "tool_use", "id": "once-only-call", "name": claudecode.ToolName("Bash"), "input": map[string]string{"command": "printf once >> side-effect.txt"}}, "tool_use", n, nil, map[string]int{"input_tokens": input, "output_tokens": 1})
					return
				}
				if n == 2 {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long"}}`)
					return
				}
				assert.EqualValues(t, 3, n)
				assert.Contains(t, string(request.Messages), "once-only-call")
				assert.Contains(t, string(request.Messages), "tool_result")
				assert.Contains(t, string(request.Messages), "recovered-summary-marker")
				writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "continued after the context error"}, "end_turn", n, nil)
			})
			seedClaudeCompactionHistory(a)
			a.compactAt = 50_000
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := a.RunTurn(ctx, "run the command once"); done <- err }()
			if canceled {
				testwait.For(t, "the summary request", func() bool {
					select {
					case <-started:
						return true
					default:
						return false
					}
				})
				cancel()
			}
			err := <-done
			if canceled {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, !canceled, a.Compacted())
			require.False(t, a.promptDropped)
			require.EqualValues(t, map[bool]int{false: 3, true: 1}[canceled], mainCalls.Load())
			require.EqualValues(t, 1, helperCalls.Load())
			data, err := os.ReadFile(filepath.Join(a.workspace, "side-effect.txt"))
			require.NoError(t, err)
			require.Equal(t, "once", string(data))
			if canceled {
				_, messages, _, err := LoadSession(a.SessionId())
				require.NoError(t, err)
				require.Contains(t, promptText(messages[0]), "accepted-history-marker")
				require.Empty(t, headerCopy(a).ClaudeSessionID)
			}
		})
	}
}

func TestNativeClaudeAgentAutomaticCompaction(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(map[bool]string{false: "PW summary", true: "PW hook blocks"}[blocked], func(t *testing.T) {
			var mainCalls, helperCalls atomic.Int32
			a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
					return
				}
				var request struct {
					Messages json.RawMessage   `json:"messages"`
					Tools    []json.RawMessage `json:"tools"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					return
				}
				if len(request.Tools) == 0 {
					n := helperCalls.Add(1)
					assert.False(t, blocked, "Claude tried to compact after PW's hook refused")
					assert.Contains(t, string(request.Messages), "Summarize the following conversation concisely")
					writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "PW-native-summary-marker"}, "end_turn", 100+n, nil)
					return
				}
				n := mainCalls.Add(1)
				if n == 1 {
					writeClaudeModelResponse(t, w, map[string]any{"type": "tool_use", "id": "compacted-edit", "name": claudecode.ToolName("WriteFile"), "input": map[string]string{"path": "data.txt", "content": "after"}}, "tool_use", n, nil, map[string]int{"input_tokens": 300_000, "output_tokens": 1})
					return
				}
				assert.EqualValues(t, 2, n)
				assert.Contains(t, string(request.Messages), "compacted-edit")
				assert.Contains(t, string(request.Messages), "tool_result")
				assert.Contains(t, string(request.Messages), "data.txt")
				assert.Equal(t, blocked, strings.Contains(string(request.Messages), "unique-old-history-marker"))
				assert.Equal(t, !blocked, strings.Contains(string(request.Messages), "PW-native-summary-marker"))
				writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "completed after the tool"}, "end_turn", n, nil)
			})
			a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "unique-old-history-marker"})
			a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "retained old reply"})
			seedClaudeCompactionHistory(a)
			a.compactAt = 50_000
			if blocked {
				config, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{"PreCompact": {json.RawMessage(`{"hooks":[{"command":"echo 'keep history' >&2; exit 2"}]}`)}}}})
				require.Empty(t, warnings)
				engine := hooks.NewEngine(t.Context(), config, hooks.Deps{Workspace: a.workspace, SessionID: a.SessionId()})
				a.AttachHooks(engine)
				t.Cleanup(func() { engine.Shutdown(0) })
			}
			_, err := a.RunTurn(t.Context(), "make the file change")
			require.NoError(t, err)
			require.EqualValues(t, 2, mainCalls.Load())
			require.EqualValues(t, map[bool]int{false: 1, true: 0}[blocked], helperCalls.Load())
			require.Equal(t, !blocked, a.Compacted())
			require.EqualValues(t, 20, a.usage.LiveContextTokens(), "aggregate spend replaced the current context size")
			require.Positive(t, a.platformContextWindow(), "runtime context window was not reported")
			data, err := os.ReadFile(filepath.Join(a.workspace, "data.txt"))
			require.NoError(t, err)
			require.Equal(t, "after", string(data))
		})
	}
}
