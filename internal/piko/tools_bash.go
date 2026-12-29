package piko

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/procgroup"
	"github.com/parallelworks/piko/serverapi"
)

// BashTool executes shell commands in the workspace directory.
type BashTool struct {
	workspace string
	engine    *permissions.Engine
	hooks     *hooks.Engine
	// baseline is the session's baseline of what the workspace's repository names for git to run; nil in tests that don't check it.
	baseline func() *gitguard.Baseline
	// ConfirmDangerous is called for destructive or out-of-workspace commands; nil means fail closed.
	ConfirmDangerous approval.ConfirmFunc
	review           *approval.Reviewer
	isolation        *worktreeIsolation
	// queueNotices surfaces hook notices from the confirm path (set by
	// attachRegistryHooks; nil in tests).
	queueNotices func(notices ...string)

	shells *shellTaskRegistry
	// writable are the folders outside the workspace the session may edit, which a sandboxed command may write too.
	writable *approvedDirectories
	// mainShells is a child's way to the main session's background shells, where send now moves its running command.
	mainShells func() *shellTaskRegistry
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

// overrideSummary names only the variables, never their potentially sensitive values.
func (args bashArgs) overrideSummary(workdir string) string {
	var parts []string
	if args.Workdir != "" {
		parts = append(parts, "(workdir: "+workdir+")")
	}
	if len(args.Env) > 0 {
		parts = append(parts, "(env: "+strings.Join(slices.Sorted(maps.Keys(args.Env)), ", ")+")")
	}
	return strings.Join(parts, " ")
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

// ConcurrencySafeCall lets an inspection overlap; one in the background, with env overrides or unsandboxed runs alone.
func (t *BashTool) ConcurrencySafeCall(rawArgs json.RawMessage) bool {
	args, err := parseArgs[bashArgs](rawArgs)
	if err != nil || strings.TrimSpace(args.Command) == "" || len(args.Env) > 0 {
		return false
	}
	if args.RunInBackground != nil && *args.RunInBackground || args.DangerouslyDisableSandbox != nil && *args.DangerouslyDisableSandbox {
		return false
	}
	return permissions.ReadOnlyCommand(args.Command)
}

func (t *BashTool) ConfirmPreview(rawArgs json.RawMessage) string {
	args, err := parseArgs[bashArgs](rawArgs)
	if err != nil {
		return t.Name() + " " + string(rawArgs)
	}
	return args.Command
}

func (t *BashTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Bash", Arg: "command"}
}

func (t *BashTool) Description() string {
	d := "Execute a bash command. Returns stdout, stderr, and exit code. Use this for running build commands, tests, git operations, and other shell tasks. Set workdir to choose the directory for this command instead of using cd. Each call defaults to the workspace root; directory changes and environment variables do not carry over between calls."
	return d + t.sandboxDescription()
}

func (t *BashTool) sandboxDescription() string {
	s, origin := config.Load(t.workspace), turnShellOrigin(t.engine)
	if origin.fullRequired(s) {
		return " Full OS sandbox protection is required for this command. It cannot run with partial protection or outside the sandbox."
	}
	if sandboxEnabledFor(s, origin) {
		return " " + sandboxedShellNote + " If a command needs to leave the sandbox, " + leaveSandboxHint + "."
	}
	return ""
}

func (t *BashTool) addLeaveSandboxParameter(props map[string]any) {
	if !turnShellOrigin(t.engine).fullRequired(config.Load(t.workspace)) {
		props["dangerouslyDisableSandbox"] = map[string]any{
			"type": "boolean", "description": "Run this command outside the OS sandbox, after it failed because of it.",
		}
	}
}

const sandboxedShellNote = "The OS sandbox varies by host. Seatbelt and bubblewrap restrict writes and protect repository configuration; Linux fallbacks may limit only file content writes and new sockets, or only new sockets. The command result names the selected sandbox. Linux keeps the usual approval checks."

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
	}
	t.addLeaveSandboxParameter(props)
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
	call, refused, err := t.authorize(ctx, t.Name(), rawArgs, args)
	if refused != "" || err != nil {
		return refused, err
	}
	out, err := t.run(ctx, args, call)
	if err == nil {
		out = call.sandbox.report(out, call.unsandboxed)
	}
	return out, err
}

// leaveSandboxHint is how a command that needs more than the sandbox allows gets it.
const leaveSandboxHint = "run it again with dangerouslyDisableSandbox: true, which runs it outside the sandbox through the usual approval"

func sandboxBuildRefusal(sb *shellSandbox) string {
	refused := "Error: couldn't sandbox the command: " + sb.err.Error()
	if !sb.fullRequired {
		refused += ". " + leaveSandboxHint
	}
	return refused
}

// sandboxDeniedKeywords in a failed sandboxed command's output add the note that the sandbox may have refused it, and how to run it outside. Not "sandbox": no sandbox prints it refusing, while a path such as ~/sandbox/app.py in a traceback would.
var sandboxDeniedKeywords = []string{
	// The C library's text for the error each sandbox refuses with: EPERM from Seatbelt and the socket filter, EACCES from Landlock, EROFS from bubblewrap's read-only mounts.
	"operation not permitted", "permission denied", "read-only file system",
	// No network: curl's and ssh's failed lookup, glibc's and macOS's resolver errors, and a connection out of bubblewrap's empty network.
	"could not resolve host", "temporary failure in name resolution", "nodename nor servname provided", "network is unreachable",
}

// A failed command can print the same words even when the sandbox wasn't the cause.
func likelySandboxDenied(out string) bool {
	lower := strings.ToLower(out)
	return slices.ContainsFunc(sandboxDeniedKeywords, func(k string) bool { return strings.Contains(lower, k) })
}

func (args bashArgs) timeout() time.Duration {
	if args.Timeout != nil && *args.Timeout > 0 {
		return min(time.Duration(*args.Timeout)*time.Millisecond, 10*time.Minute)
	}
	return 120 * time.Second
}

func (t *BashTool) run(ctx context.Context, args bashArgs, call shellCall) (string, error) {
	if args.RunInBackground != nil && *args.RunInBackground {
		return t.runBackground(ctx, args, call)
	}

	timeout := args.timeout()
	if t.canMoveToBackground() {
		return t.runMovable(ctx, args, call, timeout, moveSignal(ctx))
	}
	return call.runForeground(ctx, "bash", args.Command, timeout, call.sandbox.deniedHint())
}

func (t *BashTool) authorize(ctx context.Context, tool string, rawArgs json.RawMessage, args bashArgs) (call shellCall, refused string, err error) {
	if args.Command == "" {
		return shellCall{}, "", errors.New("command is required")
	}
	if err := env.ValidateOverrides(args.Env); err != nil {
		return shellCall{}, "", err
	}
	workdir, workspace := t.workspace, t.workspace
	var outsideWorkspace error
	if args.Workdir != "" {
		workdir, outsideWorkspace = fspath.ResolveSandboxed(t.workspace, args.Workdir)
		workspace = fspath.Canonicalize(t.workspace)
		info, err := os.Stat(workdir)
		if err != nil {
			return shellCall{}, fmt.Sprintf("Error: invalid workdir %q: %v", args.Workdir, err), nil
		}
		if !info.IsDir() {
			return shellCall{}, fmt.Sprintf("Error: workdir %q is not a directory", args.Workdir), nil
		}
	}

	origin := turnShellOrigin(t.engine)
	mode := origin.mode

	denied, unchecked := shellDenials(t.engine, args.Command, args.Env, t.workspace, workdir, mode)
	if denied != "" {
		return shellCall{}, "Error: " + denied, nil
	}
	if refused := t.isolation.refuseShell(args.Command, args.Env, workdir); refused != "" {
		return shellCall{}, "Error: " + refused, nil
	}
	// Ahead of everything below, each of which can skip the configuration guard.
	if origin.remote && changesUserSettings(permissions.ValidateBashCommandInDir(args.Command, mode, workspace, workdir), args.Command, t.workspace, workdir, args.Env) {
		return shellCall{}, remoteSettingsRefused(t.hooks, tool, rawArgs), nil
	}

	leave := args.DangerouslyDisableSandbox != nil && *args.DangerouslyDisableSandbox
	sb, unsandboxed := shellSandboxFor(ctx, t.workspace, t.writable.roots(), origin, leave)
	// A piko the sandbox confines can't reach the daemon to open a session. Ahead of a sandbox that failed to build, whose refusal suggests leaving it.
	if origin.remote && !sb.confines() {
		if refusal := opensLocalSession(args.Command); refusal != "" {
			return shellCall{}, remoteRefused(t.hooks, tool, rawArgs, refusal), nil
		}
	}
	if sb != nil && sb.err != nil {
		//nolint:nilerr // A command the sandbox can't hold is refused in the tool result, for the model to leave the sandbox.
		return shellCall{}, sandboxBuildRefusal(sb), nil
	}
	// A sandbox can confine the command without enforcing enough of the policy to replace a prompt or review.
	allowsApproval := sb.allowsApproval()
	autoContained := allowsApproval && mode == permissions.ModeAuto && t.review.Applies()
	// In accept-edits only the ordinary shell prompt goes away; every exceptional check still applies.
	skipShellConfirm := autoContained || allowsApproval && mode == permissions.ModeAcceptEdits

	skipValidation := leave && mode == permissions.ModeBypass
	// A child of a bypass session still validates in its own mode, so its refusals stand, but it asks no one.
	bypass := mode == permissions.ModeBypass || t.engine.SessionBypass()
	// make or a script runs git too, so every command is checked, whatever it names; bypass is the user's standing yes, as for the repository guard.
	baseline := gitguard.BaselineOf(t.baseline)
	baselineReason, baselineCurrent := "", []gitguard.RepositoryProgram(nil)
	if mode != permissions.ModeBypass {
		baselineReason, baselineCurrent = baseline.Check(t.workspace)
	}
	// A contained git runs what the repository names inside the sandbox, but the check above still takes the baseline, or what a contained command planted, as through a config the repository includes from its working tree, would join it unasked at the first command that leaves.
	if autoContained {
		baselineReason = ""
	}

	// At most one confirmation: destructive/out-of-workspace from the classifier, or from the engine (every non-allowlisted shell command in accept-edits, and a command read-only or plan mode can't recognize as read-only).
	needConfirm := false
	reason := ""
	configReason := ""
	if !skipValidation {
		validation := permissions.ValidateBashCommandInDir(args.Command, mode, workspace, workdir)
		if validation.Blocked {
			return shellCall{}, fmt.Sprintf("Error: command blocked — %s. Current permission mode: %s",
				validation.Reason, mode), nil
		}

		destructive := validation.Risk == permissions.BashRiskDestructive && !bypass
		repositoryReason := ""
		// Skip these guards only when the chosen sandbox enforces them for new paths too.
		if !destructive && !autoContained {
			configReason = protectedConfigWrite(t.engine, validation, args.Command, t.workspace, workdir, args.Env)
		}
		if !destructive && configReason == "" && !autoContained {
			// Inspections included: git log runs what its repository's config names.
			repositoryReason = gitguard.UnprotectedRepositoryUse(t.engine, args.Command, args.Env, t.workspace, workdir)
		}
		// The switch-off rides in the environment, so a command that clears it would undo it for every git it runs; bypass keeps the programs anyway.
		switchOffReason := ""
		if !destructive && mode != permissions.ModeBypass && !autoContained {
			switchOffReason = gitguard.DropsSwitchOff(args.Command)
		}
		switch {
		case destructive:
			needConfirm, reason = true, validation.Reason
		// Ahead of the case an allow rule can lift.
		case configReason != "":
			needConfirm, reason = true, configReason
		case repositoryReason != "":
			needConfirm, reason = true, repositoryReason
		case switchOffReason != "":
			needConfirm, reason = true, switchOffReason
		case outsideWorkspace != nil && !bypass && !autoContained:
			needConfirm, reason = true, "command runs outside the workspace"
		case len(args.Env) > 0 && !bypass && (!autoContained || env.SetsLoader(args.Env)):
			// Overrides can change executables through PATH or load startup code through BASH_ENV.
			needConfirm, reason = true, "shell command with environment overrides"
		case validation.NeedsConfirm && !bypass && (!autoContained || !strings.HasPrefix(validation.ConfirmReason, serverapi.OutsideWriteConfirmReason)):
			needConfirm, reason = true, validation.ConfirmReason
		default:
			// Ask rules are applied below, where bypass's dangerouslyDisableSandbox can't skip them.
			if d := t.engine.Decide("Bash", rawArgs); d.NeedsConfirm && !d.AskRule && (!skipShellConfirm || d.Reason != permissions.ShellConfirmReason) {
				needConfirm, reason = true, d.Reason
			}
		}
		// Ahead of any allow rule, and named beside another reason, so an answer to the prompt answers it too.
		if baselineReason != "" {
			needConfirm, reason = true, strings.TrimPrefix(reason+"; "+baselineReason, "; ")
		}

		// A PreToolUse hook "allow" (or an already-answered hook "ask") skips
		// confirmation prompts, but never the hard Blocked check above.
		if needConfirm && hooks.PreApproved(ctx) {
			needConfirm, reason = false, ""
		}
	}
	// Neither bypass nor a hook's allow lifts it: what the deny rules can't read could be what they refuse. It goes after any other reason, whose prefix the reviewer's policy reads.
	if unchecked != "" {
		needConfirm, reason = true, strings.TrimPrefix(reason+"; "+unchecked, "; ")
	}
	// The user's own request to be asked: neither bypass, a hook's allow nor the reviewer settles it.
	askRule := false
	if askReason := shellAsk(t.engine, args.Command, args.Env, t.workspace, workdir); askReason != "" && !hooks.AskAnswered(ctx) {
		needConfirm, reason, askRule = true, strings.TrimPrefix(reason+"; "+askReason, "; "), true
	}
	// Last, so every prompt, an ask rule's too, says where the command runs and what it overrides, which the prompt's command alone doesn't.
	if needConfirm {
		if overrides := args.overrideSummary(workdir); overrides != "" {
			reason += " " + overrides
		}
	}

	asked := needConfirm
	// The reviewer answers first: PermissionRequest fires only for a dialog a person would see.
	if needConfirm && !askRule && t.review.Applies() {
		if err := t.review.Settle(ctx, tool, rawArgs, reason); err != nil {
			return shellCall{}, "", err
		}
		needConfirm = false
	}

	if needConfirm {
		// A PermissionRequest hook can settle the dialog before it appears
		// (including headless one-shot runs, which otherwise fail closed).
		allowed, feedback, resolved, notices := hooks.ResolvePermissionRequest(ctx, t.hooks, tool, rawArgs, reason)
		t.notifyHookNotices(notices)
		if resolved {
			if !allowed {
				return shellCall{}, "Error: PermissionRequest hook denied " + tool + ": " + feedback, nil
			}
			needConfirm = false
		}
	}

	if needConfirm {
		// Fail closed when there's no way to ask (e.g. one-shot mode).
		if t.ConfirmDangerous == nil {
			hint := " Re-run with --permission-mode bypass-permissions to allow."
			if unchecked != "" || askRule || sb != nil && sb.fullRequired {
				hint = ""
			}
			return shellCall{}, fmt.Sprintf("Error: command requires confirmation but cannot prompt in this mode — %s.%s", reason, hint), nil
		}
		hooks.NotifyPermissionPrompt(t.hooks, tool, reason)
		if rej := approval.Refusal(t.ConfirmDangerous(ctx, tool, args.Command, reason), args.Command, reason); rej != nil {
			return shellCall{}, "", rej
		}
	}
	// A person or reviewer may have answered after remote direction or a tighter policy arrived.
	if asked {
		s := config.Load(t.workspace)
		switch {
		case !origin.remote && t.engine.RemoteTurn():
			return shellCall{}, "Error: the turn received remote direction during approval; retry under its current permissions", nil
		case origin.fullRequired(s) && (sb == nil || !sb.fullRequired || s.Sandbox != nil && s.Sandbox.Enabled != nil && !*s.Sandbox.Enabled):
			return shellCall{}, "Error: full sandbox protection is required and its settings changed during approval; retry under the current policy", nil
		}
		if sb != nil {
			sb.buildPolicy(ctx, t.workspace, t.writable.roots(), sb.policy.Localhost && s.SandboxLocalhost())
			if sb.err != nil {
				//nolint:nilerr // A policy failure is a tool refusal, not an approval rejection.
				return shellCall{}, sandboxBuildRefusal(sb), nil
			}
		}
	}

	// The prompt named them, and whoever answered it said yes.
	if baselineReason != "" {
		baseline.Adopt(baselineCurrent)
	}
	if strings.HasPrefix(configReason, gitguard.ProgramConfigReason) {
		// Read without the Bash tool's env: the prompt shows env names, never values, so a value from env wasn't seen by whoever answered, and the next command's repository check asks about it.
		baseline.Expect(gitguard.ConfigPrograms(args.Command, workdir))
	}

	// The user's standing yes, or an approved prompt that named the programs a repository's config or hooks hold, lets them run.
	keepPrograms := mode == permissions.ModeBypass || strings.HasPrefix(reason, gitguard.ProgrammedRepositoryReason)
	shellOverrides := gitguard.ShellOverrides(ctx, t.workspace, args.Env, keepPrograms)
	return shellCall{workdir: workdir, overrides: shellOverrides, sandbox: sb, unsandboxed: unsandboxed, remote: origin.remote}, "", nil
}

// shellCall is how an authorized shell command runs: where, with which variables, and in which sandbox, with why it runs outside the one the sandbox setting asked for.
type shellCall struct {
	remote      bool
	workdir     string
	overrides   map[string]string
	sandbox     *shellSandbox
	unsandboxed string
}

func (t *BashTool) runBackground(ctx context.Context, args bashArgs, call shellCall) (string, error) {
	if t.shells == nil {
		return "Error: background execution is only available in the main session; run the command in the foreground instead.", nil
	}
	description := ""
	if args.Description != nil {
		description = *args.Description
	}
	task, err := t.shells.Start(ctx, call.workdir, args.Command, description, call.overrides, call.sandbox)
	if err != nil {
		//nolint:nilerr // A failed start is serialized into the tool result for the model.
		return "Error: failed to start background command: " + err.Error(), nil
	}
	next := "You will be notified when it exits: when you have nothing left to do, end your turn instead of polling."
	if task.ofPromptRun {
		next = task.promptRunNote()
	}
	return fmt.Sprintf("Command running in background with ID: %s\nRead its output with BashOutput (bash_id %s); stop it with KillShell. %s", task.id, task.id, next), nil
}

// runShellCommand runs command with the given shell binary (e.g. "bash", or the
// user's $SHELL) in workspace, folding stdout, stderr, and the exit code into
// one formatted string; the returned error is always nil (failures are in the
// string).
func runShellCommand(ctx context.Context, workspace, shell, command string, timeout time.Duration, overrides map[string]string, sb *shellSandbox) (string, error) {
	return (shellCall{workdir: workspace, overrides: overrides, sandbox: sb}).runForeground(ctx, shell, command, timeout, "")
}

func (call shellCall) runForeground(ctx context.Context, shell, command string, timeout time.Duration, deniedHint string) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd, sandboxed, err := shellProcess(cmdCtx, call.sandbox, call.workdir, shell, command)
	if err != nil {
		//nolint:nilerr // A command that can't start is serialized into the tool result for the model.
		return "Error: " + err.Error(), nil
	}
	defer sandboxed.Close()
	cmd.Dir = call.workdir
	cmd.Env = env.ChildWith(call.sandbox.withOverrides(call.overrides))
	procgroup.Set(cmd)
	// Kill the whole process group on cancel so backgrounded children don't outlive the timeout.
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 2 * time.Second

	var stdout, stderr boundedCommandOutput
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := sandboxed.Prepare(cmd); err != nil {
		return "", fmt.Errorf("prepare sandbox: %w", err)
	}

	return shellResult(&stdout, &stderr, cmd.Run(), deniedHint), nil
}

func shellResult(stdout, stderr *boundedCommandOutput, err error, deniedHint string) string {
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
		if deniedHint != "" && likelySandboxDenied(result.String()) {
			fmt.Fprintf(&result, "\n(%s)", deniedHint)
		}
		if result.Len() > 0 {
			result.WriteString("\n")
		}
		fmt.Fprintf(&result, "%s%d", serverapi.ExitCodePrefix, exitCode)
	}

	if result.Len() == 0 {
		return noOutput
	}
	return result.String()
}

const noOutput = "(no output)"

func withOutputSoFar(note, output string) string {
	if output == noOutput {
		return note
	}
	return note + " Its output so far:\n" + output
}

const maxOutputBytes = 100 * 1024 // 100KB
