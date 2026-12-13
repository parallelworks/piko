package code

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/parallelworks/core/cmd/cli/cmd/code/exitstatus"
	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/cmd/cli/cmd/code/podinit"
	"github.com/parallelworks/core/cmd/cli/cmd/code/podsources"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/spf13/cobra"
)

// maxPodCredentials bounds the credentials the platform hands a sandbox at once.
const maxPodCredentials = 1 << 20

// newPodCmd runs piko in a Kubernetes pod: an init container installs pw into a volume the agent's container
// shares, and that container runs it as its first process.
func newPodCmd() *cobra.Command {
	// A pod starts these on its own; an update check would only delay it.
	noUpdateCheck := map[string]string{"skipUpdateCheck": "true"}
	cmd := &cobra.Command{
		Use:         "pod",
		Short:       "Run piko in a Kubernetes pod",
		Hidden:      true,
		Annotations: noUpdateCheck,
	}
	cmd.AddCommand(&cobra.Command{
		Use:         "install DIR",
		Short:       "Copy pw into DIR, for a container whose image has none",
		Args:        cobra.ExactArgs(1),
		Annotations: noUpdateCheck,
		RunE: func(_ *cobra.Command, args []string) error {
			self, err := host.Current().Executable()
			if err != nil {
				return err
			}
			return podinit.Install(self, args[0])
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:         "run",
		Short:       "Run the piko daemon as the container's first process",
		Args:        cobra.NoArgs,
		Annotations: noUpdateCheck,
		RunE: func(*cobra.Command, []string) error {
			self, err := host.Current().Executable()
			if err != nil {
				return err
			}
			signals := make(chan os.Signal, 1)
			signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
			opts := podinit.Options{Signals: signals, Env: podinit.PathFirst(os.Environ(), filepath.Dir(self))}
			if code := podinit.Run(append([]string{self}, daemonRunArgs()...), opts); code != 0 {
				return &exitstatus.Error{Err: fmt.Errorf("the piko daemon exited with status %d", code), Code: code}
			}
			return nil
		},
	})
	cmd.AddCommand(newPodSourcesCmds(noUpdateCheck)...)
	return cmd
}

// newPodSourcesCmds are what the platform runs in a session's sandbox, over exec, to add to its work directory and
// take files out of it.
func newPodSourcesCmds(noUpdateCheck map[string]string) []*cobra.Command {
	credentials := &cobra.Command{
		Use:         "credentials",
		Short:       "Replace the sandbox's GitHub and bucket credentials with the JSON read from stdin",
		Args:        cobra.NoArgs,
		Annotations: noUpdateCheck,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var creds serverapi.PodCredentials
			if err := json.NewDecoder(io.LimitReader(cmd.InOrStdin(), maxPodCredentials)).Decode(&creds); err != nil {
				return fmt.Errorf("reading the credentials: %w", err)
			}
			self, err := host.Current().Executable()
			if err != nil {
				return err
			}
			return podsources.Write(cmd.Context(), creds, self)
		},
	}
	gitCredential := &cobra.Command{
		Use:         "git-credential ACTION",
		Short:       "Answer git's credential helper protocol with the sandbox's GitHub token",
		Args:        cobra.ExactArgs(1),
		Annotations: noUpdateCheck,
		RunE: func(cmd *cobra.Command, args []string) error {
			return podsources.GitCredential(args[0], cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	var branch, newBranch string
	clone := &cobra.Command{
		Use:         "clone [--branch BRANCH] [--new-branch BRANCH] URL DIR",
		Short:       "Clone a repository into DIR, a folder of the work directory",
		Args:        cobra.ExactArgs(2),
		Annotations: noUpdateCheck,
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := workDir()
			if err != nil {
				return err
			}
			return podsources.Clone(cmd.Context(), root, args[0], args[1], branch, newBranch)
		},
	}
	clone.Flags().StringVar(&branch, "branch", "", "Branch to clone; the repository's default when empty")
	clone.Flags().StringVar(&newBranch, "new-branch", "", "Branch to create for the session's work")
	pack := &cobra.Command{
		Use:         "pack PATH",
		Short:       "Write PATH, in the work directory, to stdout as a tar archive",
		Args:        cobra.ExactArgs(1),
		Annotations: noUpdateCheck,
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := workDir()
			if err != nil {
				return err
			}
			return podsources.Pack(root, args[0], cmd.OutOrStdout())
		},
	}
	var maxBytes int64
	unpack := &cobra.Command{
		Use:         "unpack [--max-bytes N] DIR",
		Short:       "Write the tar archive on stdin into DIR, in the work directory",
		Args:        cobra.ExactArgs(1),
		Annotations: noUpdateCheck,
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := workDir()
			if err != nil {
				return err
			}
			return podsources.Unpack(root, args[0], cmd.InOrStdin(), maxBytes)
		},
	}
	unpack.Flags().Int64Var(&maxBytes, "max-bytes", 1<<30, "Largest total size of the files")
	return []*cobra.Command{credentials, gitCredential, clone, pack, unpack}
}

// workDir is where a sandbox's session works and its sources go. It's made here, since a source can arrive before
// the first session.
func workDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "work")
	return dir, os.MkdirAll(dir, 0o755)
}
