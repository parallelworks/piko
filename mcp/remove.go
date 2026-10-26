package mcp

import (
	"fmt"
	"strings"

	"github.com/parallelworks/core/cmd/cli/internal/templates"

	"github.com/charmbracelet/huh"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/spf13/cobra"
)

func newRemoveCmd() *cobra.Command {
	var scope, workspace string
	cmd := &cobra.Command{
		Use:     "remove [flags] <name>",
		Aliases: []string{"rm"},
		Short:   "Remove an MCP server",
		Example: templates.Examples(`
			# Remove a server
			pw code mcp rm context7

			# Remove it from this project's .mcp.json only
			pw code mcp rm --scope project context7
		`),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRemove(cmd, args[0], scope, workspace)
		},
	}
	f := cmd.Flags()
	f.StringVar(&scope, "scope", "", "Config file to remove from: user, project, agents, or local")
	f.StringVarP(&workspace, "workspace", "w", "", "Workspace root directory (default: current directory)")
	return cmd
}

func runRemove(cmd *cobra.Command, name, scope, workspaceFlag string) error {
	workspace, err := resolveWorkspace(workspaceFlag)
	if err != nil {
		return err
	}
	entries, err := collectServers(workspace, scope, cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	var defining []serverEntry
	for _, e := range entries {
		if e.Name == name {
			defining = append(defining, e)
		}
	}
	if len(defining) == 0 {
		if scope != "" {
			return fmt.Errorf("no MCP server named %q in the %s config file", name, scope)
		}
		return fmt.Errorf("no MCP server named %q found", name)
	}

	targets := defining
	if len(defining) > 1 {
		if !isInteractiveTerminal() {
			var files []string
			for _, e := range defining {
				files = append(files, fmt.Sprintf("%s (%s)", e.Scope, e.File))
			}
			return fmt.Errorf("%q is defined in multiple files: %s — pass --scope to pick one", name, strings.Join(files, ", "))
		}
		const all = "all of them"
		opts := make([]huh.Option[string], 0, len(defining)+1)
		for _, e := range defining {
			opts = append(opts, huh.NewOption(fmt.Sprintf("%s (%s)", e.Scope, e.File), e.Scope))
		}
		opts = append(opts, huh.NewOption(all, all))
		choice := ""
		if err := promptErr(huh.NewSelect[string]().
			Title(fmt.Sprintf("%q is defined in multiple files. Remove from:", name)).
			Options(opts...).
			Value(&choice).Run()); err != nil {
			return err
		}
		if choice != all {
			targets = nil
			for _, e := range defining {
				if e.Scope == choice {
					targets = append(targets, e)
				}
			}
		}
	}

	// Resolved up front: the listing path skips the write-boundary check, and a
	// refusal after an earlier file was edited would leave a partial removal.
	paths := make([]string, len(targets))
	for i, e := range targets {
		if paths[i], err = scopePath(e.Scope, workspace); err != nil {
			return err
		}
	}
	for _, path := range paths {
		removed, err := settings.RemoveMCPServerAt(cmd.Context(), path, name)
		if err != nil {
			return err
		}
		if removed {
			fmt.Fprintf(cmd.OutOrStdout(), "Removed MCP server %q from %s\n", name, path)
		}
	}
	return nil
}
