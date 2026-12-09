package code

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/fakeclaude"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

func TestClaudeBackendModels(t *testing.T) {
	for _, tt := range []struct {
		backend, model string
		resume         bool
		want           string
		fails          bool
	}{
		{"claude-code", "", false, "claude-code/default", false},
		{"claude-code", "sonnet", false, "claude-code/sonnet", false},
		{"claude-code", "claude-code/opus", false, "claude-code/opus", false},
		{"claude-code", "", true, "", false},
		{"native", "owner:provider/model", false, "owner:provider/model", false},
		{"native", "", true, "", false},
		{"unknown", "", false, "", true},
		{"native", "claude-code/opus", false, "", true},
		{"claude-code", "org:provider/model", false, "", true},
		{"claude-code", "claude-code/", false, "", true},
	} {
		t.Run(tt.backend+tt.model, func(t *testing.T) {
			got, err := backendModel(tt.backend, tt.model, tt.resume)
			if (err != nil) != tt.fails || got != tt.want {
				t.Fatalf("model=%q error=%v", got, err)
			}
		})
	}
}

func TestClaudePermissions(t *testing.T) {
	setTestHome(t)
	installClaudeTestBinary(t)
	for _, tt := range []struct {
		name                     string
		mode                     permissions.Mode
		tool, input              string
		remote, confirm, allowed bool
	}{
		{"edit", permissions.ModeAcceptEdits, "WriteFile", `{"path":"file.txt","content":"ok"}`, false, false, true},
		{"read-only edit", permissions.ModeReadOnly, "WriteFile", `{"path":"file.txt","content":"ok"}`, false, true, false},
		{"shell declined", permissions.ModeAcceptEdits, "Bash", `{"command":"printf shell-ok"}`, false, false, false},
		{"shell approved", permissions.ModeAcceptEdits, "Bash", `{"command":"printf shell-ok"}`, false, true, true},
		{"remote ignores allowlist", permissions.ModeAcceptEdits, "Bash", `{"command":"printf shell-ok"}`, true, false, false},
		{"remote auto stays within ceiling", permissions.ModeAuto, "Bash", `{"command":"printf shell-ok"}`, true, false, false},
		{"background shell", permissions.ModeBypass, "Bash", `{"command":"printf shell-ok","run_in_background":true}`, false, true, true},
		{"outside declined", permissions.ModeAcceptEdits, "ReadFile", `{"path":"/outside/file"}`, false, false, false},
		{"configuration declined", permissions.ModeAcceptEdits, "WriteFile", `{"path":".agents/settings.json","content":"{}"}`, false, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := NewAgent(AgentConfig{Model: "claude-code/default", Workspace: t.TempDir(), Mode: tt.mode, Rules: []permissions.Rule{{Raw: "Bash(printf *)", Source: permissions.SourceUser}}})
			defer a.Close(t.Context())
			a.engine.SetRemoteTurn(tt.remote)
			a.engine.SetRemoteCeiling(permissions.ModeAcceptEdits)
			a.SetInteractiveCallbacks(func(context.Context, string, string, string) ConfirmResult { return ConfirmResult{Allowed: tt.confirm} }, nil, nil)
			if tt.name != "remote ignores allowlist" {
				a.engine.SetRules(nil)
			}
			result, outcome := executeClaudeTestCall(t, a, tt.tool, tt.input)
			if (!outcome.stopsTurn && !strings.HasPrefix(result.Text, "Error:")) != tt.allowed {
				t.Fatalf("allowed=%v result=%+v", tt.allowed, result)
			}
		})
	}
}

func executeClaudeTestTool(t *testing.T, agent *Agent, name, args string) claudecode.ToolResult {
	t.Helper()
	result, _ := executeClaudeTestCall(t, agent, name, args)
	return result
}

func executeClaudeTestCall(t *testing.T, agent *Agent, name, args string) (claudecode.ToolResult, toolCallOutcome) {
	t.Helper()
	var outcome toolCallOutcome
	cfg := agent.claudeConfigWithTools(t.Context(), func(_ claudecode.ToolRequest, result toolCallOutcome) { outcome = result }, nil)
	tool := findClaudeTestTool(t, cfg, name)
	request := claudecode.ToolRequest{Name: claudecode.ToolPrefix + name, ID: "test-call", Input: json.RawMessage(args)}
	decision, err := agent.claudePermission(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, "allow", decision.Behavior)
	result, err := tool.Execute(t.Context(), request)
	require.NoError(t, err)
	return result, outcome
}

func findClaudeTestTool(t *testing.T, cfg claudecode.Config, name string) claudecode.Tool {
	t.Helper()
	for _, tool := range cfg.MCPTools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q is not advertised", name)
	return claudecode.Tool{}
}

func TestClaudeQuestion(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Model: "claude-code/default", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	defer a.Close(t.Context())
	asked := 0
	a.SetInteractiveCallbacks(nil, func(_ context.Context, questions []serverapi.AskQuestion) (AskAnswer, error) {
		asked++
		if len(questions) != 2 || questions[0].Question != "Which?" || questions[0].Header != "Choice" || len(questions[0].Options) != 2 || !questions[1].MultiSelect {
			t.Fatalf("questions=%+v", questions)
		}
		return AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: "Which?", Picked: []string{"Beta"}}, {Question: "Checks?", Picked: []string{"Lint", "Test"}}}}, nil
	}, nil)
	result := executeClaudeTestTool(t, a, "AskUserQuestion", `{"questions":[`+
		`{"question":"Which?","header":"Choice","options":[{"label":"Alpha"},{"label":"Beta"}]},`+
		`{"question":"Checks?","header":"Checks","multiSelect":true,"options":[{"label":"Lint"},{"label":"Test"}]}]}`)
	require.Contains(t, result.Text, "Beta")
	require.Contains(t, result.Text, "Lint, Test")
	require.Equal(t, 1, asked)
	require.Len(t, a.decisions.snapshot()["test-call"].Answers, 2)
}

func TestClaudeQuestionSendsWhatWasAnswered(t *testing.T) {
	beta := serverapi.AskQuestionAnswer{Question: "Which?", Picked: []string{"Beta"}}
	blank := serverapi.AskQuestionAnswer{Question: "When?"}
	for _, tc := range []struct {
		name   string
		answer AskAnswer
		want   string
	}{
		{"one left blank", AskAnswer{Answers: []serverapi.AskQuestionAnswer{beta, blank}}, `"Which?"="Beta"`},
		{"none answered", AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: "Which?"}, blank}}, "The user did not answer the questions."},
		{"chat", AskAnswer{Answers: []serverapi.AskQuestionAnswer{beta, blank}, Chat: true}, serverapi.AskChatResultPrefix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			a := NewAgent(AgentConfig{Model: "claude-code/default", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
			defer a.Close(t.Context())
			a.SetInteractiveCallbacks(nil, func(context.Context, []serverapi.AskQuestion) (AskAnswer, error) { return tc.answer, nil }, nil)
			result := executeClaudeTestTool(t, a, "AskUserQuestion", `{"questions":[`+
				`{"question":"Which?","options":[{"label":"Alpha"},{"label":"Beta"}]},{"question":"When?"}]}`)
			require.Contains(t, result.Text, tc.want)
		})
	}
}

func TestClaudeCapabilityGuards(t *testing.T) {
	installClaudeTestBinary(t)
	rig := newClientTestRig(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "accept-edits"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Allocation: new("budget")}, false); err == nil {
		t.Fatal("accepted a platform allocation for a Claude subscription")
	}
	if _, err := ls.agent.HandleSlashCommand(t.Context(), "model", "owner:provider/model"); err != nil {
		t.Fatal(err)
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("claude-code/sonnet")}, false); err != nil {
		t.Fatal(err)
	}
	if ls.agent.Model() != "claude-code/sonnet" {
		t.Fatalf("model=%q", ls.agent.Model())
	}
}

func TestClaudeDaemonResume(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	id := NewSessionId()
	ls, err := rig.server.createSession(id, serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "accept-edits"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	for range ls.agent.RunTurnStreaming(t.Context(), "hello") {
	}
	header, messages, _, err := LoadSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if header.ClaudeSessionID == "" || len(messages) != 2 {
		t.Fatalf("header=%+v messages=%v", header, messages)
	}
	externalID := header.ClaudeSessionID
	rig.server.shutdownAll("other")
	s := newAppServer(t.Context(), rig.sdk, "test")
	defer s.shutdownAll("other")
	resumed, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: rig.ws}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	for range resumed.agent.RunTurnStreaming(t.Context(), "again") {
	}
	header, messages, _, err = LoadSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if header.ClaudeSessionID != externalID || len(messages) != 4 || fmt.Sprint(messages[3].Content) != "resumed" {
		t.Fatalf("id=%q messages=%+v", header.ClaudeSessionID, messages)
	}
}

func TestClaudeDaemonTurnsResumeTheNativeSession(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	runner := rig.runner(t, ls.id)
	var ids []string
	for _, prompt := range []string{"first", "second"} {
		if _, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), prompt, nil)); done == nil {
			t.Fatalf("turn %q did not finish", prompt)
		}
		ids = append(ids, headerCopy(ls.agent).ClaudeSessionID)
		if messages := ls.agent.snapshotMessages(); messageTurnEnd(messages[len(messages)-1]) == nil {
			t.Fatalf("turn %q did not record its end", prompt)
		}
	}
	if ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("native sessions = %q", ids)
	}
}

func installClaudeTestBinary(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\nexec '"+strings.ReplaceAll(fakeClaudeBinary(t), "'", "'\\''")+"' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(fakeclaude.LimitSummaryEnv, limitSummaryInstruction)
}

// fakeClaudeBuild builds the fake claude CLI once, as prepareFakeClaude set it up.
var fakeClaudeBuild struct {
	once                      sync.Once
	goTool, workdir, dir, bin string
	env                       []string
	err                       error
}

// prepareFakeClaude records what building the fake claude CLI needs before any test moves HOME, TMPDIR or the working directory.
func prepareFakeClaude() (remove func()) {
	b := &fakeClaudeBuild
	b.workdir, _ = os.Getwd()
	b.env = os.Environ()
	if b.goTool, _ = exec.LookPath("go"); b.goTool == "" {
		b.goTool = "go"
	}
	b.dir, b.err = os.MkdirTemp("", "pw-fake-claude-")
	return func() { _ = os.RemoveAll(b.dir) }
}

func fakeClaudeBinary(t *testing.T) string {
	t.Helper()
	b := &fakeClaudeBuild
	b.once.Do(func() {
		if b.err != nil {
			return
		}
		b.bin = filepath.Join(b.dir, "claude")
		args := []string{"build", "-o", b.bin}
		// The test binary's own flags let the build reuse the packages compiled for it.
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, setting := range info.Settings {
				if (setting.Key == "-race" || setting.Key == "-trimpath") && setting.Value == "true" {
					args = append(args, setting.Key)
				}
			}
		}
		cmd := exec.CommandContext(t.Context(), b.goTool, append(args, "./internal/fakeclaude/claude")...)
		cmd.Dir, cmd.Env = b.workdir, b.env
		if out, err := cmd.CombinedOutput(); err != nil {
			b.err = fmt.Errorf("build the fake claude CLI: %w\n%s", err, out)
		}
	})
	if b.err != nil {
		t.Fatal(b.err)
	}
	return b.bin
}
