package mcp

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/parallelworks/core/cmd/cli/cmd/code/templates"

	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/core/internal/auth"
	"github.com/spf13/cobra"
)

func newListCmd() *cobra.Command {
	var scope, workspace, output string
	cmd := &cobra.Command{
		Use:     "list [flags]",
		Aliases: []string{"ls"},
		Short:   "List configured MCP servers across config files",
		Long: templates.LongDesc(`
			List MCP servers from every config file. Only the highest-precedence
			file that defines servers is active; the others are listed but not
			loaded. A project's servers load only after you trust the workspace
			when piko starts.
		`),
		Example: templates.Examples(`
			# Every server, with the file it comes from
			pw piko mcp list

			# Only servers in this project's .mcp.json, as JSON
			pw piko mcp list --scope project -o json
		`),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runList(cmd, scope, workspace, output)
		},
	}
	f := cmd.Flags()
	f.StringVar(&scope, "scope", "", "Only show one config file: user, project, agents, or local")
	f.StringVarP(&workspace, "workspace", "w", "", "Workspace root directory (default: current directory)")
	f.StringVarP(&output, "output", "o", "text", "Output format: text, json")
	return cmd
}

// serverEntry is one server with its source file, for get/list output.
type serverEntry struct {
	Name     string                   `json:"name"`
	Scope    string                   `json:"scope"`
	File     string                   `json:"file"`
	Active   bool                     `json:"active"`
	Config   settings.MCPServerConfig `json:"config"`
	location int
	// skipped marks a server that does not decode: only remove acts on it.
	skipped bool
}

// collectServers returns every configured server (optionally restricted to one
// scope) in load-precedence order, with Active set per the effective file.
func collectServers(workspace, scope string, warn io.Writer) ([]serverEntry, error) {
	locs, err := locations(workspace)
	if err != nil {
		return nil, err
	}
	if scope != "" && !slices.ContainsFunc(locs, func(l location) bool { return l.Scope == scope }) {
		return nil, invalidScopeError(scope)
	}
	all, skipped := loadAll(locs)
	eff := effectiveIndex(all)

	var out []serverEntry
	for i, loc := range locs {
		if scope != "" && loc.Scope != scope {
			continue
		}
		for _, n := range slices.Sorted(maps.Keys(all[i])) {
			out = append(out, serverEntry{
				Name:     n,
				Scope:    loc.Scope,
				File:     loc.file(n),
				Active:   i == eff,
				Config:   all[i][n],
				location: i,
			})
		}
		for _, n := range slices.Sorted(maps.Keys(skipped[i])) {
			fmt.Fprintf(warn, "warning: skipping MCP server %q in %s: %v\n", n, loc.file(n), skipped[i][n])
			out = append(out, serverEntry{Name: n, Scope: loc.Scope, File: loc.file(n), location: i, skipped: true})
		}
	}
	return out, nil
}

// decodedServers drops the servers collectServers could only name.
func decodedServers(entries []serverEntry) []serverEntry {
	return slices.DeleteFunc(entries, func(e serverEntry) bool { return e.skipped })
}

func runList(cmd *cobra.Command, scope, workspaceFlag, output string) error {
	workspace, err := resolveWorkspace(workspaceFlag)
	if err != nil {
		return err
	}
	entries, err := collectServers(workspace, scope, cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	entries = decodedServers(entries)

	if output == "json" {
		if entries == nil {
			entries = []serverEntry{} // marshal as [], not null
		}
		data, err := json.MarshalIndent(entries, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), string(data))
		return nil
	}

	if len(entries) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No MCP servers configured. Add one with: "+auth.PikoCommand()+" mcp add")
		return nil
	}
	// Each scope's servers grouped by file, since the listing heads each run of one file's servers.
	slices.SortStableFunc(entries, func(a, b serverEntry) int {
		return cmp.Or(cmp.Compare(a.location, b.location), strings.Compare(a.File, b.File), strings.Compare(a.Name, b.Name))
	})
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 2, 4, 2, ' ', 0)
	lastFile := ""
	for _, e := range entries {
		if e.File != lastFile {
			if lastFile != "" {
				fmt.Fprintln(w)
			}
			status := "shadowed"
			if e.Active {
				status = "active"
			}
			fmt.Fprintf(w, "%s\t%s\t(%s)\n", e.Scope, e.File, status)
			lastFile = e.File
		}
		fmt.Fprintf(w, "  %s\t%s\t%s\n", e.Name, e.Config.EffectiveType(), serverTarget(e.Config))
	}
	return w.Flush()
}
