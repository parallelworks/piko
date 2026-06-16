package code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

// BashTool executes shell commands in the workspace directory.
type BashTool struct {
	workspace string
	engine    *permissions.Engine
	// ConfirmDangerous is called when a destructive or out-of-workspace command is
	// detected. It returns whether to proceed and an optional feedback message the
	// user attached when denying, which is surfaced to the agent. If nil, such
	// commands are blocked (fail closed).
	ConfirmDangerous func(command, reason string) (allowed bool, feedback string)

	// approvedDirs tracks directories the user has approved for out-of-workspace writes.
	approvedDirs map[string]bool
}

type bashArgs struct {
	Command                   string  `json:"command"`
	Timeout                   *int    `json:"timeout,omitempty"`
	Description               *string `json:"description,omitempty"`
	DangerouslyDisableSandbox *bool   `json:"dangerouslyDisableSandbox,omitempty"`
}

func (t *BashTool) Name() string { return "Bash" }

func (t *BashTool) Description() string {
	return "Execute a bash command in the workspace directory. Returns stdout, stderr, and exit code. Use this for running build commands, tests, git operations, and other shell tasks."
}

func (t *BashTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"command": map[string]any{
				"type":        "string",
				"description": "The bash command to execute",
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
		},
		"required": []string{"command"},
	}
}

func (t *BashTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[bashArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Command == "" {
		return "", fmt.Errorf("command is required")
	}

	mode := t.engine.Mode()

	skipValidation := args.DangerouslyDisableSandbox != nil && *args.DangerouslyDisableSandbox && mode == permissions.ModeBypass

	if !skipValidation {
		validation := ValidateBashCommand(args.Command, mode, t.workspace)
		if validation.Blocked {
			return fmt.Sprintf("Error: command blocked — %s. Current permission mode: %s",
				validation.Reason, mode), nil
		}

		// Resolve a single confirmation decision for this command. The classifier
		// flags destructive and out-of-workspace commands; on top of that, the
		// engine requires confirming every shell command the allowlist hasn't
		// pre-approved in accept-edits mode (it returns NeedsConfirm there), so a
		// benign-looking but arbitrary command like `curl … | sh` still prompts.
		// The branches are mutually exclusive (ValidateBashCommand returns on the
		// first match), so there is at most one prompt.
		needConfirm := false
		reason := ""
		denyLabel := "Error: user denied command execution"
		recordPaths := false
		switch {
		case validation.Risk == BashRiskDestructive && mode != permissions.ModeBypass:
			needConfirm, reason = true, validation.Reason
			denyLabel = "Error: user denied execution of destructive command"
		case validation.NeedsConfirm:
			// Out-of-workspace write; honor a target dir approved earlier this session.
			if !t.isPathApproved(args.Command) {
				needConfirm, reason, recordPaths = true, validation.ConfirmReason, true
				denyLabel = "Error: user denied out-of-workspace operation"
			}
		default:
			if t.engine.Decide("Bash", rawArgs).NeedsConfirm {
				needConfirm, reason = true, "shell command"
			}
		}

		if needConfirm {
			// Fail closed when there's no way to ask (e.g. one-shot mode).
			if t.ConfirmDangerous == nil {
				return fmt.Sprintf("Error: command requires confirmation but cannot prompt in this mode — %s. Re-run with --permission-mode bypass-permissions to allow.", reason), nil
			}
			allowed, feedback := t.ConfirmDangerous(args.Command, reason)
			if !allowed {
				return denyMessage(denyLabel, feedback), nil
			}
			if recordPaths {
				t.recordApprovedPaths(args.Command)
			}
		}
	}

	timeout := 120 * time.Second
	if args.Timeout != nil && *args.Timeout > 0 {
		timeout = time.Duration(*args.Timeout) * time.Millisecond
		if timeout > 10*time.Minute {
			timeout = 10 * time.Minute
		}
	}

	return t.runForeground(ctx, args.Command, timeout)
}

// denyMessage appends the user's optional feedback to a denial message so the
// agent sees why the command was rejected and can adapt.
func denyMessage(base, feedback string) string {
	if feedback == "" {
		return base
	}
	return base + ": " + feedback
}

func (t *BashTool) runForeground(ctx context.Context, command string, timeout time.Duration) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "bash", "-c", command)
	cmd.Dir = t.workspace
	setProcessGroup(cmd)
	// On timeout/cancel, kill the whole process group rather than just the shell,
	// so backgrounded children die too. WaitDelay bounds how long Wait blocks on a
	// child still holding the output pipe, so a `… &` can't defeat the timeout.
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	cmd.WaitDelay = 2 * time.Second

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	// ErrWaitDelay means the foreground process exited successfully but a
	// backgrounded child kept the output pipe open past WaitDelay; the command
	// itself succeeded, so don't report it as a failure with a -1 exit code.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}

	var result bytes.Buffer
	if stdout.Len() > 0 {
		out := truncateUTF8(stdout.Bytes(), maxOutputBytes)
		if len(out) < stdout.Len() {
			result.WriteString("[output truncated]\n")
		}
		result.Write(out)
	}
	if stderr.Len() > 0 {
		if result.Len() > 0 {
			result.WriteString("\n")
		}
		errOut := truncateUTF8(stderr.Bytes(), maxOutputBytes)
		if len(errOut) < stderr.Len() {
			result.WriteString("[stderr truncated]\n")
		}
		result.WriteString("STDERR:\n")
		result.Write(errOut)
	}

	if err != nil {
		exitCode := -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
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
	paths := extractPaths(command)
	for _, p := range paths {
		if !filepath.IsAbs(p) {
			continue
		}
		cleaned := filepath.Clean(p)
		approved := false
		for dir := range t.approvedDirs {
			if cleaned == dir || strings.HasPrefix(cleaned, dir+string(filepath.Separator)) {
				approved = true
				break
			}
		}
		if !approved {
			// Check if ~/ was approved.
			if referencesHomeDir(command) {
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
	if len(paths) == 0 && referencesHomeDir(command) {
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
	paths := extractPaths(command)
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
	if referencesHomeDir(command) {
		t.approvedDirs["~"] = true
	}
}

const maxOutputBytes = 100 * 1024 // 100KB

// truncateUTF8 truncates bytes to at most maxBytes, ensuring the result
// is valid UTF-8 (won't split multi-byte characters).
func truncateUTF8(data []byte, maxBytes int) []byte {
	if len(data) <= maxBytes {
		return data
	}
	// Walk back from maxBytes to find a valid UTF-8 boundary.
	truncated := data[:maxBytes]
	for len(truncated) > 0 && !utf8.Valid(truncated) {
		truncated = truncated[:len(truncated)-1]
	}
	return truncated
}
