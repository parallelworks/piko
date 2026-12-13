package inference

import (
	"fmt"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/internal/auth"
	"github.com/spf13/cobra"
)

func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use: "inference-servers", Short: "Manage inference server configurations saved locally on this machine",
		Long: `Manage named OpenAI-compatible inference servers whose configurations are
saved locally for your user on this machine.

Profiles are stored in ~/.config/pw/inference-servers.json, or
$XDG_CONFIG_HOME/pw/inference-servers.json when set. ACTIVATE does not store or
synchronize these configurations. The inference server itself may run locally
or remotely.

Run these commands on the machine hosting the piko session. When attaching
remotely, the session uses that host's saved configurations and credential
sources. Tokens entered with --api-key are saved in that machine's OS credential
store; profiles contain only credential references.

Select a model with inference-server/<name>/<model-id>.`,
	}
	var endpoint Endpoint
	var models []string
	var apiKey bool
	add := &cobra.Command{
		Use: "add [flags] <name>", Short: "Save an inference server configuration locally for this user", Args: cobra.ExactArgs(1),
		Example: "  pw piko inference-servers add --url http://localhost:8000/v1 lab\n  pw piko inference-servers add --url https://inference.example/v1 --api-key cluster\n  pw piko inference-servers add --url https://inference.example/v1 --api-key-env LAB_API_KEY --model coder fixed",
		RunE: func(cmd *cobra.Command, args []string) error {
			endpoint.Models = make([]Model, len(models))
			for i, id := range models {
				endpoint.Models[i] = Model{ID: id}
			}
			if err := Validate(args[0], endpoint); err != nil {
				return err
			}
			path, err := appdirs.ConfigPath(configName)
			if err != nil {
				return err
			}
			if apiKey {
				var token string
				token, err = auth.ReadStdinSecret(auth.PromptInferenceToken)
				if err == nil {
					err = AddWithKey(args[0], endpoint, token)
				}
			} else {
				err = Add(args[0], endpoint)
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Saved inference server %q locally for this user in %s.\n", args[0], path)
			if apiKey {
				fmt.Fprintln(cmd.OutOrStdout(), "The token is saved in this machine's OS credential store.")
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Browse models with %[1]s or %[1]s inference-servers list.\n", host.Current().PikoCommand())
			return nil
		},
	}
	add.Flags().StringVar(&endpoint.URL, "url", "", "API base URL, including /v1 when required by the server")
	add.Flags().StringVar(&endpoint.APIKeyEnv, "api-key-env", "", "Host daemon environment variable holding the bearer token")
	add.Flags().StringVar(&endpoint.APIKeyFile, "api-key-file", "", "Absolute path to a host file holding the bearer token")
	add.Flags().BoolVar(&apiKey, "api-key", false, "Read a token securely from the terminal or stdin and save it in this machine's OS credential store")
	add.Flags().StringArrayVar(&models, "model", nil, "Use a fixed model list instead of discovery (repeatable)")
	add.MarkFlagsMutuallyExclusive("api-key", "api-key-env", "api-key-file")
	var refresh bool
	list := &cobra.Command{
		Use: "list", Aliases: []string{"ls"}, Short: "List models from inference servers configured locally on this machine", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			catalog, err := DefaultCache.Load(cmd.Context(), refresh)
			if err != nil {
				return err
			}
			for _, model := range catalog.Models {
				fmt.Fprintln(cmd.OutOrStdout(), model.ID)
			}
			if warning := catalog.Err(); warning != nil {
				if len(catalog.Models) == 0 {
					return warning
				}
				fmt.Fprintln(cmd.ErrOrStderr(), warning)
			}
			return nil
		},
	}
	list.Flags().BoolVar(&refresh, "refresh", false, "Refresh model catalogs from this machine's configured inference servers")
	cmd.AddCommand(add, list, &cobra.Command{
		Use: "auth <name>", Short: "Save or rotate an inference server token in this machine's OS credential store", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			token, err := auth.ReadStdinSecret(auth.PromptInferenceToken)
			if err != nil {
				return err
			}
			if err := SetKey(args[0], token); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Saved the token for inference server %q in this machine's OS credential store.\n", args[0])
			return nil
		},
	}, &cobra.Command{
		Use: "remove <name>", Aliases: []string{"rm"}, Short: "Remove an inference server configuration saved on this machine", Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error { return Remove(args[0]) },
		ValidArgsFunction: func(_ *cobra.Command, _ []string, prefix string) ([]string, cobra.ShellCompDirective) {
			endpoints, _ := Load()
			var names []string
			for name := range endpoints {
				if strings.HasPrefix(name, prefix) {
					names = append(names, name)
				}
			}
			slices.Sort(names)
			return names, cobra.ShellCompDirectiveNoFileComp
		},
	})
	return cmd
}
