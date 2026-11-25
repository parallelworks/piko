package code

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/parallelworks/core/cmd/cli/cmd/code/podinit"
	"github.com/parallelworks/core/cmd/cli/internal/exitstatus"
	"github.com/spf13/cobra"
)

// newPodCmd runs pw code in a Kubernetes pod: an init container installs pw into a volume the agent's container
// shares, and that container runs it as its first process.
func newPodCmd() *cobra.Command {
	// A pod starts these on its own; an update check would only delay it.
	noUpdateCheck := map[string]string{"skipUpdateCheck": "true"}
	cmd := &cobra.Command{
		Use:         "pod",
		Short:       "Run pw code in a Kubernetes pod",
		Hidden:      true,
		Annotations: noUpdateCheck,
	}
	cmd.AddCommand(&cobra.Command{
		Use:         "install DIR",
		Short:       "Copy pw into DIR, for a container whose image has none",
		Args:        cobra.ExactArgs(1),
		Annotations: noUpdateCheck,
		RunE: func(_ *cobra.Command, args []string) error {
			return podinit.Install(args[0])
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:         "run",
		Short:       "Run the pw code daemon as the container's first process",
		Args:        cobra.NoArgs,
		Annotations: noUpdateCheck,
		RunE: func(*cobra.Command, []string) error {
			self, err := os.Executable()
			if err != nil {
				return err
			}
			signals := make(chan os.Signal, 1)
			signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
			opts := podinit.Options{Signals: signals, Env: podinit.PathFirst(os.Environ(), filepath.Dir(self))}
			if code := podinit.Run(append([]string{self}, daemonRunArgs()...), opts); code != 0 {
				return &exitstatus.Error{Err: fmt.Errorf("the pw code daemon exited with status %d", code), Code: code}
			}
			return nil
		},
	})
	return cmd
}
