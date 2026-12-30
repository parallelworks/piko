package piko

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaudeStepLimitCountsResponsesAcrossRestarts(t *testing.T) {
	for _, scenario := range []string{"multiple blocks", "direction and catalog", "compaction"} {
		t.Run(scenario, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			a.SetPermissionMode(t.Context(), permissions.ModeBypass)
			a.maxTurns = 2
			logPath := filepath.Join(t.TempDir(), "exchanges.jsonl")
			t.Setenv("PW_CLAUDE_EXCHANGE_LOG", logPath)
			if scenario == "multiple blocks" {
				a.maxTurns = 1
				t.Setenv("PW_CLAUDE_SPLIT_BLOCKS", "1")
				t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Bash","input":{"command":"printf a >> actions"}},{"name":"Bash","input":{"command":"printf b >> actions"}}]`)
			} else {
				var calls int
				a.currentTools().register(sendNowTool{press: func() {
					calls++
					if calls == 1 {
						if scenario == "compaction" {
							a.usage.SetLiveContext(60_000, false)
						} else {
							a.queueUserNote(userNote{text: "direction still consumes the original allowance"})
							a.currentTools().register(mcpStubTool{name: "new-catalog-tool"})
						}
					}
				}})
				t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Check","input":{}},{"name":"Bash","input":{"command":"printf x >> actions"}}]`)
				if scenario == "compaction" {
					seedClaudeCompactionHistory(a)
					a.compactAt = 50_000
					t.Setenv("PW_CLAUDE_COMPLETION_REPLY", "PW summary: completed the recorded checks")
				}
			}
			var notices []string
			a.onNotice = func(text string) { notices = append(notices, text) }
			_, err := a.RunTurn(t.Context(), "keep working")
			require.NoError(t, err)
			require.True(t, a.turnHitLimit)
			require.Equal(t, a.maxTurns+1, a.Iterations())
			exchanges := readClaudeExchangeLog(t, logPath)
			require.Len(t, exchanges, a.maxTurns+1)
			require.Contains(t, string(exchanges[len(exchanges)-1].Input), limitSummaryInstruction)
			require.Equal(t, 1, strings.Count(strings.Join(notices, ""), "requesting a final summary"))
			actions, err := os.ReadFile(filepath.Join(a.workspace, "actions"))
			require.NoError(t, err)
			if scenario == "multiple blocks" {
				require.Equal(t, "ab", string(actions))
			} else {
				require.Equal(t, "xx", string(actions))
			}
			if scenario == "compaction" {
				require.True(t, a.Compacted())
			}
		})
	}
}

func TestClaudeFinalizerCannotExecuteToolsOrHideErrors(t *testing.T) {
	for _, scenario := range []string{"tools", "authentication"} {
		t.Run(scenario, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			a.maxTurns = 1
			t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"ListDir","input":{}}]`)
			t.Setenv("PW_CLAUDE_FINAL_SCENARIO", scenario)
			reply, err := a.RunTurn(t.Context(), "inspect")
			if scenario == "tools" {
				require.NoError(t, err)
				require.Contains(t, reply, "before a final summary was produced")
				for _, message := range a.snapshotMessages() {
					for _, call := range message.ToolCalls {
						require.NotEqual(t, "forbidden", toolUseID(call))
					}
				}
			} else {
				require.ErrorContains(t, err, "finalizer authentication failed")
			}
			_, err = os.Stat(filepath.Join(a.workspace, "forbidden-finalizer-action"))
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}

func TestClaudeStepLimitBoundsStopHookContinuation(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	a.maxTurns = 2
	config, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{
		"Stop": {json.RawMessage(`{"hooks":[{"command":"printf x >> stop-hooks; echo '{\"decision\":\"block\",\"reason\":\"continue\"}'"}]}`)},
	}}})
	require.Empty(t, warnings)
	engine := hooks.NewEngine(t.Context(), config, hooks.Deps{Workspace: a.workspace, SessionID: a.SessionId()})
	a.AttachHooks(engine)
	t.Cleanup(func() { engine.Shutdown(0) })
	_, err := a.RunTurn(t.Context(), "inspect")
	require.NoError(t, err)
	require.True(t, a.turnHitLimit)
	require.Equal(t, 3, a.Iterations())
	data, err := os.ReadFile(filepath.Join(a.workspace, "stop-hooks"))
	require.NoError(t, err)
	require.Equal(t, "xx", string(data))
}

func TestClaudeTokenBudgetSpansRestarts(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	a.SetPermissionMode(t.Context(), permissions.ModeBypass)
	a.maxTurnTokens = 10
	a.currentTools().register(sendNowTool{press: func() { a.currentTools().register(mcpStubTool{name: "new-catalog-tool"}) }})
	t.Setenv("PW_CLAUDE_TOOL_USAGE", `{"input_tokens":4,"output_tokens":2}`)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Check","input":{}},{"name":"Bash","input":{"command":"printf x >> actions"}}]`)
	reply, err := a.RunTurn(t.Context(), "inspect")
	require.NoError(t, err)
	require.Contains(t, reply, "per-turn token budget")
	require.True(t, a.turnHitLimit)
	require.Equal(t, 2, a.Iterations())
	data, err := os.ReadFile(filepath.Join(a.workspace, "actions"))
	require.NoError(t, err)
	require.Equal(t, "xx", string(data))
	input, output := a.usage.ownSnapshot()
	require.EqualValues(t, 8, input)
	require.EqualValues(t, 4, output)
}

func TestClaudeGoalCountsInflightUsageOnce(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	a.SetPermissionMode(t.Context(), permissions.ModeBypass)
	suppressAutoName(a)
	t.Setenv("PW_CLAUDE_TOOL_USAGE", `{"input_tokens":30,"output_tokens":7}`)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"create_goal","input":{"condition":"surface the evidence"}}]`)
	_, err := a.RunTurn(t.Context(), "set the goal")
	require.NoError(t, err)
	require.True(t, a.goalUnfinished())
	input, output := a.UsageTokens()
	require.EqualValues(t, 34, input)
	require.EqualValues(t, 9, output)
	_, _, input, output = a.goalRun()
	require.EqualValues(t, 4, input, "the step that created the goal precedes it")
	require.EqualValues(t, 2, output)
}

func TestClaudeWorkLimitsRequireResponseIdentity(t *testing.T) {
	for _, missing := range []string{"identity", "usage"} {
		t.Run(missing, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			a.maxTurns = 1
			a.SetPermissionMode(t.Context(), permissions.ModeBypass)
			if missing == "identity" {
				t.Setenv("PW_CLAUDE_MISSING_RESPONSE_ID", "1")
			} else {
				a.maxTurnTokens = 100
			}
			t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Bash","input":{"command":"touch forbidden"}}]`)
			_, err := a.RunTurn(t.Context(), "inspect")
			require.ErrorContains(t, err, "Update Claude Code")
			_, err = os.Stat(filepath.Join(a.workspace, "forbidden"))
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}

func TestTurnTokenBudgetStopsBeforeContinuationAndCompaction(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var requests atomic.Int32
			var a *Agent
			if backend == "claude" {
				a, _ = claudeCompletionAgent(t)
				t.Setenv("PW_CLAUDE_TOOL_USAGE", `{"input_tokens":80,"cache_read_input_tokens":30,"cache_creation_input_tokens":10,"output_tokens":5}`)
				t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Bash","input":{"command":"printf x >> actions"}}]`)
			} else {
				setTestHome(t)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"action\",\"function\":{\"name\":\"Bash\",\"arguments\":\"{\\\"command\\\":\\\"printf x >> actions\\\"}\"}}]}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":120,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n")
				}))
				t.Cleanup(srv.Close)
				a = NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "model", Workspace: t.TempDir(), SessionId: NewSessionId()})
				a.modelMetadataLoaded = true
				t.Cleanup(func() { a.Close(t.Context()) })
			}
			a.SetPermissionMode(t.Context(), permissions.ModeBypass)
			a.maxTurnTokens, a.compactAt = 100, 100
			var notices []string
			a.onNotice = func(text string) { notices = append(notices, text) }
			for turn := 1; turn <= 2; turn++ {
				reply, err := a.RunTurn(t.Context(), "continue")
				require.NoError(t, err)
				require.Contains(t, reply, "per-turn token budget of 100 reached")
				require.True(t, a.turnHitLimit)
				require.Equal(t, 1, a.Iterations())
				actions, err := os.ReadFile(filepath.Join(a.workspace, "actions"))
				require.NoError(t, err)
				require.Equal(t, strings.Repeat("x", turn), string(actions))
				require.False(t, a.Compacted(), "an exhausted turn must not pay for compaction")
				// The next explicit turn can compact again, so isolate the budget-reset check.
				a.compactAt = 1_000_000
			}
			require.Equal(t, 2, strings.Count(strings.Join(notices, ""), "per-turn token budget"))
			input, output := a.usage.ownSnapshot()
			require.EqualValues(t, 240, input)
			require.EqualValues(t, 10, output)
			if backend == "native" {
				require.EqualValues(t, 2, requests.Load())
			}
		})
	}
}

func TestTurnTokenBudgetKeepsFinalReply(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var a *Agent
			want := "first"
			if backend == "claude" {
				a, _ = claudeCompletionAgent(t)
			} else {
				setTestHome(t)
				want = "answer"
				a = usageTestAgent(t, NewSessionId(), sseHandler(func(string) (int, string) {
					return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"
				}))
				t.Cleanup(func() { a.Close(t.Context()) })
			}
			a.maxTurnTokens = 5
			var notices []string
			a.onNotice = func(text string) { notices = append(notices, text) }
			reply, err := a.RunTurn(t.Context(), "inspect")
			require.NoError(t, err)
			require.Equal(t, want, reply)
			require.True(t, a.turnHitLimit)
			require.Contains(t, strings.Join(notices, ""), "per-turn token budget of 5 reached")
		})
	}
}

func TestTurnBudgetGuardsHelpersAndExcludesTaskRollup(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var a *Agent
			if backend == "claude" {
				a, _ = claudeCompletionAgent(t)
			} else {
				setTestHome(t)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodGet {
						_, _ = fmt.Fprint(w, `{"data":[]}`)
						return
					}
					t.Errorf("exhausted helpers must not contact inference: %s %s", r.Method, r.URL.Path)
					http.Error(w, "unexpected request", http.StatusInternalServerError)
				}))
				t.Cleanup(srv.Close)
				a = NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "model", Workspace: t.TempDir()})
				a.modelMetadataLoaded = true
				t.Cleanup(func() { a.Close(t.Context()) })
			}
			a.maxTurnTokens = 10
			ctx, work := a.withTurnWork(t.Context())
			child := &UsageTracker{}
			child.SetRollup(a.usage)
			child.AddUsage(a.Model(), &parallelworks.Usage{PromptTokens: 50_000, TotalTokens: 50_000})
			require.Empty(t, work.budgetMessage())
			a.usage.AddAuxiliaryUsage(a.Model(), &parallelworks.Usage{PromptTokens: 11, TotalTokens: 11})
			_, err := (promptCompleter{agent: a}).Complete(ctx, "", "verify")
			var limit *turnTokenLimitError
			require.ErrorAs(t, err, &limit)
			ok, _, err := (agentHookRunner{agent: a}).RunHookAgent(ctx, "inspect and verify", "inspect and verify")
			require.Error(t, err)
			require.False(t, ok)
			_, err = a.runReviewer(ctx, approval.Request{Tool: "Bash", Args: json.RawMessage(`{"command":"echo test"}`)})
			require.Error(t, err)
		})
	}
}

func TestApprovalReviewerUsageBelongsToOriginOnce(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var a *Agent
			var input, output int64
			if backend == "claude" {
				a, _ = claudeCompletionAgent(t)
				t.Setenv("PW_CLAUDE_REVIEW_TEST", "allow")
				input, output = 4, 2
			} else {
				setTestHome(t)
				a = usageTestAgent(t, NewSessionId(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"outcome\\\":\\\"allow\\\"}\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":10}}\n\ndata: [DONE]\n\n")
				}))
				input, output = 100, 10
				t.Cleanup(func() { a.Close(t.Context()) })
			}
			a.usage.SetLiveContextEstimate(123)
			for range 2 {
				assessment, err := a.runReviewer(t.Context(), approval.Request{Tool: "Bash", Args: json.RawMessage(`{"command":"echo ok"}`)})
				require.NoError(t, err)
				require.Equal(t, "allow", assessment.Outcome)
			}
			gotInput, gotOutput := a.usage.ownSnapshot()
			require.Equal(t, 2*input, gotInput)
			require.Equal(t, 2*output, gotOutput)
			totalInput, totalOutput := a.UsageTokens()
			require.Equal(t, gotInput, totalInput)
			require.Equal(t, gotOutput, totalOutput)
			require.EqualValues(t, 123, a.usage.LiveContextTokens())
			header, _, _, err := LoadSession(a.SessionId())
			require.NoError(t, err)
			require.Len(t, header.usageRecords, 2)
			for _, record := range header.usageRecords {
				require.Equal(t, "approval_review", record.Purpose)
			}
		})
	}
}

func TestVerificationAgentTokenBudget(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var a *Agent
			if backend == "claude" {
				a, _ = claudeCompletionAgent(t)
				t.Setenv("PW_CLAUDE_TOOL_USAGE", `{"input_tokens":30001,"output_tokens":2}`)
				t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"ListDir","input":{}}]`)
			} else {
				setTestHome(t)
				a = usageTestAgent(t, NewSessionId(), sseHandler(func(body string) (int, string) {
					return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"inspect\",\"function\":{\"name\":\"ListDir\",\"arguments\":\"{}\"}}]}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":30001,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"
				}))
				t.Cleanup(func() { a.Close(t.Context()) })
			}
			before := a.snapshotMessages()
			ok, _, err := (agentHookRunner{agent: a}).RunHookAgent(t.Context(), "verify", "verify")
			require.Error(t, err)
			require.False(t, ok)
			require.Equal(t, before, a.snapshotMessages())
			input, output := a.usage.ownSnapshot()
			require.EqualValues(t, 30001, input)
			require.EqualValues(t, 2, output)
			header, _, _, err := LoadSession(a.SessionId())
			require.NoError(t, err)
			require.Len(t, header.usageRecords, 1)
			require.Equal(t, "hook_agent", header.usageRecords[0].Purpose)
		})
	}
}

func TestTurnLimitsSpanPromptlessContinuations(t *testing.T) {
	for _, task := range []bool{false, true} {
		for _, limit := range []string{"steps", "tokens"} {
			t.Run(fmt.Sprintf("task=%t/%s", task, limit), func(t *testing.T) {
				setTestHome(t)
				var target atomic.Pointer[Agent]
				var requests atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var request struct {
						Tools    []any           `json:"tools"`
						Messages json.RawMessage `json:"messages"`
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Error(err)
						return
					}
					n := requests.Add(1)
					if n > 2 {
						t.Error("continuation reset the work limit")
						http.Error(w, "unexpected request", http.StatusBadRequest)
						return
					}
					if n == 1 || limit == "tokens" {
						target.Load().queueUserNote(userNote{text: "continue the same task"})
					}
					if n == 2 && limit == "steps" {
						assert.Empty(t, request.Tools)
						assert.Contains(t, string(request.Messages), limitSummaryInstruction)
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n")
				}))
				t.Cleanup(srv.Close)
				root := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "model", Workspace: t.TempDir(), Mode: permissions.ModeBypass})
				t.Cleanup(func() { root.Close(t.Context()) })
				root.modelMetadataLoaded = true
				a := root
				if task {
					a = root.newChildAgent(root, childSpec{taskId: "limited-task", model: "model", workspace: root.workspace, mode: permissions.ModeBypass})
					t.Cleanup(func() { a.Close(t.Context()) })
				}
				if limit == "steps" {
					a.maxTurns = 1
				} else {
					a.maxTurnTokens = 10
				}
				target.Store(a)
				if task {
					_, err := runChildTurn(root, a, t.Context(), SubagentRequest{ID: "limited-task", Prompt: "inspect"}, taskFromMainMarker, nil)
					require.NoError(t, err)
				} else {
					for event := range a.RunTurnStreaming(t.Context(), "inspect") {
						if event, ok := event.(AgentStreamEvent); ok {
							require.NotEqual(t, "error", event.Type, event.Content)
						}
					}
				}
				require.EqualValues(t, 2, requests.Load())
				require.True(t, a.turnHitLimit)
				require.Equal(t, 2, a.Iterations())
			})
		}
	}
}

// The session's token count includes a Claude Code exchange that hasn't recorded its usage yet.
func TestUsageTokensCountTheRunningClaudeExchange(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	a.usage.AddUsage(a.Model(), &parallelworks.Usage{PromptTokens: 14_626, CompletionTokens: 13, TotalTokens: 14_639})
	_, work := a.withTurnWork(t.Context())

	work.updateInflight(868_000, 9_300)
	in, out := a.UsageTokens()
	require.Equal(t, int64(882_626), in)
	require.Equal(t, int64(9_313), out)
}
