package piko

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/parallelworks/piko/exitstatus"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/registrybroker"
	"github.com/parallelworks/piko/internal/sandboxbroker"
	"github.com/parallelworks/piko/ossandbox"
	"github.com/parallelworks/piko/templates"
	"github.com/spf13/cobra"
)

func newSandboxCmd() *cobra.Command {
	return newSandboxCmdWithBroker(func(p registrybroker.Policy) sandboxbroker.Handler { return registrybroker.New(p) })
}

func newSandboxCmdWithBroker(newBroker func(registrybroker.Policy) sandboxbroker.Handler) *cobra.Command {
	var (
		writable  []string
		printOnly bool
		access    registrybroker.Policy
	)
	cmd := &cobra.Command{
		Use:   "sandbox [flags] -- <command> [args...]",
		Short: "Run a command in the OS sandbox piko can run the agent's commands in",
		Long: templates.LongDesc(`
			Run a command in this directory under the operating system's sandbox, as
			piko can run the agent's shell commands: Seatbelt on macOS, and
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

			On macOS, --registry-access and --github-read expose selected public reads
			through PW_SANDBOX_BROKER_SOCKET for this command only. Use curl's
			--unix-socket option, or pw piko sandbox-npm-ci to install a pinned npm
			project; these flags don't configure go, npm or gh themselves. They
			disable host loopback even if sandbox.allowLocalhost is on. Neither flag
			works with --print or on Linux.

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
			pw piko sandbox -- go test ./...

			# Let the command write another folder too
			pw piko sandbox --writable ~/scratch -- make build

			# Read public npm metadata through the command's broker (macOS)
			pw piko sandbox --registry-access -- sh -c '/usr/bin/curl -qfsS --noproxy "*" --unix-socket "$PW_SANDBOX_BROKER_SOCKET" http://broker/npm/react'

			# Print the sandboxed command line instead of running it
			pw piko sandbox --print -- ls
		`),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"skipUpdateCheck": "true"},
		RunE: func(cmd *cobra.Command, args []string) (runErr error) {
			ctx := cmd.Context()
			brokered := access.Registries || access.GitHub
			if brokered {
				if printOnly {
					return errors.New("--print can't show a broker socket: it exists only for a running command")
				}
				var stop context.CancelFunc
				ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
				defer stop()
			}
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
			command, err := pathguard.ShellJoin(args)
			if err != nil {
				return err
			}
			s := config.Read(ctx, dir).Settings()
			required := s.SandboxFullRequired(false)
			if required && !method.Full() {
				return fmt.Errorf("full sandbox protection is required; %s provides only partial protection", method)
			}
			policy, err := shellSandboxPolicy(ctx, dir, writable, !brokered && !required && s.SandboxLocalhost())
			if err != nil {
				return err
			}
			if brokered {
				var closeBroker func() error
				ctx, closeBroker, err = sandboxbroker.Start(ctx, method, &policy, newBroker(access), listenOwnerOnly, maxUnixSocketPath)
				if err != nil {
					return fmt.Errorf("can't start sandbox broker: %w", err)
				}
				defer func() {
					err := closeBroker()
					switch {
					case err == nil:
					case runErr == nil:
						runErr = err
					default:
						// The command's exit status is silent, and joined to it this would be too.
						fmt.Fprintln(cmd.ErrOrStderr(), err)
					}
				}()
			}
			// Before Wrap: the git config this writes in pw's state is shown to the command only if it exists then.
			overrides := gitguard.ShellOverrides(ctx, dir, policy.Environ(method), false)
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
			if brokered {
				// A descendant holding the command's output pipe mustn't keep its broker alive.
				run.WaitDelay = time.Second
			}
			run.Dir = dir
			run.Env = env.ChildWith(overrides)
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
	// A child program's flags must not grant it broker access, even without --.
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().BoolVar(&access.Registries, "registry-access", false, "Allow public Go and npm registry reads through a command-scoped Unix socket (macOS only)")
	cmd.Flags().BoolVar(&access.GitHub, "github-read", false, "Allow public GitHub repository and release metadata reads through a command-scoped Unix socket (macOS only)")
	cmd.Flags().StringArrayVar(&writable, "writable", nil, "Another folder the command may write in; repeat for more")
	cmd.Flags().BoolVar(&printOnly, "print", false, "Show the selected sandbox and target command without running it")
	return cmd
}
