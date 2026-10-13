package code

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
	"sync/atomic"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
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
			agent.SetInteractiveCallbacks(func(context.Context, string, string, string) (bool, string) {
				return false, "keep the build dir"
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
			agent.SetInteractiveCallbacks(func(context.Context, string, string, string) (bool, string) {
				prompts.Add(1)
				if tc.note != "" {
					agent.queueUserNote(tc.note)
				}
				return false, tc.feedback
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
					results = append(results, contentText(m.Content))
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
	agent.SetInteractiveCallbacks(func(context.Context, string, string, string) (bool, string) {
		cancel()
		return false, ""
	}, nil, nil)

	if _, err := agent.RunTurn(ctx, "clean up"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want an interrupt", err)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("model requests = %d, want 1", got)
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
