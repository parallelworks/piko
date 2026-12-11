package code

import (
	"errors"

	"github.com/parallelworks/core/cmd/cli/cmd/code/registrybroker/npmci"
	"github.com/parallelworks/core/cmd/cli/cmd/code/templates"
	"github.com/spf13/cobra"
)

func newSandboxNpmCiCmd(sandbox func() *cobra.Command) *cobra.Command {
	var registryAccess bool
	cmd := &cobra.Command{
		Use:   "sandbox-npm-ci --registry-access",
		Short: "Install this project's pinned public npm packages inside the macOS sandbox, without scripts",
		Long: templates.LongDesc(`
			Install the public npm packages this directory's v3 package-lock.json pins,
			inside the sandbox pw piko sandbox runs commands in, with no network but a
			command-scoped registry broker.

			The broker fetches each locked package's tarball by name and exact version
			from the public npm registry. Each must match the lock's SHA-512 before npm
			sees it. npm ci then replaces node_modules from a temporary offline cache,
			with lifecycle scripts off. The lockfile isn't changed. Package names and
			versions are sent to the public registry, so the flag is required.

			Needs macOS, Node.js 22.18 or later and npm on PATH. Workspaces, aliases,
			bundled packages, npm-shrinkwrap.json and git, file or URL dependencies
			aren't supported. A package that needs its install script may not work.
		`),
		Example: templates.Examples(`
			# Install from package-lock.json without leaving the sandbox
			pw piko sandbox-npm-ci --registry-access
		`),
		Args:        cobra.NoArgs,
		Annotations: map[string]string{"skipUpdateCheck": "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !registryAccess {
				return errors.New("sandbox-npm-ci needs --registry-access: it sends package names and versions to the public npm registry")
			}
			run := sandbox()
			// pw reports the error; the inner command would print it again, with its usage.
			run.SilenceErrors, run.SilenceUsage = true, true
			run.SetIn(cmd.InOrStdin())
			run.SetOut(cmd.OutOrStdout())
			run.SetErr(cmd.ErrOrStderr())
			run.SetArgs(append([]string{"--registry-access", "--"}, npmci.Args()...))
			return run.ExecuteContext(cmd.Context())
		},
	}
	cmd.Flags().BoolVar(&registryAccess, "registry-access", false, "Let this install read the lock's tarballs from the public npm registry through a command-scoped broker (macOS only)")
	return cmd
}
