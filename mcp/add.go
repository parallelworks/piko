package mcp

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/parallelworks/core/cmd/cli/internal/templates"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/spf13/cobra"
)

type addOptions struct {
	name      string
	url       string
	command   string
	args      []string
	transport string
	env       []string
	headers   []string
	timeout   string
	scope     string
	workspace string
	force     bool
}

func newAddCmd() *cobra.Command {
	opts := &addOptions{}
	cmd := &cobra.Command{
		Use:   "add [flags] <name> [url] [-- <command> [args...]]",
		Short: "Add an MCP server",
		Long: templates.LongDesc(`
			Add an MCP server to a pw code config file.

			stdio servers take their command (and arguments) after "--"; http and
			sse servers take the endpoint URL as the second positional argument.
			Run with no arguments in a terminal to be prompted for each value.
		`),
		Example: templates.Examples(`
			# Add a stdio server to <repository>/.agents/settings.local.json (default scope)
			pw code mcp add -e API_KEY=secret everything -- npx -y @modelcontextprotocol/server-everything

			# Add an HTTP server to the shared <workspace>/.mcp.json
			pw code mcp add --transport http -H "Authorization: Bearer token" --scope project context7 https://mcp.context7.com/mcp

			# Fill in every value interactively
			pw code mcp add
		`),
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAdd(cmd, args, *opts)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&opts.transport, "transport", "t", "", "Transport: stdio, http, or sse (default: inferred from command/url)")
	f.StringArrayVarP(&opts.env, "env", "e", nil, "Environment variable for a stdio server, KEY=VALUE (repeatable)")
	f.StringArrayVarP(&opts.headers, "header", "H", nil, "HTTP header for an http/sse server, 'Key: Value' (repeatable)")
	f.StringVar(&opts.timeout, "timeout", "", "Connection timeout: milliseconds (60000) or a duration (60s)")
	f.StringVar(&opts.scope, "scope", "", "Config file to write: user, project, agents, or local (default: local)")
	f.StringVarP(&opts.workspace, "workspace", "w", "", "Workspace root directory (default: current directory)")
	f.BoolVar(&opts.force, "force", false, "Overwrite an existing server with the same name")
	return cmd
}

func runAdd(cmd *cobra.Command, args []string, opts addOptions) error {
	positional := args
	if dash := cmd.ArgsLenAtDash(); dash != -1 && dash <= len(args) {
		positional = args[:dash]
		if tail := args[dash:]; len(tail) > 0 {
			opts.command = tail[0]
			opts.args = tail[1:]
		}
	}
	if len(positional) > 2 {
		return fmt.Errorf("expected at most 2 positional arguments (name, url), got %d — stdio commands go after \"--\"", len(positional))
	}
	if len(positional) > 0 {
		opts.name = positional[0]
	}
	if len(positional) > 1 {
		opts.url = positional[1]
	}

	workspace, err := resolveWorkspace(opts.workspace)
	if err != nil {
		return err
	}

	usedWizard := false
	if missing := missingValues(opts); len(missing) > 0 {
		if !isInteractiveTerminal() {
			return fmt.Errorf("missing required values: %s", strings.Join(missing, "; "))
		}
		if err := runAddWizard(&opts, workspace); err != nil {
			return err
		}
		usedWizard = true
	}
	if opts.scope == "" {
		opts.scope = scopeLocal
	}

	name, cfg, err := buildServerConfig(opts)
	if err != nil {
		return err
	}
	target, err := scopePath(opts.scope, workspace)
	if err != nil {
		return err
	}

	write := settings.AddMCPServerAt
	if opts.force {
		write = settings.UpsertMCPServerAt
	} else if file, exists, err := existingServer(opts.scope, target, name); err != nil {
		return err
	} else if exists {
		if !usedWizard {
			return existsError(name, file)
		}
		overwrite := false
		if err := promptErr(huh.NewConfirm().
			Title(fmt.Sprintf("Server %q already exists in %s. Overwrite?", name, file)).
			Value(&overwrite).Run()); err != nil {
			return err
		}
		if !overwrite {
			return errors.New("aborted")
		}
		write = settings.UpsertMCPServerAt
	}

	// AddMCPServerAt checks again under the settings lock, for a server added since the check above.
	if err := write(cmd.Context(), target, name, cfg); errors.Is(err, settings.ErrMCPServerExists) {
		file, _, _ := existingServer(opts.scope, target, name)
		return existsError(name, cmp.Or(file, target))
	} else if err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Added MCP server %q (%s: %s) to %s\n", name, cfg.EffectiveType(), serverTarget(cfg), target)
	warnShadowing(cmd, workspace, target, name)
	return nil
}

func existsError(name, file string) error {
	return fmt.Errorf("server %q already exists in %s (use --force to overwrite)", name, file)
}

// existingServer names the file already defining name in scope; the user scope reads what the write folds, so servers code.json has not taken in yet count.
func existingServer(scope, target, name string) (file string, exists bool, err error) {
	var data []byte
	source := settings.CodeSource{File: target}
	if scope == scopeUser {
		data, source, err = settings.ReadCode()
	} else {
		data, err = os.ReadFile(target)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", false, err
	}
	// Only the servers, as the write reads them: a mistyped setting elsewhere must neither hide this server nor block the add.
	var current struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &current); err != nil {
			return "", false, fmt.Errorf("parsing %s: %w", source.File, err)
		}
	}
	if _, exists = current.MCPServers[name]; !exists {
		return "", false, nil
	}
	return source.Of("mcpServers", name), true, nil
}

// missingValues lists what a non-wizard invocation still needs: the name, and
// the transport-essential field (stdio needs a command, http/sse need a URL).
func missingValues(opts addOptions) []string {
	var missing []string
	if opts.name == "" {
		missing = append(missing, "server name (positional)")
	}
	transport, err := normalizeTransport(opts.transport)
	if err != nil {
		return missing // the transport error itself surfaces in buildServerConfig
	}
	switch {
	case opts.command != "" || opts.url != "":
	case transport == "stdio":
		missing = append(missing, "stdio transport requires a command — pass it after \"--\"")
	case transport == "http" || transport == "sse":
		missing = append(missing, transport+" transport requires a URL (second positional)")
	default:
		missing = append(missing, "a command (after \"--\") or a URL (second positional)")
	}
	return missing
}

// buildServerConfig turns parsed options into the persisted config, validating
// the combination rules.
func buildServerConfig(opts addOptions) (string, settings.MCPServerConfig, error) {
	env, err := parseEnvVars(opts.env)
	if err != nil {
		return "", settings.MCPServerConfig{}, err
	}
	headers, err := parseHeaderFlags(opts.headers)
	if err != nil {
		return "", settings.MCPServerConfig{}, err
	}
	transport, err := normalizeTransport(opts.transport)
	if err != nil {
		return "", settings.MCPServerConfig{}, err
	}
	cfg := settings.MCPServerConfig{
		Type:    transport,
		Command: opts.command,
		Args:    opts.args,
		Env:     env,
		URL:     opts.url,
		Headers: headers,
	}
	if cfg.Type == "" {
		cfg.Type = cfg.EffectiveType() // "" when nothing set; validateServer reports the missing URL
	}
	if opts.timeout != "" {
		dur, ok := settings.ParseMCPTimeout(opts.timeout)
		if !ok {
			return "", settings.MCPServerConfig{}, fmt.Errorf("invalid timeout %q: expected milliseconds (60000) or a duration (60s)", opts.timeout)
		}
		cfg.Timeout = settings.MCPDuration(dur)
	}
	if err := validateServer(opts.name, cfg); err != nil {
		return "", settings.MCPServerConfig{}, err
	}
	return opts.name, cfg, nil
}

// serverTarget is the short "what it connects to" string for output.
func serverTarget(cfg settings.MCPServerConfig) string {
	if cfg.Command != "" {
		return strings.Join(append([]string{cfg.Command}, cfg.Args...), " ")
	}
	return cfg.URL
}

// warnShadowing explains the whole-map replace semantics when the written
// server lands in a shadowed file, or newly shadows other files' servers.
func warnShadowing(cmd *cobra.Command, workspace, target, name string) {
	locs, err := locations(workspace)
	if err != nil {
		return
	}
	all, _ := loadAll(locs)
	eff := effectiveIndex(all)
	if eff < 0 {
		return
	}
	targetIdx := -1
	for i, loc := range locs {
		if loc.Path == target {
			targetIdx = i
		}
	}
	if targetIdx == -1 {
		return
	}
	if targetIdx != eff {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: servers in %s are shadowed by %s, so %q will not be used (config files replace, not merge, the mcpServers map)\n",
			target, locs[eff].Path, name)
		return
	}
	var shadowed int
	for i, servers := range all {
		if i != eff {
			shadowed += len(servers)
		}
	}
	if shadowed > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s now supplies the entire MCP server set; %d server(s) in other config files are inactive (config files replace, not merge, the mcpServers map)\n",
			target, shadowed)
	}
}

// promptErr maps a huh cancel (Ctrl-C/Esc) to a clean error.
func promptErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, huh.ErrUserAborted) {
		return errors.New("aborted")
	}
	return err
}
