package code

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/internal/testwait"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func TestClaudeSavedPermissionMode(t *testing.T) {
	for _, mode := range []string{"auto", "plan"} {
		t.Run(mode, func(t *testing.T) {
			rig := newClientTestRig(t)
			installClaudeTestBinary(t)
			if err := SaveLastPermissionMode(mode); err != nil {
				t.Fatal(err)
			}
			if err := SaveLastAllocation("team-alloc"); err != nil {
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
			installClaudeTestBinary(t)
			t.Setenv("PW_CLAUDE_REVIEW_TEST", verdict)
			a := NewAgent(AgentConfig{Client: orgSettingsServer(t, http.StatusOK, `{"settings":{}}`), Model: "claude-code/sonnet", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
			defer a.Close(t.Context())
			a.SetInteractiveCallbacks(func(context.Context, string, string, string) ConfirmResult {
				t.Error("auto mode prompted a person")
				return ConfirmResult{}
			}, nil, nil)
			a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "Run the tests"})
			var decisions []serverapi.ToolDecision
			a.currentTools().review.record = func(_ context.Context, d serverapi.ToolDecision) { decisions = append(decisions, d) }
			d, err := a.claudePermission(t.Context(), claudecode.ToolRequest{Name: "Bash", Input: json.RawMessage(`{"command":"go test ./..."}`), ID: "reviewed"})
			if err != nil || (d.Behavior == "allow") != (verdict == "allow") {
				t.Fatalf("decision=%+v error=%v", d, err)
			}
			if len(decisions) != 2 || decisions[0].Status != serverapi.DecisionReviewing {
				t.Fatalf("decisions=%+v", decisions)
			}
			if verdict == "deny" && (!strings.Contains(d.Message, "subscription review") || d.Warning == "" || len(a.ReviewDenials()) != 1) {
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
	if cfg.SystemPrompt != reviewer.fixedSystemPrompt || !strings.Contains(cfg.SystemPrompt, "Read AGENTS.md carefully") || cfg.Instructions != "" || !slices.Equal(cfg.Tools, []string{"Read", "Glob", "Grep", "Bash"}) || cfg.MaxTurns != autoReviewMaxTurns || len(cfg.MCPTools) != 0 {
		t.Fatalf("reviewer configuration lost its restrictions: %+v", cfg)
	}
	for _, req := range []claudecode.ToolRequest{
		{Name: "Write", Input: json.RawMessage(`{"file_path":"file","content":"bad"}`)},
		{Name: "AskUserQuestion", Input: json.RawMessage(`{}`)},
		{Name: claudePlanTool, Input: json.RawMessage(`{"plan":"bad"}`)},
		{Name: "Bash", Input: json.RawMessage(`{"command":"curl https://example.com"}`)},
		{Name: "Bash", Input: json.RawMessage(`{"command":"go test ./..."}`)},
	} {
		d, err := reviewer.claudePermission(t.Context(), req)
		if err != nil || d.Behavior != "deny" {
			t.Fatalf("reviewer allowed %+v: decision=%+v error=%v", req, d, err)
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
			a.currentTools().review.review = func(_ context.Context, req reviewRequest) reviewVerdict {
				called = true
				if req.Tool != "WriteFile" || !strings.Contains(string(req.Args), path) {
					t.Errorf("review request=%+v", req)
				}
				return reviewVerdict{text: "scope denied", warning: "scope review", stop: true}
			}
			input, err := json.Marshal(map[string]string{"file_path": path, "content": "change"})
			if err != nil {
				t.Fatal(err)
			}
			d, err := a.claudePermission(t.Context(), claudecode.ToolRequest{Name: "Write", Input: input, ID: "scope"})
			if err != nil || !called || d.Behavior != "deny" || d.Message != "scope denied" || d.Warning != "scope review" || !d.Stop {
				t.Fatalf("scope review lost its outcome: %+v %v", d, err)
			}
		})
	}
}

func TestClaudeReviewFailureAndDenialLimit(t *testing.T) {
	for _, verdict := range []string{"deny", "invalid"} {
		t.Run(verdict, func(t *testing.T) {
			setTestHome(t)
			installClaudeTestBinary(t)
			t.Setenv("PW_CLAUDE_REVIEW_TEST", verdict)
			a := NewAgent(AgentConfig{Client: orgSettingsServer(t, http.StatusOK, `{"settings":{}}`), Model: "claude-code/sonnet", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
			defer a.Close(t.Context())
			for i := range maxConsecutiveReviewDenials {
				d, err := a.claudePermission(t.Context(), claudecode.ToolRequest{Name: "Bash", Input: json.RawMessage(`{"command":"go test ./..."}`), ID: "reviewed"})
				if err != nil || d.Behavior != "deny" || d.Warning == "" {
					t.Fatalf("review did not fail closed: %+v %v", d, err)
				}
				if verdict == "invalid" && !strings.Contains(d.Message, "review failed") {
					t.Fatalf("failure was reported as a rejection: %+v", d)
				}
				if d.Stop != (verdict == "deny" && i == maxConsecutiveReviewDenials-1) {
					t.Fatalf("review %d: stop=%v", i, d.Stop)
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
	if author.SessionId() == oldID || !strings.Contains(awaitSeededPrompt(t, author), "approved plan") {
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
			installClaudeTestBinary(t)
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "plan"}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			runner := rig.runner(t, ls.id)
			cfg := ls.agent.claudeConfig(t.Context())
			if len(cfg.MCPTools) != 1 || !strings.Contains(cfg.Instructions, claudePlanTool) {
				t.Fatalf("plan tool or instructions missing: %+v", cfg)
			}
			write := claudecode.ToolRequest{Name: "Write", Input: json.RawMessage(`{"file_path":"file.txt","content":"implementation"}`)}
			if d, err := ls.agent.claudePermission(t.Context(), write); err != nil || d.Behavior != "deny" {
				t.Fatalf("implementation permitted before approval: %+v %v", d, err)
			}
			args := json.RawMessage(`{"plan":"# Plan\n\nImplement and test the change."}`)
			if d, err := ls.agent.claudePermission(t.Context(), claudecode.ToolRequest{Name: claudePlanTool, Input: args}); err != nil || d.Behavior != "allow" {
				t.Fatalf("plan tool denied: %+v %v", d, err)
			}
			result := make(chan string, 1)
			go func() {
				text, err := cfg.MCPTools[0].Execute(t.Context(), args)
				if err != nil {
					t.Errorf("plan: %v", err)
				}
				result <- text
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
			if d, err := ls.agent.claudePermission(t.Context(), write); err != nil || (d.Behavior == "allow") != approved {
				t.Fatalf("write after approval: %+v %v", d, err)
			}
		})
	}
}
