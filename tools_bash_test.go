package code

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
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
		ConfirmDangerous: func(command, reason string) (bool, string) {
			prompted = true
			return false, ""
		},
	}
	args, _ := json.Marshal(bashArgs{Command: "echo hello"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if !prompted {
		t.Error("expected accept-edits to prompt for a benign shell command")
	}
	if !strings.Contains(result, "denied") {
		t.Errorf("expected denial when the prompt is declined, got: %s", result)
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
			ConfirmDangerous: func(command, reason string) (bool, string) {
				*prompted = true
				return false, ""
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
		result, err := newTool(&prompted).Execute(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		if !prompted {
			t.Error("plan mode ran an unrecognized command without asking")
		}
		if !strings.Contains(result, "denied") {
			t.Errorf("expected denial when the prompt is declined, got: %s", result)
		}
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
		ConfirmDangerous: func(command, reason string) (bool, string) {
			prompted = true
			return false, ""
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
// commands the read-only classifier cannot prove safe no longer ask for approval.
func TestBashReadOnlyChildInheritsBypassPrompts(t *testing.T) {
	root := permissions.NewEngine(permissions.ModeBypass, nil)
	child := permissions.NewEngine(permissions.ModeReadOnly, nil)
	child.Follow(root, permissions.ModeReadOnly)
	prompted := false
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    child,
		ConfirmDangerous: func(command, reason string) (bool, string) {
			prompted = true
			return false, ""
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

// Accept-edits confirms every shell command by rule, so a bypass session above
// it does not turn that confirmation off.
func TestBashAcceptEditsChildStillPromptsUnderBypass(t *testing.T) {
	root := permissions.NewEngine(permissions.ModeBypass, nil)
	child := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	child.Follow(root, permissions.ModeAcceptEdits)
	prompted := false
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    child,
		ConfirmDangerous: func(command, reason string) (bool, string) {
			prompted = true
			return false, ""
		},
	}

	args, _ := json.Marshal(bashArgs{Command: "git push origin HEAD"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if !prompted {
		t.Fatalf("accept-edits child ran a shell command without confirmation: %q", result)
	}
	if !strings.Contains(result, "denied") {
		t.Fatalf("expected the denial to stop the command, got: %q", result)
	}
}

// An allowlisted command is pre-approved and must not prompt in accept-edits.
func TestBashAcceptEditsAllowlistSkipsPrompt(t *testing.T) {
	prompted := false
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"Bash(echo:*)"})),
		ConfirmDangerous: func(command, reason string) (bool, string) {
			prompted = true
			return false, ""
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

// Feedback attached to a denial is surfaced to the agent in the tool result so
// it can adapt.
func TestBashDenyFeedbackSurfaced(t *testing.T) {
	tool := &BashTool{
		workspace: t.TempDir(),
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: func(command, reason string) (bool, string) {
			return false, "please do not delete that"
		},
	}
	args, _ := json.Marshal(bashArgs{Command: "rm -rf /tmp/pw-code-test-doesnotexist"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "please do not delete that") {
		t.Errorf("expected denial feedback in result, got: %s", result)
	}
}

func TestRunShellCommandBoundsCapturedOutput(t *testing.T) {
	out, err := runShellCommand(
		t.Context(), t.TempDir(), "bash",
		`yes 0123456789 | head -c 204800`,
		5*time.Second, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[output truncated]") {
		t.Fatalf("large command output was not marked truncated: %q", out)
	}
	if len(out) > maxOutputBytes+1024 {
		t.Fatalf("captured command output grew beyond its bound: %d bytes", len(out))
	}
}

func TestOutsideWriteGrants(t *testing.T) {
	home := canonicalizePath(setTestHome(t))
	ws := canonicalizePath(t.TempDir())
	outside := canonicalizePath(t.TempDir())
	sep := string(filepath.Separator)
	underHome := filepath.Join(home, "proj")
	if err := os.Mkdir(underHome, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(ws), filepath.Base(ws)+"-link")
	if err := os.Symlink(ws, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	cases := []struct {
		name, command, workspace string
		want                     []string
		ok                       bool
	}{
		{"absolute file", "cp a " + filepath.Join(outside, "f"), ws, []string{filepath.Join(outside, "f")}, true},
		{"trailing separator keeps the directory shape", "cp a " + outside + sep, ws, []string{outside + sep}, true},
		{"in-workspace paths need no grant", "cp " + filepath.Join(ws, "a") + " " + filepath.Join(outside, "f"), ws, []string{filepath.Join(outside, "f")}, true},
		{"relative traversal joins onto the workspace", "cp a ../sibling/f", ws, []string{filepath.Join(filepath.Dir(ws), "sibling", "f")}, true},
		{"~/ expands to the home directory", "cp a ~/notes/f", ws, []string{filepath.Join(home, "notes", "f")}, true},
		{"$HOME/ expands to the home directory", "cp a $HOME/notes/f", ws, []string{filepath.Join(home, "notes", "f")}, true},
		{"~/ inside a workspace under home resolves without a grant", "cp a ~/proj/f", underHome, nil, true},
		{"a symlink into the workspace resolves without a grant", "cp a " + filepath.Join(link, "f"), ws, nil, true},
		{"a bare $HOME resolves to no path", "cp a $HOME", ws, nil, false},
		{"a quoted home path resolves to no path", `cp a "$HOME/notes/f"`, ws, nil, false},
		{"no outside path", "cp a b", ws, nil, true},
	}
	for _, c := range cases {
		got, ok := outsideWriteGrants(c.command, c.workspace)
		if !slices.Equal(got, c.want) || ok != c.ok {
			t.Errorf("%s: outsideWriteGrants(%q) = %q, %v, want %q, %v", c.name, c.command, got, ok, c.want, c.ok)
		}
	}
}

func outsideWriteBash(t *testing.T, ws string, confirm func(command, reason string) (bool, string)) *BashTool {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ws, "src.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	eng := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	return &BashTool{workspace: ws, engine: eng, ConfirmDangerous: confirm, access: testAccess(eng, nil)}
}

// A grant lifts only the out-of-workspace confirm; accept-edits still confirms every shell command.
func shellConfirmOnly(t *testing.T, prompts *int) func(command, reason string) (bool, string) {
	return func(command, reason string) (bool, string) {
		if reason != "shell command" {
			t.Errorf("unexpected prompt: %s | %s", command, reason)
			return false, ""
		}
		*prompts++
		return true, ""
	}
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

func TestBashHonorsAddDirForOutsideWrite(t *testing.T) {
	prompts := 0
	tool := outsideWriteBash(t, t.TempDir(), shellConfirmOnly(t, &prompts))
	outside := t.TempDir()
	tool.access.grant(accessWrite, outside+string(filepath.Separator))

	target := filepath.Join(outside, "out.txt")
	if out := runBash(t, tool, "cp src.txt "+target); strings.Contains(out, "denied") {
		t.Fatalf("granted outside write was refused: %q", out)
	}
	if prompts != 1 {
		t.Fatalf("shell-command prompts = %d, want 1: a grant must not silence the whole command", prompts)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("cp did not write the file: %v", err)
	}
}

func TestBashOutsideWriteWithoutGrantPrompts(t *testing.T) {
	var prompts []string
	tool := outsideWriteBash(t, t.TempDir(), func(command, reason string) (bool, string) {
		prompts = append(prompts, command+" | "+reason)
		return false, "stay put"
	})
	target := filepath.Join(t.TempDir(), "out.txt")
	out := runBash(t, tool, "cp src.txt "+target)
	if len(prompts) != 1 || !strings.Contains(prompts[0], serverapi.OutsideWriteConfirmReason) {
		t.Fatalf("prompts = %q, want one out-of-workspace confirm", prompts)
	}
	if !strings.Contains(out, "user denied out-of-workspace operation") || !strings.Contains(out, "stay put") {
		t.Fatalf("denied write = %q", out)
	}
	if _, err := os.Stat(target); err == nil {
		t.Fatal("a denied cp wrote the file")
	}
}

func TestBashPlainAllowDoesNotGrant(t *testing.T) {
	prompts := 0
	tool := outsideWriteBash(t, t.TempDir(), func(command, reason string) (bool, string) {
		prompts++
		return true, ""
	})
	target := filepath.Join(t.TempDir(), "out.txt")
	for range 2 {
		if out := runBash(t, tool, "cp src.txt "+target); strings.Contains(out, "denied") {
			t.Fatalf("allowed write was refused: %q", out)
		}
	}
	if prompts != 2 {
		t.Fatalf("prompts = %d, want 2: a plain allow must not mint a grant", prompts)
	}
	if tool.access.allows(accessWrite, target) {
		t.Fatal("a plain allow recorded a write grant")
	}
}

func TestBashRemoteTurnIgnoresGrant(t *testing.T) {
	prompts := 0
	tool := outsideWriteBash(t, t.TempDir(), func(command, reason string) (bool, string) {
		prompts++
		return false, ""
	})
	outside := t.TempDir()
	tool.access.grant(accessWrite, outside+string(filepath.Separator))
	tool.engine.SetRemoteTurn(true)
	out := runBash(t, tool, "cp src.txt "+filepath.Join(outside, "out.txt"))
	if prompts != 1 || !strings.Contains(out, "denied") {
		t.Fatalf("remote turn reused a local grant: prompts=%d out=%q", prompts, out)
	}
}

func TestBashHomeReferenceNeedsHomePathGrant(t *testing.T) {
	home := setTestHome(t)
	outside := 0
	tool := outsideWriteBash(t, t.TempDir(), func(command, reason string) (bool, string) {
		if reason == "shell command" {
			return true, ""
		}
		outside++
		return false, ""
	})
	notes := filepath.Join(home, "notes")
	if err := os.Mkdir(notes, 0o755); err != nil {
		t.Fatal(err)
	}
	tool.access.grant(accessWrite, notes+string(filepath.Separator))

	if out := runBash(t, tool, "cp src.txt ~/notes/out.txt"); outside != 0 || strings.Contains(out, "denied") {
		t.Fatalf("~/ under a granted directory prompted: outside=%d out=%q", outside, out)
	}
	if _, err := os.Stat(filepath.Join(notes, "out.txt")); err != nil {
		t.Fatalf("cp did not write under home: %v", err)
	}
	if out := runBash(t, tool, "cp src.txt $HOME"); outside != 1 || !strings.Contains(out, "out-of-workspace") {
		t.Fatalf("a bare $HOME reference must prompt even under a home grant: outside=%d out=%q", outside, out)
	}
}

func TestBashHomePathInsideWorkspaceNeedsNoGrant(t *testing.T) {
	home := setTestHome(t)
	ws := filepath.Join(home, "proj")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	prompts := 0
	tool := outsideWriteBash(t, ws, shellConfirmOnly(t, &prompts))

	if out := runBash(t, tool, "cp src.txt ~/proj/out.txt"); strings.Contains(out, "denied") {
		t.Fatalf("an in-workspace ~/ path was refused: %q", out)
	}
	if prompts != 1 {
		t.Fatalf("shell-command prompts = %d, want 1", prompts)
	}
	if _, err := os.Stat(filepath.Join(ws, "out.txt")); err != nil {
		t.Fatalf("cp did not write the file: %v", err)
	}
}

func TestBashGrantMatchesSymlinkedPath(t *testing.T) {
	prompts := 0
	tool := outsideWriteBash(t, t.TempDir(), shellConfirmOnly(t, &prompts))
	base := t.TempDir()
	real := filepath.Join(base, "real")
	link := filepath.Join(base, "link")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	tool.access.grant(accessWrite, real+string(filepath.Separator))

	if out := runBash(t, tool, "cp src.txt "+filepath.Join(link, "out.txt")); strings.Contains(out, "denied") {
		t.Fatalf("write through a symlink to a granted directory was refused: %q", out)
	}
	if _, err := os.Stat(filepath.Join(real, "out.txt")); err != nil {
		t.Fatalf("cp did not write the file: %v", err)
	}
}
