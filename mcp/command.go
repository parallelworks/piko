package mcp

import (
	"github.com/parallelworks/core/cmd/cli/internal/templates"
	"github.com/spf13/cobra"
)

// Cmd is the `pw code mcp` command group.
var Cmd = NewCmd()

// NewCmd builds a fresh command tree with its own flag state.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Manage MCP servers for pw code",
		Long: templates.LongDesc(`
			Manage the MCP servers pw code connects to.

			Servers are stored in config files at four scopes, from lowest to
			highest load precedence: user (~/.config/pw/code.json),
			project (<workspace>/.mcp.json), agents (<workspace>/.agents/settings.json),
			and local (<repository>/.agents/settings.local.json). At load time the
			highest-precedence file with any servers supplies the entire set.
		`),
	}
	cmd.AddCommand(newAddCmd())
	cmd.AddCommand(newListCmd())
	cmd.AddCommand(newGetCmd())
	cmd.AddCommand(newRemoveCmd())
	return cmd
}
