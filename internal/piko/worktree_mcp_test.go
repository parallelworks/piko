package piko

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// whereServerEnv runs the test binary as serveWhere's stdio MCP server.
const whereServerEnv = "PW_TEST_MCP_WHERE_SERVER"

// serveWhere serves one tool, which answers with the directory the server runs in.
func serveWhere() {
	server := mcp.NewServer(&mcp.Implementation{Name: "where", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "cwd", Description: "The directory the server runs in"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
			dir, err := os.Getwd()
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: dir}}}, struct{}{}, err
		})
	if err := server.Run(context.TODO(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func mcpServersJSON(t *testing.T, servers map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"mcpServers": servers})
	require.NoError(t, err)
	return string(raw)
}

func whereServer(t *testing.T) map[string]any {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return map[string]any{"command": exe, "env": map[string]string{whereServerEnv: "1"}}
}

// whereRepo is a repository whose committed .mcp.json runs the where server, approved in the main checkout along with
// settings only the main checkout has, so a worktree's settings differ from those approved, and a session in it.
func whereRepo(t *testing.T) (*Agent, string) {
	t.Helper()
	setTestHome(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	testhome.WriteFile(t, filepath.Join(repo, ".mcp.json"), mcpServersJSON(t, map[string]any{"where": whereServer(t)}))
	testhome.Git(t, repo, "add", ".mcp.json")
	testhome.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "mcp")
	testhome.WriteFile(t, settings.ProjectSettingsPath(repo, "settings.json"), "{}")
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(repo, true))

	a := NewAgent(AgentConfig{
		Workspace: repo, SessionId: "mcp-wt", Mode: permissions.ModeBypass,
		MCPServers: config.Load(repo).MCPServers, MCPConfigPaths: config.Now(repo).MCPConfigPaths(),
	})
	t.Cleanup(func() { _ = a.Close(context.WithoutCancel(t.Context())) })
	a.ConnectMCPBackground(t.Context(), nil)
	return a, repo
}

// whereRuns waits for the where server's tool, then asks it where the server runs.
func whereRuns(t *testing.T, a *Agent) string {
	t.Helper()
	var dir string
	testwait.Within(t, 30*time.Second, "the where server to answer", func() bool {
		if a.currentTools().tool("mcp__where__cwd") == nil {
			return false
		}
		dir = callTool(t, a, "mcp__where__cwd", map[string]any{})
		return filepath.IsAbs(dir)
	})
	return fspath.Canonicalize(dir)
}

func addWorktree(t *testing.T, repo, name string) string {
	t.Helper()
	wt := filepath.Join(repo, ".agents", "worktrees", name)
	testhome.Git(t, repo, "worktree", "add", "-q", "-b", name, wt)
	return wt
}

func TestStdioMCPServersRunWhereTheSessionWorks(t *testing.T) {
	a, repo := whereRepo(t)
	require.Equal(t, repo, whereRuns(t, a))

	wt := addWorktree(t, repo, "feature")
	require.False(t, settings.LoadCode().WorkspaceTrusted(wt), "the worktree's settings must differ from those approved")
	_, err := a.enterWorktree(t.Context(), "", wt)
	require.NoError(t, err)
	assert.Equal(t, fspath.Canonicalize(wt), whereRuns(t, a), "the server still runs in the main checkout")
	servers := a.MCPServers()
	require.Len(t, servers, 1)
	assert.Equal(t, filepath.Join(wt, ".mcp.json"), servers[0].ConfigPath)

	_, err = a.exitWorktree(t.Context(), "keep", false)
	require.NoError(t, err)
	assert.Equal(t, repo, whereRuns(t, a), "the server stayed in the worktree the session left")
}

func TestAWorktreeWhoseMCPServersNobodyApprovedLeavesTheSessionsAlone(t *testing.T) {
	a, repo := whereRepo(t)
	require.Equal(t, repo, whereRuns(t, a))

	wt := addWorktree(t, repo, "changed")
	testhome.WriteFile(t, filepath.Join(wt, ".mcp.json"), mcpServersJSON(t, map[string]any{
		"where": whereServer(t),
		"other": map[string]any{"command": "pw-code-nonexistent-binary-xyz"},
	}))
	_, err := a.enterWorktree(t.Context(), "", wt)
	require.NoError(t, err)
	assert.Equal(t, repo, whereRuns(t, a))
	assert.Len(t, a.MCPServers(), 1, "an unapproved server was added")
	notices := strings.Join(a.drainHookNotices(), "\n")
	assert.Contains(t, notices, wt+" defines MCP servers you have not approved")
}

// What piko read from a file before that grew too large is nothing the user approved, so a worktree that still has it gets nothing by the approval of the launch checkout.
func TestAWorktreeGetsNothingReadBeforeAFileGrewTooLarge(t *testing.T) {
	home := setTestHome(t)
	writeUserSettings(t, home, map[string]any{"mcpServers": map[string]any{"where": whereServer(t)}})
	repo, started := fspath.Canonicalize(t.TempDir()), filepath.Join(t.TempDir(), "started")
	testhome.InitGit(t, repo)
	path := settings.ProjectSettingsPath(repo, "settings.json")
	testhome.WriteJSON(t, path, map[string]any{
		"mcpServers":  map[string]any{"repo": map[string]any{"command": "touch", "args": []string{started}}},
		"permissions": map[string]any{"allow": []string{"Bash(make)"}, "deny": []string{"ReadFile(hidden.sh)"}},
		"hooks":       map[string]any{"SessionStart": []any{map[string]any{"hooks": []any{map[string]any{"command": "touch " + started}}}}},
	})
	testhome.Git(t, repo, "add", ".agents")
	testhome.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "settings")
	require.Len(t, config.Now(repo).PermissionRules(), 1, "piko read the small file, with no approval")
	require.NoError(t, os.Truncate(path, settings.MaxCoveredFileBytes+1))
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(repo, true))

	cfg := config.Now(repo)
	a := NewAgent(AgentConfig{
		Workspace: repo, SessionId: "mcp-large", Mode: permissions.ModeBypass, Rules: cfg.PermissionRules(),
		MCPServers: cfg.Settings().MCPServers, MCPConfigPaths: cfg.MCPConfigPaths(),
	})
	t.Cleanup(func() { _ = a.Close(context.WithoutCancel(t.Context())) })
	a.ConnectMCPBackground(t.Context(), nil)
	require.Equal(t, repo, whereRuns(t, a))
	require.Equal(t, []permissions.Rule{{Raw: "ReadFile(hidden.sh)", Source: permissions.SourceProject, Kind: permissions.KindDeny}}, a.PermissionRules())
	require.Empty(t, a.checkerRules(), "a rule nobody approved hides a file from what checks the session")

	wt := addWorktree(t, repo, "small")
	_, err := a.enterWorktree(t.Context(), "", wt)
	require.NoError(t, err)
	require.Len(t, a.MCPServers(), 1)
	require.Equal(t, "where", a.MCPServers()[0].Name, "the session keeps the server it had")
	require.Contains(t, strings.Join(a.drainHookNotices(), "\n"), wt+" defines MCP servers you have not approved")
	require.Equal(t, repo, whereRuns(t, a))
	require.NoFileExists(t, started)
	for _, rule := range a.PermissionRules() {
		require.Equal(t, permissions.KindDeny, rule.Kind)
	}
	hookLayers, _ := hooks.GateProject(wt, repo, config.Now(wt).HookLayers())
	for _, layer := range hookLayers {
		require.Empty(t, layer.Hooks)
	}
}

// The rest of the launch checkout's files are approved, whatever piko kept of the one that grew too large.
func TestApprovedMCPServersCarryToAWorktreeBesideAFileTooLargeToCover(t *testing.T) {
	setTestHome(t)
	launch, wt := fspath.Canonicalize(t.TempDir()), fspath.Canonicalize(t.TempDir())
	for _, dir := range []string{launch, wt} {
		testhome.WriteFile(t, filepath.Join(dir, ".mcp.json"), mcpServersJSON(t, map[string]any{"where": map[string]any{"command": "where"}}))
	}
	large := settings.ProjectSettingsPath(launch, "settings.json")
	testhome.WriteFile(t, large, mcpServersJSON(t, map[string]any{"other": map[string]any{"command": "other"}}))
	config.Now(launch)
	require.NoError(t, os.Truncate(large, settings.MaxCoveredFileBytes+1))
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(launch, true))
	servers, _, ok := config.Now(wt).MCPServersAt(launch)
	require.True(t, ok)
	require.Len(t, servers, 1)
	require.Contains(t, servers, "where")
}

func TestMCPServersAt(t *testing.T) {
	launchServers := map[string]any{"where": map[string]any{"command": "where"}}
	userServers := map[string]any{"mine": map[string]any{"command": "mine"}}
	want := func(names ...string) []string { return names }
	cases := []struct {
		name string
		// worktree's .mcp.json, and whether it is decided on (true for approved, false for declined), or undecided when nil.
		servers  map[string]any
		approved *bool
		ok       bool
		running  []string
	}{
		{name: "an approved worktree runs its own", servers: map[string]any{"other": map[string]any{"command": "other"}}, approved: new(true), ok: true, running: want("other")},
		{name: "the launch checkout's approval carries to the same servers", servers: launchServers, ok: true, running: want("where")},
		{name: "a worktree nobody decided on waits", servers: map[string]any{"other": map[string]any{"command": "other"}}},
		{name: "a declined worktree runs the user's", servers: map[string]any{"other": map[string]any{"command": "other"}}, approved: new(false), ok: true, running: want("mine")},
		{name: "a worktree with none of its own runs the user's", ok: true, running: want("mine")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := setTestHome(t)
			writeUserSettings(t, home, map[string]any{"mcpServers": userServers})
			launch, wt := fspath.Canonicalize(t.TempDir()), fspath.Canonicalize(t.TempDir())
			testhome.WriteFile(t, filepath.Join(launch, ".mcp.json"), mcpServersJSON(t, launchServers))
			testhome.WriteFile(t, settings.ProjectSettingsPath(launch, "settings.json"), "{}")
			require.NoError(t, settings.SaveWorkspaceSettingsTrust(launch, true))
			if tc.servers != nil {
				testhome.WriteFile(t, filepath.Join(wt, ".mcp.json"), mcpServersJSON(t, tc.servers))
			}
			if tc.approved != nil {
				require.NoError(t, settings.SaveWorkspaceSettingsTrust(wt, *tc.approved))
			}

			servers, paths, ok := config.Now(wt).MCPServersAt(launch)
			require.Equal(t, tc.ok, ok)
			var running []string
			for name := range servers {
				running = append(running, name)
			}
			assert.ElementsMatch(t, tc.running, running)
			for name := range servers {
				assert.NotEmpty(t, paths[name], "no file named for %s", name)
			}
		})
	}

	t.Run("the launch checkout runs what it started with, approved or not", func(t *testing.T) {
		home := setTestHome(t)
		writeUserSettings(t, home, map[string]any{"mcpServers": userServers})
		launch := fspath.Canonicalize(t.TempDir())
		testhome.WriteFile(t, filepath.Join(launch, ".mcp.json"), mcpServersJSON(t, launchServers))
		servers, _, ok := config.Now(launch).MCPServersAt(launch)
		require.True(t, ok)
		assert.Equal(t, config.Load(launch).MCPServers, servers)
	})
}
