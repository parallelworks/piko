package code

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"syscall"

	"github.com/parallelworks/core/cmd/cli/cmd/code/ossandbox"
	"github.com/parallelworks/core/cmd/cli/internal/exitstatus"
	"github.com/parallelworks/core/cmd/cli/internal/templates"
	"github.com/spf13/cobra"
)

func newSandboxCmd() *cobra.Command {
	var (
		writable  []string
		printOnly bool
	)
	cmd := &cobra.Command{
		Use:   "sandbox [flags] -- <command> [args...]",
		Short: "Run a command in the OS sandbox pw code can run the agent's commands in",
		Long: templates.LongDesc(`
			Run a command in this directory under the operating system's sandbox, as
			pw code can run the agent's shell commands: Seatbelt on macOS, and
			bubblewrap on Linux where unprivileged user namespaces are allowed.

			The command can read anywhere but pw's state, and write in this directory
			and the temp folders, with its own Go and npm build caches. It can't write
			pw's or the user's configuration, this directory's .agents and .mcp.json,
			or a repository's git state, as Codex keeps it: git status, diff and log
			work, but commit, add and checkout don't. It reaches no Unix socket and
			no network: on Linux it has a loopback of its own, and on macOS it
			reaches the Mac's loopback only while the sandbox.allowLocalhost setting
			is on. A pw command inside uses the sign-in it finds and renews nothing.
			On Linux, bubblewrap protects existing repositories and configuration
			paths, not ones created during the command. Normal approvals still apply.

			Auto mode uses this sandbox by default. Set sandbox.enabled to false
			to opt out, or to true to use it in accept-edits too. On macOS, while
			the sandbox closes network, loopback and Unix sockets, ordinary builds
			and tests then run without a prompt or review, unless only a workspace's
			settings turned the sandbox on. Destructive commands and leaving the
			sandbox still need approval, and on Linux commands are reviewed as
			before. Bypass mode and your terminal's ! commands run outside it.
		`),
		Example: templates.Examples(`
			# Run the tests the way a sandboxed agent would
			pw code sandbox -- go test ./...

			# Let the command write another folder too
			pw code sandbox --writable ~/scratch -- make build

			# Print the sandboxed command line instead of running it
			pw code sandbox --print -- ls
		`),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"skipUpdateCheck": "true"},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			method, err := ossandbox.Available(ctx)
			if err != nil {
				return err
			}
			dir, err := os.Getwd()
			if err != nil {
				return err
			}
			bash, err := exec.LookPath("bash")
			if err != nil {
				return errors.New("bash isn't installed")
			}
			command, err := shellJoin(args)
			if err != nil {
				return err
			}
			policy, err := shellSandboxPolicy(ctx, dir, writable, LoadSettings(dir).SandboxLocalhost())
			if err != nil {
				return err
			}
			// Before Wrap: the git config this writes in pw's state is shown to the command only if it exists then.
			env := agentShellEnv(ctx, dir, policy.Environ(method), false)
			sandboxed, err := ossandbox.Wrap(ctx, policy, bash, command, dir)
			if err != nil {
				return err
			}
			defer sandboxed.Close()
			if printOnly {
				line, err := shellJoin(sandboxed.Argv)
				if err != nil {
					return err
				}
				for _, name := range slices.Sorted(maps.Keys(env)) {
					value, err := shellJoin([]string{env[name]})
					if err != nil {
						return err
					}
					fmt.Fprintf(cmd.OutOrStdout(), "%s=%s ", name, value)
				}
				fmt.Fprintln(cmd.OutOrStdout(), line)
				return nil
			}
			run := exec.CommandContext(ctx, sandboxed.Argv[0], sandboxed.Argv[1:]...)
			run.Dir = dir
			run.Env = commandEnv(env)
			run.ExtraFiles = sandboxed.Files
			run.Stdin, run.Stdout, run.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
			if err := run.Run(); err != nil {
				if exit, ok := errors.AsType[*exec.ExitError](err); ok {
					code := exit.ExitCode()
					if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
						code = 128 + int(status.Signal())
					}
					return &exitstatus.Error{Err: err, Code: code, Silent: true}
				}
				return err
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&writable, "writable", nil, "Another folder the command may write in; repeat for more")
	cmd.Flags().BoolVar(&printOnly, "print", false, "Print the sandboxed command line instead of running it; on Linux it reads its seccomp filter from descriptor 3, which pw passes")
	return cmd
}
