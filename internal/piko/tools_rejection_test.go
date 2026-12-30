package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// A declined call never ran, so no PostToolUse hook fires for it and no hook context dilutes the rejection.
func TestDeclinedCallSkipsToolHooks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook tests need a shell")
	}
	outside := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, call := range []parallelworks.FunctionCall{
		{Name: "Bash", Arguments: `{"command":"rm -rf build"}`},
		{Name: "ReadFile", Arguments: fmt.Sprintf(`{"path":%q}`, outside)},
	} {
		t.Run(call.Name, func(t *testing.T) {
			setTestHome(t)
			ran := filepath.Join(t.TempDir(), "post-tool-use-ran")
			cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{
				"PreToolUse":  {json.RawMessage(`{"hooks":[{"command":"echo '{\"hookSpecificOutput\":{\"hookEventName\":\"PreToolUse\",\"additionalContext\":\"lint before you push\"}}'"}]}`)},
				"PostToolUse": {json.RawMessage(`{"hooks":[{"command":"touch ` + ran + `"}]}`)},
			}}})
			if len(warns) > 0 {
				t.Fatalf("hook config warnings: %v", warns)
			}
			agent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
			agent.AttachHooks(hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: agent.workspace}))
			agent.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer {
				return approval.Answer{DenyMessage: "keep the build dir"}
			}, nil, nil)

			result, err := agent.currentTools().Execute(t.Context(), parallelworks.ToolCall{Function: call})
			if err != nil {
				t.Fatal(err)
			}
			if want := serverapi.RejectedToolUse("keep the build dir"); result.Text != want {
				t.Errorf("result = %q, want %q", result.Text, want)
			}
			if _, err := os.Stat(ran); !os.IsNotExist(err) {
				t.Error("PostToolUse fired for a call that never ran")
			}
		})
	}
}

// An MCP call the reviewer or a person denies doesn't run: the model reads the reason, and so do the PermissionDenied hooks.
func TestADeniedMCPCallDoesNotRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook tests need a shell")
	}
	const reason = "not on a Friday"
	for name, tc := range map[string]struct {
		mode           permissions.Mode
		result, source string
	}{
		"by the reviewer": {mode: permissions.ModeAuto, result: reason, source: "auto"},
		"by a person":     {mode: permissions.ModeAcceptEdits, result: serverapi.RejectedToolUse(reason), source: "user"},
	} {
		t.Run(name, func(t *testing.T) {
			ran := false
			registry := NewToolRegistry(ToolRegistryConfig{
				Workspace:  t.TempDir(),
				Engine:     permissions.NewEngine(tc.mode, nil),
				AutoReview: func(context.Context, approval.Request) approval.Verdict { return approval.Verdict{Text: reason} },
				ConfirmDangerous: func(context.Context, string, string, string) approval.Answer {
					return approval.Answer{DenyMessage: reason}
				},
				ExtraTools: []ToolImpl{stubTool{name: "mcp__srv__write", run: func(context.Context) (string, error) {
					ran = true
					return "ok", nil
				}}},
			})
			denied := filepath.Join(t.TempDir(), "denied.json")
			cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{"PermissionDenied": {commandHook(t, "cat > '"+denied+"'")}}}})
			if len(warns) > 0 {
				t.Fatalf("hook config warnings: %v", warns)
			}
			registry.hooks = hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: registry.workspace})

			result, err := registry.Execute(t.Context(), toolCall("w", "mcp__srv__write"))
			if err != nil {
				t.Fatal(err)
			}
			if ran || result.Text != tc.result {
				t.Errorf("the call ran: %v, result = %q; want it denied with %q", ran, result.Text, tc.result)
			}
			registry.hooks.Shutdown(10 * time.Second)
			data, err := os.ReadFile(denied)
			if err != nil {
				t.Fatalf("PermissionDenied never fired: %v", err)
			}
			var heard struct {
				Reason       string `json:"reason"`
				DenialSource string `json:"denial_source"`
			}
			if err := json.Unmarshal(data, &heard); err != nil || heard.Reason != reason || heard.DenialSource != tc.source {
				t.Errorf("PermissionDenied = %s (%v), want the reason %q from %q", data, err, reason, tc.source)
			}
		})
	}
}

// A rejection with nothing to go on stops the turn: no further model call, and the batch's later calls are rejected unasked.
func TestBareRejectionStopsTheTurn(t *testing.T) {
	cases := []struct {
		name, feedback, note string
		subagent             bool
		requests, prompts    int32
	}{
		{name: "no feedback", requests: 1, prompts: 1},
		{name: "with feedback", feedback: "keep the build dir", requests: 2, prompts: 2},
		{name: "no feedback, but a note sent mid-turn", note: "check the tests first", requests: 2, prompts: 1},
		{name: "a subagent's, no feedback", subagent: true, requests: 2, prompts: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent, requests := rejectionTurnAgent(t)
			if tc.subagent {
				agent = agent.newChildAgent(agent, childSpec{
					taskId: "task-1", model: "m", workspace: agent.workspace,
					mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeBypass,
				})
			}
			var prompts atomic.Int32
			agent.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer {
				prompts.Add(1)
				if tc.note != "" {
					agent.queueUserNote(userNote{text: tc.note})
				}
				return approval.Answer{DenyMessage: tc.feedback}
			}, nil, nil)

			if _, err := agent.RunTurn(t.Context(), "clean up"); err != nil {
				t.Fatal(err)
			}
			if got := requests.Load(); got != tc.requests {
				t.Errorf("model requests = %d, want %d", got, tc.requests)
			}
			if got := prompts.Load(); got != tc.prompts {
				t.Errorf("prompts = %d, want %d", got, tc.prompts)
			}
			want := serverapi.RejectedToolUse(tc.feedback)
			if tc.subagent {
				want = serverapi.SubagentRejectedToolUse(tc.feedback)
			}
			var results []string
			for _, m := range agent.messages {
				if m.Role == "tool" {
					results = append(results, chatcontent.Text(m.Content))
				}
			}
			if len(results) != 2 || results[0] != want || results[1] != want {
				t.Errorf("tool results = %q, want both %q", results, want)
			}
		})
	}
}

// ctrl+c at a permission prompt also denies it with nothing to go on; the turn still ends as an interrupt.
func TestInterruptAtThePromptStaysAnInterrupt(t *testing.T) {
	agent, requests := rejectionTurnAgent(t)
	ctx, cancel := context.WithCancel(t.Context())
	agent.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer {
		cancel()
		return approval.Answer{}
	}, nil, nil)

	if _, err := agent.RunTurn(ctx, "clean up"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want an interrupt", err)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("model requests = %d, want 1", got)
	}
}

// A prompt the daemon's stop takes down is no decline, even before the stop reaches the call's context, as it does only after the turn's Done closes.
func TestAPromptTheTurnsStopTookDownIsNoDecline(t *testing.T) {
	setTestHome(t)
	turn, stop := context.WithCancelCause(t.Context())
	events := make(chan any, 1)
	registry := NewToolRegistry(ToolRegistryConfig{
		Workspace:        t.TempDir(),
		Engine:           permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: turnConfirmFunc(turn, events, ignoreAnswer),
	})
	go func() {
		<-events
		stop(errDaemonStopped)
	}()

	result, err := registry.Execute(t.Context(), parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "Bash", Arguments: `{"command":"rm -rf build"}`}})
	if err != nil {
		t.Fatal(err)
	}
	if want := errDaemonStopped.NotRun("Bash"); result.Text != want || !result.notRun {
		t.Errorf("result = %q (not run %v), want %q", result.Text, result.notRun, want)
	}
}

// A call that reaches its prompt as the daemon stops the turn is cut short too: nobody is left to ask, let alone to decline.
func TestACallThatAsksAsItsTurnIsStoppedIsNoDecline(t *testing.T) {
	setTestHome(t)
	turn, stop := context.WithCancelCause(t.Context())
	registry := NewToolRegistry(ToolRegistryConfig{
		Workspace: t.TempDir(),
		Engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: func(ctx context.Context, tool, command, reason string) approval.Answer {
			stop(errDaemonStopped)
			// The prompt names the stop itself when it sees the turn's end first, so here it sees only the call's.
			return turnConfirmFunc(t.Context(), make(chan any), ignoreAnswer)(ctx, tool, command, reason)
		},
		ExtraTools: []ToolImpl{recordingMCPTool{}},
	})

	result, err := registry.Execute(turn, parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "mcp__srv__write", Arguments: `{}`}})
	if err != nil {
		t.Fatal(err)
	}
	if want := errDaemonStopped.NotRun("mcp__srv__write"); result.Text != want {
		t.Errorf("result = %q, want %q", result.Text, want)
	}
}

// A running call cut short says what cut it, not that its tool failed.
func TestARunningCallCutShortSaysWhatCutIt(t *testing.T) {
	setTestHome(t)
	for name, tc := range map[string]struct {
		cause error
		want  string
	}{
		"a call alongside stopped the turn": {cause: turnstop.ErrCallWithdrawn, want: serverapi.UserInterruptedTool("Wait")},
		"the turn ran out of time":          {cause: context.DeadlineExceeded, want: "Error: Wait did not finish: the turn ran out of time."},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cut := context.WithCancelCause(t.Context())
			registry := NewToolRegistry(ToolRegistryConfig{
				Workspace: t.TempDir(),
				Engine:    permissions.NewEngine(permissions.ModeBypass, nil),
				ExtraTools: []ToolImpl{stubTool{name: "Wait", run: func(ctx context.Context) (string, error) {
					cut(tc.cause)
					<-ctx.Done()
					return "", ctx.Err()
				}}},
			})

			result, err := registry.Execute(ctx, toolCall("w", "Wait"))
			if err != nil {
				t.Fatal(err)
			}
			if result.Text != tc.want {
				t.Errorf("result = %q, want %q", result.Text, tc.want)
			}
		})
	}
}

// A bare no stops the turn, which takes down the prompt of the call alongside: the hooks hear of the one denial somebody made.
func TestAPromptWithdrawnByAnothersDeclineIsNoDenial(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook tests need a shell")
	}
	var calls []string
	for i, id := range []string{"declined", "withdrawn"} {
		args, err := json.Marshal(fmt.Sprintf(`{"path":%q}`, filepath.Join(t.TempDir(), "notes.txt")))
		if err != nil {
			t.Fatal(err)
		}
		calls = append(calls, fmt.Sprintf(`{"index":%d,"id":%q,"function":{"name":"ReadFile","arguments":%s}}`, i, id, args))
	}
	var asked atomic.Bool
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		if !strings.Contains(body, "read both notes") || asked.Swap(true) {
			return http.StatusOK, sseText("ok")
		}
		return http.StatusOK, `data: {"choices":[{"delta":{"tool_calls":[` + strings.Join(calls, ",") + `]}}]}` + "\n\ndata: [DONE]\n\n"
	}))
	t.Cleanup(srv.Close)
	rig := newClientTestRigWithModel(t, srv.URL)
	ls := rig.server.get(rig.newSession(t))
	suppressAutoName(ls.agent)
	denials := filepath.Join(t.TempDir(), "denials")
	attachTestHooks(t, ls, rig.ws, map[string][]json.RawMessage{"PermissionDenied": {commandHook(t, "cat >> "+denials)}})

	if _, err := ls.submit(turnPrompt{text: "read both notes", turnId: newTurnId()}); err != nil {
		t.Fatal(err)
	}
	testwait.Within(t, 10*time.Second, "both calls to ask", func() bool { return len(ls.pendingApprovals()) == 2 })
	for _, pending := range ls.pendingApprovals() {
		if pending.CallId == "declined" {
			if _, err := ls.answerApproval(pending.Id, serverapi.ApprovalAnswer{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	awaitTurnsSettled(t, ls)
	if left := ls.pendingApprovals(); len(left) != 0 {
		t.Errorf("still asking %+v once the turn stopped", left)
	}
	ls.agent.Hooks().Shutdown(10 * time.Second)
	heard, err := os.ReadFile(denials)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(heard); !strings.Contains(got, `"declined"`) || strings.Contains(got, `"withdrawn"`) {
		t.Errorf("PermissionDenied hooks heard %q, want the declined call alone", got)
	}
}

// rejectionTurnAgent's model asks for two shell commands, then answers in text.
func rejectionTurnAgent(t *testing.T) (*Agent, *atomic.Int32) {
	t.Helper()
	setTestHome(t)
	requests := &atomic.Int32{}
	srv := httptest.NewServer(sseHandler(func(string) (int, string) {
		if requests.Add(1) == 1 {
			return http.StatusOK, sseBashCall("rm -rf build", "rm -rf dist")
		}
		return http.StatusOK, sseText("ok")
	}))
	t.Cleanup(srv.Close)
	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "m", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	agent.modelMetadataLoaded = true
	return agent, requests
}

func TestUnattendedDenialIsNotTheUsers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook tests need a shell")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name       string
		call       parallelworks.FunctionCall
		preToolUse string
		what       string
	}{
		{name: "a shell command", call: parallelworks.FunctionCall{Name: "Bash", Arguments: `{"command":"rm -rf build"}`}, what: "rm -rf build (recursive or forced deletion with rm)"},
		{name: "a read outside the workspace", call: parallelworks.FunctionCall{Name: "ReadFile", Arguments: fmt.Sprintf(`{"path":%q}`, outside)}, what: "ReadFile " + outside + " (" + outsideFileConfirmReason + ")"},
		{
			name:       "a hook's ask",
			call:       parallelworks.FunctionCall{Name: "Bash", Arguments: `{"command":"ls"}`},
			preToolUse: `echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask","permissionDecisionReason":"check with the team"}}'`,
			what:       "ls (check with the team)",
		},
	}
	for _, tc := range cases {
		for _, subagent := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, subagent %v", tc.name, subagent), func(t *testing.T) {
				setTestHome(t)
				denied := filepath.Join(t.TempDir(), "denied.json")
				layer := map[string][]json.RawMessage{"PermissionDenied": {commandHook(t, "cat > "+denied)}}
				if tc.preToolUse != "" {
					layer["PreToolUse"] = []json.RawMessage{commandHook(t, tc.preToolUse)}
				}
				cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: layer}})
				if len(warns) > 0 {
					t.Fatalf("hook config warnings: %v", warns)
				}
				agent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
				engine := hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: agent.workspace})
				agent.AttachHooks(engine)
				if subagent {
					agent = agent.newChildAgent(agent, childSpec{
						taskId: "task-1", model: "m", workspace: agent.workspace,
						mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeBypass,
					})
				}
				agent.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer {
					return approval.Answer{Unattended: true}
				}, nil, nil)

				result, err := agent.currentTools().Execute(t.Context(), parallelworks.ToolCall{Function: tc.call})
				if err != nil {
					t.Fatal(err)
				}
				if want := serverapi.UnattendedToolUse(tc.what); result.Text != want {
					t.Errorf("result = %q, want %q", result.Text, want)
				}
				engine.Shutdown(10 * time.Second)
				var payload struct {
					Reason       string `json:"reason"`
					DenialSource string `json:"denial_source"`
				}
				data, err := os.ReadFile(denied)
				if err != nil {
					t.Fatalf("PermissionDenied never fired: %v", err)
				}
				if err := json.Unmarshal(data, &payload); err != nil {
					t.Fatal(err)
				}
				if payload.DenialSource != "unattended" || payload.Reason != unattendedDenialReason {
					t.Errorf("PermissionDenied = %+v, want an automatic denial", payload)
				}
			})
		}
	}
}

func commandHook(t *testing.T, command string) json.RawMessage {
	t.Helper()
	hook, err := json.Marshal(map[string]any{"hooks": []map[string]string{{"command": command}}})
	if err != nil {
		t.Fatal(err)
	}
	return hook
}

// An automatic denial isn't the user's answer, so the turn goes on and every call that needs approval is denied the same way.
func TestUnattendedDenialKeepsTheTurnGoing(t *testing.T) {
	agent, requests := rejectionTurnAgent(t)
	var prompts atomic.Int32
	agent.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer {
		prompts.Add(1)
		return approval.Answer{Unattended: true}
	}, nil, nil)

	if _, err := agent.RunTurn(t.Context(), "clean up"); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("model requests = %d, want 2", got)
	}
	if got := prompts.Load(); got != 2 {
		t.Errorf("prompts = %d, want 2", got)
	}
	var results []string
	for _, m := range agent.messages {
		if m.Role == "tool" {
			results = append(results, chatcontent.Text(m.Content))
		}
	}
	want := []string{serverapi.UnattendedToolUse("rm -rf build (recursive or forced deletion with rm)"), serverapi.UnattendedToolUse("rm -rf dist (recursive or forced deletion with rm)")}
	if !slices.Equal(results, want) {
		t.Errorf("tool results = %q, want %q", results, want)
	}
}

func TestNoOneToAskDeniesAutomatically(t *testing.T) {
	t.Run("an agent with no prompt", func(t *testing.T) {
		setTestHome(t)
		agent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
		agent.SetInteractiveCallbacks(nil, nil, nil)
		result, err := agent.currentTools().Execute(t.Context(), parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "Bash", Arguments: `{"command":"rm -rf build"}`}})
		if err != nil {
			t.Fatal(err)
		}
		if want := serverapi.UnattendedToolUse("rm -rf build (recursive or forced deletion with rm)"); result.Text != want {
			t.Errorf("result = %q, want %q", result.Text, want)
		}
	})
	t.Run("a hook's ask with no prompt", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("hook tests need a shell")
		}
		cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{
			"PreToolUse": {commandHook(t, `echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask"}}'`)},
		}}})
		if len(warns) > 0 {
			t.Fatalf("hook config warnings: %v", warns)
		}
		ws := t.TempDir()
		registry := NewToolRegistry(ToolRegistryConfig{Workspace: ws, Engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil)})
		registry.hooks = hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: ws})
		result, err := registry.Execute(t.Context(), parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "Bash", Arguments: `{"command":"ls"}`}})
		if err != nil {
			t.Fatal(err)
		}
		if want := serverapi.UnattendedToolUse("ls (requested by PreToolUse hook)"); result.Text != want {
			t.Errorf("result = %q, want %q", result.Text, want)
		}
	})
}

// The call already holds its input, so an automatic denial names it without repeating all of it.
func TestUnattendedDenialClipsALongCall(t *testing.T) {
	registry := NewToolRegistry(ToolRegistryConfig{
		Workspace: t.TempDir(),
		Engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: func(context.Context, string, string, string) approval.Answer {
			return approval.Answer{Unattended: true}
		},
		ExtraTools: []ToolImpl{recordingMCPTool{}},
	})
	body := strings.Repeat("x", 2*approval.MaxActionRunes)
	call := parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "mcp__srv__write", Arguments: `{"body":"` + body + `"}`}}
	result, err := registry.Execute(t.Context(), call)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(result.Text, body) || !strings.HasSuffix(result.Text, "... (MCP tool)") {
		t.Errorf("the denial repeats the whole call (%d bytes)", len(result.Text))
	}
}
