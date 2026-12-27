package inference

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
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
	var windows []string
	var apiKey bool
	add := &cobra.Command{
		Use: "add [flags] <name>", Short: "Save an inference server configuration locally for this user", Args: cobra.ExactArgs(1),
		Example: "  pw piko inference-servers add --url http://localhost:8000/v1 lab\n  pw piko inference-servers add --url https://inference.example/v1 --api-key --context-window coder=1000000 gateway\n  pw piko inference-servers add --url https://inference.example/v1 --api-key cluster\n  pw piko inference-servers add --url https://inference.example/v1 --api-key-env LAB_API_KEY --model coder fixed",
		RunE: func(cmd *cobra.Command, args []string) error {
			endpoint.Models = make([]Model, len(models))
			for i, id := range models {
				endpoint.Models[i] = Model{ID: id}
			}
			overrides, err := contextWindows(windows)
			if err != nil {
				return err
			}
			endpoint.ModelOverrides = overrides
			if err := Validate(args[0], endpoint); err != nil {
				return err
			}
			path, err := appdirs.ConfigPath(configName)
			if err != nil {
				return err
			}
			if apiKey {
				var token string
				token, err = readToken()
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
	add.Flags().StringArrayVar(&windows, "context-window", nil, "A model's context window in tokens, as MODEL=TOKENS, over what the server reports (repeatable)")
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
			token, err := readToken()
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

// contextWindows reads --context-window MODEL=TOKENS values as model
// overrides; nil when there are none.
func contextWindows(values []string) (map[string]Model, error) {
	if len(values) == 0 {
		return nil, nil
	}
	overrides := make(map[string]Model, len(values))
	for _, value := range values {
		i := strings.LastIndex(value, "=")
		ok := i > 0
		id, tokens := value[:max(i, 0)], value[i+1:]
		window, err := strconv.ParseInt(strings.TrimSpace(tokens), 10, 64)
		if !ok || !validID(id) || err != nil || window <= 0 {
			return nil, fmt.Errorf("--context-window expects MODEL=TOKENS with a positive number of tokens, not %q", value)
		}
		if _, dup := overrides[id]; dup {
			return nil, fmt.Errorf("--context-window names model %q twice", id)
		}
		overrides[id] = Model{ContextWindow: &window}
	}
	return overrides, nil
}
