package hooks

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/procgroup"
	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
)

const maxHookOutputBytes = 100 * 1024

// runCommand executes a command hook with the payload on stdin. Shell form
// (bash -c) unless args are present, which selects exec form with no shell.
func runCommand(ctx context.Context, deps Deps, def HookDef, payload []byte) execResult {
	var cmd *exec.Cmd
	if def.Args != nil {
		bin := expandProjectDir(def.Command, deps.Workspace)
		args := make([]string, len(def.Args))
		for i, a := range def.Args {
			args[i] = expandProjectDir(a, deps.Workspace)
		}
		cmd = exec.CommandContext(ctx, bin, args...)
	} else {
		cmd = exec.CommandContext(ctx, "bash", "-c", def.Command)
	}
	cmd.Dir = deps.Workspace
	cmd.Stdin = bytes.NewReader(payload)
	base := os.Environ()
	if deps.Env != nil {
		base = deps.Env(base)
	}
	cmd.Env = append(base,
		"PW_PROJECT_DIR="+deps.Workspace,
		// Drop-in compatibility for existing hook scripts.
		"CLAUDE_PROJECT_DIR="+deps.Workspace,
	)
	procgroup.Set(cmd)
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 2 * time.Second

	var stdout, stderr cappedWriter
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}

	res := execResult{
		stdout:    textutil.TruncateUTF8(stdout.buf.Bytes(), maxHookOutputBytes),
		stderr:    textutil.TruncateUTF8(stderr.buf.Bytes(), maxHookOutputBytes),
		truncated: stdout.truncated || stderr.truncated,
	}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr) && exitErr.ExitCode() >= 0:
		// The process finished with a real exit code; honor a verdict that
		// landed right at the deadline instead of downgrading it.
		res.exitCode = exitErr.ExitCode()
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.err = errors.New("hook timed out")
	case ctx.Err() != nil:
		res.err = errors.New("hook canceled")
	default:
		res.err = err
	}
	return res
}

// cappedWriter bounds capture during execution so a hook that streams huge
// output can't grow memory unboundedly for the length of its timeout.
type cappedWriter struct {
	buf       bytes.Buffer
	truncated bool
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	n := len(p)
	if room := maxHookOutputBytes - w.buf.Len(); room > 0 {
		if n > room {
			p = p[:room]
			w.truncated = true
		}
		w.buf.Write(p)
	} else if n > 0 {
		w.truncated = true
	}
	return n, nil
}
