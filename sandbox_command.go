package code

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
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
			the strongest available Linux backend: installed bubblewrap, Landlock with
			seccomp, or seccomp alone. pw prints its selection and limits to stderr.

			Seatbelt and bubblewrap restrict writes to the workspace and allowed folders,
			including separate build caches. Bubblewrap protects known repository and
			configuration paths, but cannot protect newly created paths by name.
			Landlock restricts content writes but cannot lock configuration under a
			writable folder or hide pw's state. Seccomp alone does not restrict files.
			Both Linux fallbacks block new sockets; neither provides a private loopback.
			Set sandbox.required to refuse anything less than full protection, or
			sandbox.requireFullForWeb to enforce that on web turns only.

			Auto mode uses this sandbox by default. Set sandbox.enabled to false
			to opt out, or to true to use it in accept-edits too. On macOS, while
			the sandbox closes network, loopback and Unix sockets, ordinary builds
			and tests then run without a prompt or review, unless only a workspace's
			settings turned the sandbox on. Destructive commands and leaving the
			sandbox still need approval, and on Linux commands are reviewed as
			before. Bypass mode and your terminal's ! commands run outside it; a
			sandbox requirement refuses bypass and leaving the sandbox instead.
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
			s := LoadSettings(dir)
			required := s.SandboxFullRequired(false)
			if required && !method.Full() {
				return fmt.Errorf("full sandbox protection is required; %s provides only partial protection", method)
			}
			policy, err := shellSandboxPolicy(ctx, dir, writable, s.SandboxLocalhost() && !required)
			if err != nil {
				return err
			}
			// Before Wrap: the git config this writes in pw's state is shown to the command only if it exists then.
			env := agentShellEnv(ctx, dir, policy.Environ(method), false)
			sandboxed, err := ossandbox.WrapMethod(ctx, method, policy, bash, command, dir)
			if err != nil {
				return err
			}
			defer sandboxed.Close()
			fmt.Fprintln(cmd.ErrOrStderr(), "OS sandbox selected: "+sandboxDescription(method, policy))
			if printOnly {
				fmt.Fprintln(cmd.OutOrStdout(), command)
				return nil
			}
			run := exec.CommandContext(ctx, sandboxed.Argv[0], sandboxed.Argv[1:]...)
			run.Dir = dir
			run.Env = commandEnv(env)
			run.ExtraFiles = sandboxed.Files
			run.Stdin, run.Stdout, run.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
			if err := sandboxed.Prepare(run); err != nil {
				return err
			}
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
	cmd.Flags().BoolVar(&printOnly, "print", false, "Show the selected sandbox and target command without running it")
	return cmd
}
