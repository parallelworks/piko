package piko

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestClaudeSavedPermissionMode(t *testing.T) {
	for _, mode := range []string{"auto", "plan"} {
		t.Run(mode, func(t *testing.T) {
			rig := newClientTestRig(t)
			installClaudeTestBinary(t)
			if err := settings.SaveCodePermissionMode(mode); err != nil {
				t.Fatal(err)
			}
			if err := settings.SaveCodeAllocation("team-alloc"); err != nil {
				t.Fatal(err)
			}
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			if ls.agent.PermissionModeString() != mode || ls.agent.Allocation() != "" {
				t.Fatalf("mode=%s allocation=%q", ls.agent.PermissionModeString(), ls.agent.Allocation())
			}
			if _, err := ls.agent.RunTurn(t.Context(), "Inspect the repository"); err != nil {
				t.Fatal(err)
			}
			for _, next := range []string{"auto", "plan", "accept-edits"} {
				if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{PermissionMode: new(next)}, false); err != nil {
					t.Fatal(err)
				}
				if ls.agent.PermissionModeString() != next {
					t.Fatalf("mode=%s, want %s", ls.agent.PermissionModeString(), next)
				}
			}
			resp, err := newDaemonConn(rig.dial).planCommand(t.Context(), ls.id, "", "")
			if err != nil || resp.PermissionMode != "plan" {
				t.Fatalf("/plan=%+v error=%v", resp, err)
			}
		})
	}
}

func TestClaudeAutoReviewer(t *testing.T) {
	for _, verdict := range []string{"allow", "deny"} {
		t.Run(verdict, func(t *testing.T) {
			setTestHome(t)
			writeUserCode(t, `{"sandbox":{"enabled":false}}`)
			installClaudeTestBinary(t)
			t.Setenv("PW_CLAUDE_REVIEW_TEST", verdict)
			a := NewAgent(AgentConfig{Client: orgSettingsServer(t, http.StatusOK, `{"settings":{}}`), Model: "claude-code/sonnet", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
			defer a.Close(t.Context())
			a.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer {
				t.Error("auto mode prompted a person")
				return approval.Answer{}
			}, nil, nil)
			a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "Run the tests"})
			var decisions []serverapi.ToolDecision
			a.currentTools().review.Record = func(_ context.Context, d serverapi.ToolDecision) { decisions = append(decisions, d) }
			d, outcome := executeClaudeTestCall(t, a, "Bash", `{"command":"printf hi > reviewed.txt"}`)
			_, statErr := os.Stat(filepath.Join(a.workspace, "reviewed.txt"))
			if (statErr == nil) != (verdict == "allow") {
				t.Fatalf("result=%+v", d)
			}
			if len(decisions) != 2 || decisions[0].Status != serverapi.DecisionReviewing {
				t.Fatalf("decisions=%+v", decisions)
			}
			if verdict == "deny" && (!strings.Contains(d.Text, "subscription review") || len(outcome.warnings) == 0 || len(a.ReviewDenials()) != 1) {
				t.Fatalf("denial lost the review result: %+v", d)
			}
		})
	}
}

func TestClaudeReviewerRestrictions(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Client: orgSettingsServer(t, http.StatusOK, `{"settings":{}}`), Model: "claude-code/sonnet", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
	defer a.Close(t.Context())
	reviewer := a.newReviewer("Read AGENTS.md carefully")
	defer reviewer.Close(t.Context())
	cfg := reviewer.claudeConfig(t.Context())
	var names []string
	for _, tool := range cfg.MCPTools {
		names = append(names, tool.Name)
	}
	if cfg.SystemPrompt != reviewer.fixedSystemPrompt || !strings.Contains(cfg.SystemPrompt, "Read AGENTS.md carefully") || cfg.Instructions != claudeToolInstructions || !slices.Equal(names, []string{"Bash", "GlobSearch", "GrepSearch", "ReadFile"}) || cfg.MaxTurns != autoReviewMaxTurns || len(cfg.Tools) != 0 {
		t.Fatalf("reviewer configuration lost its restrictions: %+v", cfg)
	}
	for _, req := range []claudecode.ToolRequest{
		{Name: claudecode.ToolPrefix + "WriteFile", Input: json.RawMessage(`{"path":"file","content":"bad"}`)},
		{Name: claudecode.ToolPrefix + "AskUserQuestion", Input: json.RawMessage(`{}`)},
		{Name: claudePlanTool, Input: json.RawMessage(`{"plan":"bad"}`)},
	} {
		d, err := reviewer.claudePermission(t.Context(), req)
		if err != nil || d.Behavior != "deny" {
			t.Fatalf("reviewer allowed %+v: decision=%+v error=%v", req, d, err)
		}
	}
	for _, command := range []string{"curl https://example.com", "go test ./..."} {
		args, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		result := executeClaudeTestTool(t, reviewer, "Bash", string(args))
		if !strings.HasPrefix(result.Text, "Error:") {
			t.Fatalf("reviewer executed %q: %+v", command, result)
		}
	}
}

func TestClaudeAutoScopeReview(t *testing.T) {
	for _, path := range []string{".agents/settings.json", "/outside/file.txt"} {
		t.Run(path, func(t *testing.T) {
			setTestHome(t)
			a := NewAgent(AgentConfig{Client: orgSettingsServer(t, http.StatusOK, `{"settings":{}}`), Model: "claude-code/sonnet", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
			defer a.Close(t.Context())
			called := false
			a.currentTools().review.Review = func(_ context.Context, req approval.Request) approval.Verdict {
				called = true
				if req.Tool != "WriteFile" || !strings.Contains(string(req.Args), path) {
					t.Errorf("review request=%+v", req)
				}
				return approval.Verdict{Text: "scope denied", Warning: "scope review", Stop: true}
			}
			input, err := json.Marshal(map[string]string{"path": path, "content": "change"})
			if err != nil {
				t.Fatal(err)
			}
			d, outcome := executeClaudeTestCall(t, a, "WriteFile", string(input))
			if !called || !strings.Contains(d.Text, "scope denied") || strings.Join(outcome.warnings, "\n") != "scope review" || !d.EndTurn {
				t.Fatalf("scope review lost its outcome: %+v", d)
			}
		})
	}
}

func TestClaudeReviewFailureAndDenialLimit(t *testing.T) {
	for _, verdict := range []string{"deny", "invalid"} {
		t.Run(verdict, func(t *testing.T) {
			setTestHome(t)
			writeUserCode(t, `{"sandbox":{"enabled":false}}`)
			installClaudeTestBinary(t)
			t.Setenv("PW_CLAUDE_REVIEW_TEST", verdict)
			a := NewAgent(AgentConfig{Client: orgSettingsServer(t, http.StatusOK, `{"settings":{}}`), Model: "claude-code/sonnet", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
			defer a.Close(t.Context())
			for i := range maxConsecutiveReviewDenials {
				d, outcome := executeClaudeTestCall(t, a, "Bash", `{"command":"printf hi > reviewed.txt"}`)
				_, statErr := os.Stat(filepath.Join(a.workspace, "reviewed.txt"))
				if !os.IsNotExist(statErr) || len(outcome.warnings) == 0 {
					t.Fatalf("review did not fail closed: %+v", d)
				}
				if verdict == "invalid" && !strings.Contains(d.Text, "review failed") {
					t.Fatalf("failure was reported as a rejection: %+v", d)
				}
				if d.EndTurn != (verdict == "deny" && i == maxConsecutiveReviewDenials-1) {
					t.Fatalf("review %d: stop=%v", i, d.EndTurn)
				}
			}
		})
	}
}

func TestClaudePlanRestart(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "plan"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ls.agent.RunTurn(t.Context(), "Plan the change"); err != nil {
		t.Fatal(err)
	}
	oldID, oldClaudeID := ls.id, headerCopy(ls.agent).ClaudeSessionID
	author := rig.runner(t, ls.id)
	watcher := rig.runner(t, ls.id)
	approvePlanForRestart(t, ls, author, "# Plan\n\nBuild the thing.", "auto")
	awaitUI[tui.SessionClearedMsg](t, watcher)
	awaitUI[tui.SessionClearedMsg](t, author)
	if author.SessionId() == oldID || !strings.Contains(awaitSeededPrompt(t, ls, author), "approved plan") {
		t.Fatal("plan did not restart in a fresh conversation")
	}
	testwait.Within(t, 10*time.Second, "a fresh Claude session", func() bool {
		header := headerCopy(ls.agent)
		return header.ClaudeSessionID != "" && header.ClaudeSessionID != oldClaudeID
	})
	if ls.agent.PermissionModeString() != "auto" {
		t.Fatalf("mode=%s", ls.agent.PermissionModeString())
	}
}

func TestClaudePlanWorkflow(t *testing.T) {
	installClaudeTestBinary(t)
	for _, approved := range []bool{false, true} {
		t.Run(map[bool]string{false: "feedback", true: "approve"}[approved], func(t *testing.T) {
			rig := newClientTestRig(t)
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "plan"}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			runner := rig.runner(t, ls.id)
			cfg := ls.agent.claudeConfig(t.Context())
			if len(cfg.MCPTools) == 0 || !strings.Contains(cfg.Instructions, claudePlanTool) {
				t.Fatalf("plan tool or instructions missing: %+v", cfg)
			}
			if result := executeClaudeTestTool(t, ls.agent, "WriteFile", `{"path":"file.txt","content":"implementation"}`); !strings.HasPrefix(result.Text, "Error:") {
				t.Fatalf("implementation permitted before approval: %+v", result)
			}
			args := json.RawMessage(`{"plan":"# Plan\n\nImplement and test the change."}`)
			if d, err := ls.agent.claudePermission(t.Context(), claudecode.ToolRequest{Name: claudePlanTool, Input: args}); err != nil || d.Behavior != "allow" {
				t.Fatalf("plan tool denied: %+v %v", d, err)
			}
			result := make(chan string, 1)
			planTool := findClaudeTestTool(t, cfg, "ExitPlanMode")
			go func() {
				out, err := planTool.Execute(t.Context(), claudecode.ToolRequest{ID: "plan", Input: args})
				if err != nil {
					t.Errorf("plan: %v", err)
				}
				result <- out.Text
			}()
			prompt := awaitUI[tui.PlanRequestMsg](t, runner)
			body, err := os.ReadFile(prompt.Path)
			if err != nil || !strings.Contains(string(body), "Implement and test") {
				t.Fatalf("plan was not saved before approval: %q %v", body, err)
			}
			prompt.Response <- tui.PlanDecision{Approved: approved, Mode: "auto", Feedback: "cover resume too"}
			select {
			case text := <-result:
				if !strings.Contains(text, "cover resume too") {
					t.Fatalf("feedback lost: %s", text)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("plan tool did not return")
			}
			want := "plan"
			if approved {
				want = "auto"
			}
			if ls.agent.PermissionModeString() != want {
				t.Fatalf("mode=%s, want %s", ls.agent.PermissionModeString(), want)
			}
			if result := executeClaudeTestTool(t, ls.agent, "WriteFile", `{"path":"file.txt","content":"implementation"}`); (!strings.HasPrefix(result.Text, "Error:")) != approved {
				t.Fatalf("write after approval: %+v", result)
			}
		})
	}
}
