package piko

import (
	"fmt"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/spf13/cobra"
)

// NewPromptSecretCmd creates the hidden credential prompt command, __prompt-secret, which the program running piko adds to its root command.
func NewPromptSecretCmd() *cobra.Command {
	return &cobra.Command{
		Use:    tui.PromptSecretCommand,
		Hidden: true,
		Annotations: map[string]string{
			"skipUpdateCheck": "true",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			secret, err := host.Current().PromptCredential()
			if err != nil {
				return err
			}
			if secret == "" {
				return nil
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), secret)
			return err
		},
	}
}
