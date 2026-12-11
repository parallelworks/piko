package mcp

import (
	"encoding/json"
	"fmt"

	"github.com/parallelworks/core/cmd/cli/cmd/code/templates"

	"github.com/spf13/cobra"
)

func newGetCmd() *cobra.Command {
	var scope, workspace, output string
	cmd := &cobra.Command{
		Use:   "get [flags] <name>",
		Short: "Show one MCP server's configuration",
		Example: templates.Examples(`
			# The active definition, as JSON
			pw piko mcp get context7

			# As text
			pw piko mcp get -o text context7
		`),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runGet(cmd, args[0], scope, workspace, output)
		},
	}
	f := cmd.Flags()
	f.StringVar(&scope, "scope", "", "Only search one config file: user, project, agents, or local")
	f.StringVarP(&workspace, "workspace", "w", "", "Workspace root directory (default: current directory)")
	f.StringVarP(&output, "output", "o", "json", "Output format: text, json")
	return cmd
}

func runGet(cmd *cobra.Command, name, scope, workspaceFlag, output string) error {
	workspace, err := resolveWorkspace(workspaceFlag)
	if err != nil {
		return err
	}
	entries, err := collectServers(workspace, scope, cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	entries = decodedServers(entries)
	// Highest precedence wins; entries are in load order.
	var found *serverEntry
	for i := range entries {
		if entries[i].Name == name {
			found = &entries[i]
		}
	}
	if found == nil {
		return fmt.Errorf("no MCP server named %q found", name)
	}

	if output == "text" {
		status := "shadowed"
		if found.Active {
			status = "active"
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Name:   %s\nScope:  %s\nFile:   %s\nStatus: %s\nTarget: %s\n",
			found.Name, found.Scope, found.File, status, serverTarget(found.Config))
		return nil
	}
	data, err := json.MarshalIndent(found, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), string(data))
	return nil
}
