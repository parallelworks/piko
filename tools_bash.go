package code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/procgroup"
	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

// BashTool executes shell commands in the workspace directory.
type BashTool struct {
	workspace string
	engine    *permissions.Engine
	hooks     *hooks.Engine
	// ConfirmDangerous is called for destructive or out-of-workspace commands; nil means fail closed.
	ConfirmDangerous func(command, reason string) (allowed bool, feedback string)
	// queueNotices surfaces hook notices from the confirm path (set by
	// attachRegistryHooks; nil in tests).
	queueNotices func(notices ...string)

	// approvedDirs tracks directories the user has approved for out-of-workspace writes.
	approvedDirs map[string]bool

	shells *shellTaskRegistry
}

func (t *BashTool) notifyHookNotices(notices []string) {
	if t.queueNotices != nil && len(notices) > 0 {
		t.queueNotices(notices...)
	}
}

type bashArgs struct {
	Command                   string            `json:"command"`
	Workdir                   string            `json:"workdir,omitempty"`
	Env                       map[string]string `json:"env,omitempty"`
	Timeout                   *int              `json:"timeout,omitempty"`
	Description               *string           `json:"description,omitempty"`
	RunInBackground           *bool             `json:"run_in_background,omitempty"`
	DangerouslyDisableSandbox *bool             `json:"dangerouslyDisableSandbox,omitempty"`
}

type boundedCommandOutput struct {
	buf       bytes.Buffer
	truncated bool
}

func (b *boundedCommandOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := max(maxOutputBytes-b.buf.Len(), 0)
	if len(p) > remaining {
		p = p[:remaining]
		b.truncated = true
	}
	_, _ = b.buf.Write(p)
	return n, nil
}

func (b *boundedCommandOutput) Len() int      { return b.buf.Len() }
func (b *boundedCommandOutput) Bytes() []byte { return b.buf.Bytes() }

func (t *BashTool) Name() string { return "Bash" }

func (t *BashTool) Header() tui.ToolHeader {
	return tui.ToolHeader{Label: "Bash", Arg: "command"}
}

func (t *BashTool) Description() string {
	return "Execute a bash command. Returns stdout, stderr, and exit code. Use this for running build commands, tests, git operations, and other shell tasks. Set workdir to choose the directory for this command instead of using cd. Each call defaults to the workspace root; directory changes and environment variables do not carry over between calls."
}

func (t *BashTool) Parameters() map[string]any {
	props := map[string]any{
		"command": map[string]any{
			"type":        "string",
			"description": "The bash command to execute",
		},
		"workdir": map[string]any{
			"type":        "string",
			"description": "Working directory for this command only, absolute or relative to the workspace root. Defaults to the workspace root. Paths are literal, without shell expansion. Running outside the workspace requires confirmation unless permissions are bypassed.",
		},
		"env": map[string]any{
			"type":                 "object",
			"additionalProperties": map[string]any{"type": "string"},
			"description":          "Environment variable overrides for this command and its child processes only. Merged with the inherited environment. Values are literal strings without shell expansion; an empty string sets an empty value. Names must contain only letters, digits, and underscores and cannot start with a digit. Overrides do not persist and require confirmation unless permissions are bypassed.",
		},
		"timeout": map[string]any{
			"type":        "integer",
			"description": "Timeout in milliseconds (default 120000). Max 600000 (10 minutes).",
		},
		"description": map[string]any{
			"type":        "string",
			"description": "Brief description of what this command does",
		},
		"dangerouslyDisableSandbox": map[string]any{
			"type":        "boolean",
			"description": "Override sandbox restrictions for this command.",
		},
	}
	if t.shells != nil {
		props["run_in_background"] = map[string]any{
			"type":        "boolean",
			"description": "Run the command in the background and return immediately with an id. Use for long-running commands (servers, watchers, slow builds) so you can keep working; you are notified when it exits, so never wait or poll for it. Read its output with BashOutput, stop it with KillShell. The timeout parameter does not apply.",
		}
	}
	return map[string]any{
		"type":       "object",
		"properties": props,
		"required":   []string{"command"},
	}
}

func (t *BashTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[bashArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Command == "" {
		return "", errors.New("command is required")
	}
	if err := validateCommandEnv(args.Env); err != nil {
		return "", err
	}
	workdir, workspace := t.workspace, t.workspace
	var outsideWorkspace error
	if args.Workdir != "" {
		workdir, outsideWorkspace = ResolveSandboxedPath(t.workspace, args.Workdir)
		workspace = canonicalizePath(t.workspace)
		info, err := os.Stat(workdir)
		if err != nil {
			return fmt.Sprintf("Error: invalid workdir %q: %v", args.Workdir, err), nil
		}
		if !info.IsDir() {
			return fmt.Sprintf("Error: workdir %q is not a directory", args.Workdir), nil
		}
	}

	mode := t.engine.Mode()

	skipValidation := args.DangerouslyDisableSandbox != nil && *args.DangerouslyDisableSandbox && mode == permissions.ModeBypass

	if !skipValidation {
		validation := permissions.ValidateBashCommandInDir(args.Command, mode, workspace, workdir)
		if validation.Blocked {
			return fmt.Sprintf("Error: command blocked — %s. Current permission mode: %s",
				validation.Reason, mode), nil
		}

		// At most one confirmation: destructive/out-of-workspace from the classifier, or from the engine (every non-allowlisted shell command in accept-edits, and a command read-only or plan mode can't recognize as read-only).
		needConfirm := false
		reason := ""
		denyLabel := "Error: user denied command execution"
		recordPaths := false
		switch {
		case validation.Risk == permissions.BashRiskDestructive && mode != permissions.ModeBypass:
			needConfirm, reason = true, validation.Reason
			denyLabel = "Error: user denied execution of destructive command"
		case outsideWorkspace != nil && mode != permissions.ModeBypass:
			needConfirm, reason = true, "command runs outside the workspace"
			denyLabel = "Error: user denied out-of-workspace operation"
		case len(args.Env) > 0 && mode != permissions.ModeBypass:
			// Overrides can change executables through PATH or load startup code through BASH_ENV.
			needConfirm, reason = true, "shell command with environment overrides"
		case validation.NeedsConfirm:
			// Out-of-workspace write; honor a target dir approved earlier this
			// session, but not on a remote turn — that approval is the local
			// owner's standing authority, which the remote ceiling withholds.
			if args.Workdir != "" || t.engine.RemoteTurn() || !t.isPathApproved(args.Command) {
				// Directory grants inferred from command text assume the workspace root.
				needConfirm, reason, recordPaths = true, validation.ConfirmReason, args.Workdir == ""
				denyLabel = "Error: user denied out-of-workspace operation"
			}
		default:
			if d := t.engine.Decide("Bash", rawArgs); d.NeedsConfirm {
				// A read-only child still validates against its own mode above, so
				// recognized mutations remain blocked. The local session's bypass
				// mode only suppresses read-only's fallback prompt for commands it
				// cannot classify, matching outside-workspace reads by Explore;
				// accept-edits confirms every shell command by rule, not by
				// classification, so its prompt stands.
				if mode != permissions.ModeReadOnly || t.engine.RemoteTurn() || t.engine.PlanGated() || t.engine.SessionMode() != permissions.ModeBypass {
					needConfirm, reason = true, d.Reason
				}
			}
		}
		if needConfirm && args.Workdir != "" {
			reason += fmt.Sprintf(" (workdir: %s)", workdir)
		}
		if needConfirm && len(args.Env) > 0 {
			reason += " (env: " + strings.Join(slices.Sorted(maps.Keys(args.Env)), ", ") + ")"
		}

		// A PreToolUse hook "allow" (or an already-answered hook "ask") skips
		// confirmation prompts, but never the hard Blocked check above.
		if needConfirm && hooks.PreApproved(ctx) {
			needConfirm = false
			if recordPaths {
				t.recordApprovedPaths(args.Command)
			}
		}

		if needConfirm {
			// A PermissionRequest hook can settle the dialog before it appears
			// (including headless one-shot runs, which otherwise fail closed).
			allowed, feedback, resolved, notices := resolvePermissionRequest(ctx, t.hooks, "Bash", rawArgs, reason)
			t.notifyHookNotices(notices)
			if resolved {
				if !allowed {
					return denyMessage(denyLabel, feedback), nil
				}
				needConfirm = false
				if recordPaths {
					t.recordApprovedPaths(args.Command)
				}
			}
		}

		if needConfirm {
			// Fail closed when there's no way to ask (e.g. one-shot mode).
			if t.ConfirmDangerous == nil {
				return fmt.Sprintf("Error: command requires confirmation but cannot prompt in this mode — %s. Re-run with --permission-mode bypass-permissions to allow.", reason), nil
			}
			notifyPermissionPrompt(t.hooks, "Bash", reason)
			allowed, feedback := t.ConfirmDangerous(args.Command, reason)
			if !allowed {
				t.hooks.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput("Bash", "", rawArgs, feedback, "user"))
				return denyMessage(denyLabel, feedback), nil
			}
			if recordPaths {
				t.recordApprovedPaths(args.Command)
			}
		}
	}

	if args.RunInBackground != nil && *args.RunInBackground {
		return t.runBackground(ctx, args, workdir)
	}

	timeout := 120 * time.Second
	if args.Timeout != nil && *args.Timeout > 0 {
		timeout = min(time.Duration(*args.Timeout)*time.Millisecond, 10*time.Minute)
	}

	return runShellCommand(ctx, workdir, "bash", args.Command, timeout, args.Env)
}

func (t *BashTool) runBackground(ctx context.Context, args bashArgs, workdir string) (string, error) {
	if t.shells == nil {
		return "Error: background execution is only available in the main session; run the command in the foreground instead.", nil
	}
	description := ""
	if args.Description != nil {
		description = *args.Description
	}
	task, err := t.shells.Start(ctx, workdir, args.Command, description, args.Env)
	if err != nil {
		//nolint:nilerr // A failed start is serialized into the tool result for the model.
		return "Error: failed to start background command: " + err.Error(), nil
	}
	return fmt.Sprintf("Command running in background with ID: %s\nRead its output with BashOutput (bash_id %s); stop it with KillShell. You will be notified when it exits: when you have nothing left to do, end your turn instead of polling.", task.id, task.id), nil
}

// denyMessage appends the user's optional feedback to a denial message so the
// agent sees why the command was rejected and can adapt.
func denyMessage(base, feedback string) string {
	if feedback == "" {
		return base
	}
	return base + ": " + feedback
}

// runShellCommand runs command with the given shell binary (e.g. "bash", or the
// user's $SHELL) in workspace, folding stdout, stderr, and the exit code into
// one formatted string; the returned error is always nil (failures are in the
// string).
func runShellCommand(ctx context.Context, workspace, shell, command string, timeout time.Duration, env map[string]string) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, shell, "-c", command)
	cmd.Dir = workspace
	cmd.Env = commandEnv(env)
	procgroup.Set(cmd)
	// Kill the whole process group on cancel so backgrounded children don't outlive the timeout.
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 2 * time.Second

	var stdout, stderr boundedCommandOutput
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	// ErrWaitDelay: foreground process succeeded but a background child held the pipe open; not a failure.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}

	var result bytes.Buffer
	if stdout.Len() > 0 {
		out := textutil.TruncateUTF8(stdout.Bytes(), maxOutputBytes)
		if stdout.truncated {
			result.WriteString("[output truncated]\n")
		}
		result.Write(out)
	}
	if stderr.Len() > 0 {
		if result.Len() > 0 {
			result.WriteString("\n")
		}
		errOut := textutil.TruncateUTF8(stderr.Bytes(), maxOutputBytes)
		if stderr.truncated {
			result.WriteString("[stderr truncated]\n")
		}
		result.WriteString("STDERR:\n")
		result.Write(errOut)
	}

	if err != nil {
		exitCode := -1
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			exitCode = exitErr.ExitCode()
		}
		if result.Len() > 0 {
			result.WriteString("\n")
		}
		fmt.Fprintf(&result, "Exit code: %d", exitCode)
	}

	if result.Len() == 0 {
		return "(no output)", nil
	}
	return result.String(), nil
}

// isPathApproved checks if all absolute paths in the command fall under
// a directory the user already approved this session.
func (t *BashTool) isPathApproved(command string) bool {
	if len(t.approvedDirs) == 0 {
		return false
	}
	paths := permissions.CommandPaths(command)
	for _, p := range paths {
		if !filepath.IsAbs(p) {
			continue
		}
		cleaned := filepath.Clean(p)
		approved := dirSetContains(t.approvedDirs, cleaned)
		if !approved {
			// Check if ~/ was approved.
			if permissions.ReferencesHomeDir(command) {
				if t.approvedDirs["~"] {
					approved = true
				}
			}
		}
		if !approved {
			return false
		}
	}
	// If command has ~/ but no absolute paths extracted, check ~ approval.
	if len(paths) == 0 && permissions.ReferencesHomeDir(command) {
		return t.approvedDirs["~"]
	}
	return len(paths) > 0
}

// recordApprovedPaths extracts target directories from the command and adds them
// to the approved set so future commands to the same locations don't re-prompt.
func (t *BashTool) recordApprovedPaths(command string) {
	if t.approvedDirs == nil {
		t.approvedDirs = make(map[string]bool)
	}
	paths := permissions.CommandPaths(command)
	for _, p := range paths {
		if !filepath.IsAbs(p) {
			continue
		}
		// Approve the directory containing the path (or the path itself if it looks like a dir).
		dir := filepath.Dir(filepath.Clean(p))
		if strings.HasSuffix(p, "/") {
			dir = filepath.Clean(p)
		}
		t.approvedDirs[dir] = true
	}
	if permissions.ReferencesHomeDir(command) {
		t.approvedDirs["~"] = true
	}
}

const maxOutputBytes = 100 * 1024 // 100KB
