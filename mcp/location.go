// Package mcp implements the `pw code mcp` subcommands for managing MCP
// server configuration files.
package mcp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/parallelworks/core/cmd/cli/settings"
	"golang.org/x/term"
)

const (
	scopeUser    = "user"    // ~/.config/pw/code.json
	scopeProject = "project" // <ws>/.mcp.json (cross-tool standard)
	scopeAgents  = "agents"  // <ws>/.agents/settings.json
	scopeLocal   = "local"   // <repository>/.agents/settings.local.json
)

// location is one config file MCP servers can be read from or written to.
type location struct {
	Scope string
	Path  string
	// fileOf names the file a server comes from, when that is not always Path.
	fileOf func(name string) string
	// servers are the user location's, from the same read as fileOf.
	servers map[string]settings.MCPServerConfig
	err     error
}

// locations returns every config file in load-precedence order (lowest first;
// the last nonempty mcpServers map wins at load time).
func locations(workspace string) ([]location, error) {
	user, source, userErr := settings.LoadCodeMCPServers()
	if source.File == "" && userErr != nil {
		return nil, userErr
	}
	// Writes go to code.json even while an older file still supplies the servers read here.
	global, err := settings.ReadPath()
	if err != nil {
		return nil, err
	}
	return []location{
		{Scope: scopeUser, Path: global, servers: user, err: userErr, fileOf: func(name string) string {
			return source.Of("mcpServers", name)
		}},
		{Scope: scopeProject, Path: filepath.Join(workspace, ".mcp.json")},
		{Scope: scopeAgents, Path: settings.ProjectSettingsPath(workspace, "settings.json")},
		{Scope: scopeLocal, Path: settings.ProjectSettingsPath(workspace, "settings.local.json")},
	}, nil
}

func invalidScopeError(scope string) error {
	return fmt.Errorf("invalid scope %q: expected user, project, agents, or local", scope)
}

// scopePath refuses a symlinked config directory, so read-only paths use locations instead.
func scopePath(scope, workspace string) (string, error) {
	switch scope {
	case scopeUser:
		return settings.FilePath()
	case scopeProject:
		return filepath.Join(workspace, ".mcp.json"), nil
	case scopeAgents:
		return settings.ProjectSettingsWritePath(workspace, "settings.json")
	case scopeLocal:
		return settings.ProjectSettingsWritePath(workspace, "settings.local.json")
	default:
		return "", invalidScopeError(scope)
	}
}

// loadAll reads the mcpServers map of every location; entries with no servers
// have a nil map. Unreadable files are treated as empty (matching LoadSettings),
// and skipped names each location's malformed servers.
func loadAll(locs []location) (all []map[string]settings.MCPServerConfig, skipped []settings.MCPServerErrors) {
	all = make([]map[string]settings.MCPServerConfig, len(locs))
	skipped = make([]settings.MCPServerErrors, len(locs))
	for i, loc := range locs {
		servers, err := loc.servers, loc.err
		if loc.Scope != scopeUser {
			servers, err = settings.LoadMCPServersFrom(loc.Path)
		}
		if bad, ok := errors.AsType[settings.MCPServerErrors](err); ok {
			skipped[i] = bad
		} else if err != nil {
			continue
		}
		all[i] = servers
	}
	return all, skipped
}

// file names the file server name comes from.
func (l location) file(name string) string {
	if l.fileOf != nil {
		return l.fileOf(name)
	}
	return l.Path
}

// effectiveIndex returns the index of the location that supplies the runtime
// mcpServers map — the highest-precedence one with any servers — or -1.
// Load-time merging replaces the whole map, so all other files are shadowed.
func effectiveIndex(all []map[string]settings.MCPServerConfig) int {
	for i, m := range slices.Backward(all) {
		if len(m) > 0 {
			return i
		}
	}
	return -1
}

// resolveWorkspace defaults the workspace to the current directory, validating
// and canonicalizing it the same way `pw code` does so both resolve config
// files against the same root.
func resolveWorkspace(flag string) (string, error) {
	ws := flag
	if ws == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		ws = cwd
	}
	if abs, err := filepath.Abs(ws); err == nil {
		ws = abs
	}
	info, err := os.Stat(ws)
	if err != nil {
		return "", fmt.Errorf("workspace %q is not accessible: %w", ws, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace %q is not a directory", ws)
	}
	if real, err := filepath.EvalSymlinks(ws); err == nil {
		ws = real
	}
	return ws, nil
}

func isInteractiveTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}
