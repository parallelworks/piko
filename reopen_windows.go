package code

import (
	"context"
	"errors"
	"os"
	"os/exec"

	"github.com/parallelworks/core/cmd/cli/cmd/code/exitstatus"
)

// reopenProcess runs exe in this console until it exits, as Windows can't replace a running process, and exits as it did.
// Nothing cancels it: it is the window now, and this process only waits to exit with it.
func reopenProcess(ctx context.Context, exe string, argv, env []string) error {
	cmd := exec.CommandContext(context.WithoutCancel(ctx), exe, argv[1:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return &exitstatus.Error{Err: err, Code: exit.ExitCode(), Silent: true}
	}
	return err
}
