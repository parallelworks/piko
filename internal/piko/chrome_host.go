package piko

import (
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/chrome"
	"github.com/spf13/cobra"
)

// newChromeHostCommand is the helper the browser starts for the extension. Anything it prints on stdout breaks the
// messages there.
func newChromeHostCommand() *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:    "chrome-host",
		Hidden: true,
		Short:  "Relay messages between piko and the browser extension",
		// The browser adds the extension's origin, and on Windows --parent-window.
		Args:               cobra.ArbitraryArgs,
		FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
		Annotations:        map[string]string{"skipUpdateCheck": "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ln, err := chrome.Listen(cmd.Context(), dir, hostKey())
			if err != nil {
				return err
			}
			return chrome.Serve(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), ln, host.Current().Version().Release)
		},
	}
	// The browser starts the helper in its own environment, not the terminal's, so the launcher names the folder.
	cmd.Flags().StringVar(&dir, "dir", "", "folder for the helper's socket")
	_ = cmd.MarkFlagRequired("dir")
	return cmd
}
