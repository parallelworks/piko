package piko

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
)

// A nil ConfirmDangerous (e.g. one-shot mode, where there is no way to prompt)
// must fail closed: a destructive command is blocked, not executed.
func TestBashFailsClosedWithoutConfirmer(t *testing.T) {
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		// ConfirmDangerous deliberately nil.
	}
	args, _ := json.Marshal(bashArgs{Command: "rm -rf /tmp/pw-code-test-doesnotexist"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "cannot prompt") {
		t.Errorf("expected fail-closed block, got: %s", result)
	}
}

// accept-edits must prompt for every shell command the allowlist hasn't
// pre-approved — not only destructive ones. A benign-looking command that can
// still do anything (e.g. `curl … | sh`) must surface the confirmation.
func TestBashAcceptEditsPromptsForBenignCommand(t *testing.T) {
	prompted := false
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: func(_ context.Context, _, command, reason string) approval.Answer {
			prompted = true
			return approval.Answer{}
		},
	}
	args, _ := json.Marshal(bashArgs{Command: "echo hello"})
	_, err := tool.Execute(t.Context(), args)
	if !prompted {
		t.Error("expected accept-edits to prompt for a benign shell command")
	}
	declined(t, err)
}

// A PermissionRequest hook's denial is the hook's, not the user's: the user was never asked.
func TestBashHookDenialNamesTheHook(t *testing.T) {
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		hooks:     decisionHooks(t, "PermissionRequest", "deny"),
		ConfirmDangerous: func(_ context.Context, _, command, reason string) approval.Answer {
			t.Errorf("the hook settled the prompt, yet the user was asked: %s", command)
			return approval.Answer{}
		},
	}
	if got, want := runBash(t, tool, "echo hello"), "Error: PermissionRequest hook denied Bash: denied by PermissionRequest hook"; got != want {
		t.Errorf("result = %q, want %q", got, want)
	}
}

// One hook allows the command and another replies continue: false, which refuses it: the refusal gives that hook's reason, not the allow's.
func TestBashHookStopGivesItsOwnReason(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook tests need a shell")
	}
	group := json.RawMessage(`{"hooks":[
		{"command":"echo '{\"hookSpecificOutput\":{\"permissionDecision\":\"allow\",\"permissionDecisionReason\":\"looks safe\"}}'"},
		{"command":"echo '{\"continue\":false,\"stopReason\":\"budget spent\"}'"}]}`)
	cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{"PermissionRequest": {group}}}})
	if len(warns) > 0 {
		t.Fatalf("hook config warnings: %v", warns)
	}
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		hooks:     hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: t.TempDir()}),
	}
	if got, want := runBash(t, tool, "echo hello"), "Error: PermissionRequest hook denied Bash: budget spent"; got != want {
		t.Errorf("result = %q, want %q", got, want)
	}
}

// Plan mode is where a plan gets grounded, so an inspection runs unprompted; a
// command the classifier can't vouch for goes to the user; a mutation is refused
// outright, with no prompt that could turn plan mode into an implementation run.
func TestBashPlanModeTiers(t *testing.T) {
	newTool := func(prompted *bool) *BashTool {
		return &BashTool{
			workspace: t.TempDir(),
			engine:    permissions.NewEngine(permissions.ModePlan, nil),
			ConfirmDangerous: func(_ context.Context, _, command, reason string) approval.Answer {
				*prompted = true
				return approval.Answer{}
			},
		}
	}

	t.Run("inspection runs", func(t *testing.T) {
		prompted := false
		args, _ := json.Marshal(bashArgs{Command: "echo grounded"})
		result, err := newTool(&prompted).Execute(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		if prompted {
			t.Error("plan mode prompted for a read-only command")
		}
		if !strings.Contains(result, "grounded") {
			t.Errorf("expected the inspection to run, got: %s", result)
		}
	})

	t.Run("unrecognized asks", func(t *testing.T) {
		prompted := false
		args, _ := json.Marshal(bashArgs{Command: "gh pr create --fill"})
		_, err := newTool(&prompted).Execute(t.Context(), args)
		if !prompted {
			t.Error("plan mode ran an unrecognized command without asking")
		}
		declined(t, err)
	})

	t.Run("mutation is refused", func(t *testing.T) {
		prompted := false
		args, _ := json.Marshal(bashArgs{Command: "git commit -am wip"})
		result, err := newTool(&prompted).Execute(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		if prompted {
			t.Error("plan mode offered a prompt for a mutating command")
		}
		if !strings.Contains(result, "blocked") {
			t.Errorf("expected the mutation to be blocked, got: %s", result)
		}
	})
}

// bypass mode never prompts: the command runs without confirmation.
func TestBashBypassNeverPrompts(t *testing.T) {
	prompted := false
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    permissions.NewEngine(permissions.ModeBypass, nil),
		ConfirmDangerous: func(_ context.Context, _, command, reason string) approval.Answer {
			prompted = true
			return approval.Answer{}
		},
	}
	args, _ := json.Marshal(bashArgs{Command: "echo hello"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if prompted {
		t.Error("bypass mode must never prompt")
	}
	if !strings.Contains(result, "hello") {
		t.Errorf("expected the command to run in bypass mode, got: %s", result)
	}
}

// A read-only subagent keeps its mutation ceiling under a bypass session, but
// asks for nothing: not a command its classifier can't prove safe, nor one in another directory.
func TestBashReadOnlyChildInheritsBypassPrompts(t *testing.T) {
	root := permissions.NewEngine(permissions.ModeBypass, nil)
	child := permissions.NewEngine(permissions.ModeReadOnly, nil)
	child.Follow(root, permissions.ModeReadOnly)
	prompted := false
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    child,
		ConfirmDangerous: func(_ context.Context, _, command, reason string) approval.Answer {
			prompted = true
			return approval.Answer{}
		},
	}

	args, _ := json.Marshal(bashArgs{Command: "git branch --show-current"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if prompted || strings.Contains(result, "denied") {
		t.Fatalf("bypass session prompted its read-only child: prompted=%v result=%q", prompted, result)
	}

	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "notes.txt"), []byte("a\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ = json.Marshal(bashArgs{Command: "wc -l notes.txt", Workdir: outside})
	result, err = tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if prompted || !strings.Contains(result, "2") {
		t.Fatalf("bypass session's read-only child in another directory: prompted=%v result=%q", prompted, result)
	}

	args, _ = json.Marshal(bashArgs{Command: "git commit -am wip"})
	result, err = tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if prompted {
		t.Error("read-only child offered a prompt for a mutation")
	}
	if !strings.Contains(result, "blocked") {
		t.Fatalf("read-only child did not block a mutation under bypass: %q", result)
	}
}

// An auto session's reviewer answers its read-only child's prompts, such as a read in another worktree, while mutations stay blocked.
func TestBashReadOnlyChildOfAutoSessionIsReviewed(t *testing.T) {
	root := permissions.NewEngine(permissions.ModeAuto, nil)
	child := permissions.NewEngine(permissions.ModeReadOnly, nil)
	child.Follow(root, permissions.ModeReadOnly)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "notes.txt"), []byte("a\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var reviewed []approval.Request
	prompted := false
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    child,
		review: &approval.Reviewer{Engine: child, Review: func(_ context.Context, req approval.Request) approval.Verdict {
			reviewed = append(reviewed, req)
			return approval.Verdict{Allowed: true}
		}},
		ConfirmDangerous: func(context.Context, string, string, string) approval.Answer {
			prompted = true
			return approval.Answer{}
		},
	}

	args, _ := json.Marshal(bashArgs{Command: "wc -l notes.txt", Workdir: outside})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if prompted || len(reviewed) != 1 || !strings.HasPrefix(reviewed[0].Reason, "command runs outside the workspace") {
		t.Fatalf("auto session's read-only child: prompted=%v reviewed=%+v", prompted, reviewed)
	}
	if !strings.Contains(result, "2") {
		t.Fatalf("reviewed command did not run: %q", result)
	}

	args, _ = json.Marshal(bashArgs{Command: "git commit -am wip"})
	result, err = tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if prompted || len(reviewed) != 1 || !strings.Contains(result, "blocked") {
		t.Fatalf("read-only child's mutation reached a confirmation: prompted=%v reviewed=%d result=%q", prompted, len(reviewed), result)
	}
}

// A remote turn validates shell as its ceiling allows, whatever the session's own mode.
func TestBashRemoteTurnValidatesAtTheCeiling(t *testing.T) {
	ws := t.TempDir()
	prompts := 0
	tool := &BashTool{workspace: ws, ConfirmDangerous: func(context.Context, string, string, string) approval.Answer {
		prompts++
		return approval.Answer{}
	}}

	tool.engine = permissions.NewEngine(permissions.ModeBypass, nil)
	tool.engine.SetRemoteTurn(true)
	tool.engine.SetRemoteCeiling(permissions.ModeAcceptEdits)
	args, _ := json.Marshal(bashArgs{Command: "touch made", DangerouslyDisableSandbox: new(true)})
	_, err := tool.Execute(t.Context(), args)
	declined(t, err)
	if _, statErr := os.Stat(filepath.Join(ws, "made")); !os.IsNotExist(statErr) || prompts != 1 {
		t.Fatalf("a remote turn under accept-edits skipped its prompt: prompts=%d stat=%v", prompts, statErr)
	}

	tool.engine = permissions.NewEngine(permissions.ModeAuto, nil)
	tool.engine.SetRemoteTurn(true)
	tool.engine.SetRemoteCeiling(permissions.ModeAcceptEdits)
	args, _ = json.Marshal(bashArgs{Command: "sudo true"})
	if out, err := tool.Execute(t.Context(), args); err != nil || !strings.Contains(out, "blocked") {
		t.Fatalf("sudo on a remote turn under accept-edits = %q, %v; want it blocked", out, err)
	}
}

// An accept-edits child of a bypass session asks no one, while what accept-edits blocks stays blocked.
func TestBashAcceptEditsChildOfBypassSessionAsksNoOne(t *testing.T) {
	root := permissions.NewEngine(permissions.ModeBypass, nil)
	child := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	child.Follow(root, permissions.ModeAcceptEdits)
	prompted := false
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    child,
		ConfirmDangerous: func(_ context.Context, _, command, reason string) approval.Answer {
			prompted = true
			return approval.Answer{}
		},
	}

	args, _ := json.Marshal(bashArgs{Command: "printf made > made.txt", Env: map[string]string{"PW_TEST": "1"}})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if prompted {
		t.Fatal("bypass session prompted its accept-edits child")
	}
	if _, statErr := os.Stat(filepath.Join(tool.workspace, "made.txt")); statErr != nil {
		t.Fatalf("command did not run: %q, %v", result, statErr)
	}

	args, _ = json.Marshal(bashArgs{Command: "sudo true"})
	if result, err = tool.Execute(t.Context(), args); err != nil || prompted || !strings.Contains(result, "blocked") {
		t.Fatalf("sudo from an accept-edits child = %q, %v, prompted=%v; want it blocked", result, err, prompted)
	}
}

// An allowlisted command is pre-approved and must not prompt in accept-edits.
func TestBashAcceptEditsAllowlistSkipsPrompt(t *testing.T) {
	prompted := false
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"Bash(echo:*)"})),
		ConfirmDangerous: func(_ context.Context, _, command, reason string) approval.Answer {
			prompted = true
			return approval.Answer{}
		},
	}
	args, _ := json.Marshal(bashArgs{Command: "echo hello"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if prompted {
		t.Error("an allowlisted command must not prompt in accept-edits")
	}
	if !strings.Contains(result, "hello") {
		t.Errorf("expected the allowlisted command to run, got: %s", result)
	}
}

// A command that backgrounds a long-lived child must still honor the timeout:
// the process group is killed and Wait returns promptly rather than hanging on
// the child holding the output pipe.
func TestBashTimeoutKillsBackgroundedChild(t *testing.T) {
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    permissions.NewEngine(permissions.ModeBypass, nil),
	}
	// Background a 60s sleep that inherits the pipe, then the shell returns. With a
	// 1s timeout the whole group must be killed well before the sleep finishes.
	timeout := 1000
	args, _ := json.Marshal(bashArgs{Command: "sleep 60 & echo started", Timeout: &timeout})

	start := time.Now()
	if _, err := tool.Execute(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("Execute hung on a backgrounded child: took %s", elapsed)
	}
}

// A foreground command that exits 0 but backgrounds a child holding the output
// pipe (no timeout) must still be reported as success — the WaitDelay expiry
// must not surface as "Exit code: -1".
func TestBashBackgroundedChildSuccessNotReportedAsError(t *testing.T) {
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    permissions.NewEngine(permissions.ModeBypass, nil),
	}
	// Default 120s timeout; the foreground exits immediately, the child lingers
	// past WaitDelay, so Run returns ErrWaitDelay which must be treated as success.
	args, _ := json.Marshal(bashArgs{Command: "echo done & sleep 5 & true"})

	out, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Exit code") {
		t.Errorf("a foreground-success command must not report an exit code, got: %q", out)
	}
}

func TestRunShellCommandBoundsCapturedOutput(t *testing.T) {
	for note, command := range map[string]string{
		"[output truncated]": `yes 0123456789 | head -c 204800`,
		"[stderr truncated]": `yes 0123456789 | head -c 204800 >&2`,
	} {
		out, err := runShellCommand(t.Context(), t.TempDir(), "bash", command, 5*time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, note) {
			t.Errorf("large command output lacks %s: %.80q", note, out)
		}
		if len(out) > textutil.MaxCommandOutput+1024 {
			t.Errorf("captured command output grew beyond its bound: %d bytes", len(out))
		}
	}
}

func outsideWriteBash(t *testing.T, ws string, confirm approval.ConfirmFunc) *BashTool {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ws, "src.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &BashTool{workspace: ws, engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil), ConfirmDangerous: confirm}
}

// declined is the feedback a tool hands the registry when the user turns its prompt down.
func declined(t *testing.T, err error) string {
	t.Helper()
	rej, ok := errors.AsType[*approval.Rejection](err)
	if !ok {
		t.Fatalf("err = %v, want a declined prompt", err)
	}
	return rej.Feedback
}

func runBash(t *testing.T, tool *BashTool, command string) string {
	t.Helper()
	raw, _ := json.Marshal(bashArgs{Command: command})
	out, err := tool.Execute(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBashIgnoresAddDirForOutsideWrite(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "src.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, AddDirs: []string{outside}})
	bash, _ := a.currentTools().tool("Bash").(*BashTool)
	var prompts []string
	bash.ConfirmDangerous = func(_ context.Context, _, command, reason string) approval.Answer {
		prompts = append(prompts, reason)
		return approval.Answer{}
	}

	raw, _ := json.Marshal(bashArgs{Command: "cp src.txt " + filepath.Join(outside, "out.txt")})
	_, err := bash.Execute(t.Context(), raw)
	declined(t, err)
	if len(prompts) != 1 || !strings.Contains(prompts[0], serverapi.OutsideWriteConfirmReason) {
		t.Fatalf("prompts = %q, want one out-of-workspace confirm", prompts)
	}
}

func TestBashOutsideWriteWithoutGrantPrompts(t *testing.T) {
	var prompts []string
	tool := outsideWriteBash(t, t.TempDir(), func(_ context.Context, _, command, reason string) approval.Answer {
		prompts = append(prompts, command+" | "+reason)
		return approval.Answer{DenyMessage: "stay put"}
	})
	target := filepath.Join(t.TempDir(), "out.txt")
	raw, _ := json.Marshal(bashArgs{Command: "cp src.txt " + target})
	_, err := tool.Execute(t.Context(), raw)
	if len(prompts) != 1 || !strings.Contains(prompts[0], serverapi.OutsideWriteConfirmReason) {
		t.Fatalf("prompts = %q, want one out-of-workspace confirm", prompts)
	}
	declined(t, err)
	if _, err := os.Stat(target); err == nil {
		t.Fatal("a denied cp wrote the file")
	}
}

// A plain allow approves one command only: the next outside write confirms again.
func TestBashOutsideWritePromptsEveryTime(t *testing.T) {
	prompts := 0
	tool := outsideWriteBash(t, t.TempDir(), func(_ context.Context, _, command, reason string) approval.Answer {
		prompts++
		return approval.Answer{Allowed: true}
	})
	target := filepath.Join(t.TempDir(), "out.txt")
	for range 2 {
		if out := runBash(t, tool, "cp src.txt "+target); strings.Contains(out, "denied") {
			t.Fatalf("allowed write was refused: %q", out)
		}
	}
	if prompts != 2 {
		t.Fatalf("prompts = %d, want 2: an allow must not persist", prompts)
	}
}
