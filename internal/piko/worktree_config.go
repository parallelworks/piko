package piko

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sync"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
)

// followProjectConfig rereads the project configuration where the session now works: its settings' permission rules
// and hooks, and its skills, custom commands and agent types. Definitions a worktree doesn't hold come from the
// checkout the session launched in, and what hooks run on stays ${PW_PROJECT_DIR}.
func (a *Agent) followProjectConfig(ctx context.Context) {
	cfg := config.Recent(ctx, a.cwd())
	a.takePermissionRules(cfg)
	if a.hooks != nil {
		hookConfig, warns := loadHookConfig(cfg, a.workspace)
		a.hooks.ReplaceConfig(hookConfig)
		for _, w := range warns {
			a.queueHookNotices(fmt.Sprintf("hooks: %s", w))
		}
	}
	a.agents.follow(a.agentDefsDir() != "", cfg.Files)
	// Only what moved is reread: a reload resets the tools a running skill was granted.
	skills, commands := a.definitionsAt(cfg.Files)
	a.skillStateMu.Lock()
	prev := a.worktreeDefs
	if prev == ([2]string{}) {
		prev = [2]string{a.defsWorkspace, a.defsWorkspace}
	}
	now := [2]string{skills.Workspace, commands.Workspace}
	a.worktreeDefs = now
	a.skillStateMu.Unlock()
	if now != prev {
		a.loadSkills(ctx, skills, commands)
	}
	a.followMCPServers(cfg)
}

// followMCPServers runs the MCP servers where the session now works defines, stdio ones spawning there. Where those
// wait on a decision about the folder's settings, the session keeps the servers it runs, and says so.
func (a *Agent) followMCPServers(cfg config.Config) {
	if a.mcpManager == nil {
		return
	}
	dir := cfg.Files.Workspace()
	servers, paths, ok := cfg.MCPServersAt(a.workspace)
	if !ok {
		a.queueHookNotices(fmt.Sprintf("mcp: %s defines MCP servers you have not approved, so the session keeps the ones it had, running where they were. Start piko there to review them.", dir))
		return
	}
	a.moveMCPServers(withInlineMCPServers(servers, a.mcpInline), paths, dir)
}

// moveMCPServers takes servers in place of those the session runs, stdio ones spawning in dir, and reconnects each the
// change moves. Their tools leave at once; closing and connecting run in the background, or in the first connect
// round when it has not started.
func (a *Agent) moveMCPServers(servers map[string]settings.MCPServerConfig, paths map[string]string, dir string) {
	changed := a.mcpManager.Reconfigure(servers, dir)
	gens := make(map[string]int, len(changed))
	for _, name := range changed {
		gens[name] = a.nextMCPGen(name)
		a.removeMCPServerTools(name)
	}
	a.mcpMu.Lock()
	ctx, onStatus := a.mcpCtx, a.mcpStatusChanged
	var removed, connect []string
	for name := range a.mcpStatus {
		if _, ok := servers[name]; !ok {
			delete(a.mcpStatus, name)
			removed = append(removed, name)
		}
	}
	for name, cfg := range servers {
		info := a.mcpStatus[name]
		if info == nil {
			info = &serverapi.MCPServer{Name: name}
			a.mcpStatus[name] = info
		}
		info.Transport, info.Command, info.Args, info.URL, info.ConfigPath = cfg.EffectiveType(), cfg.Command, cfg.Args, cfg.URL, paths[name]
		if _, moved := gens[name]; moved && !info.Disabled {
			info.Connecting, info.Connected, info.Err, info.Tools, info.Prompts = ctx != nil, false, "", nil, nil
			connect = append(connect, name)
		}
	}
	a.mcpMu.Unlock()
	if ctx == nil {
		return
	}
	for _, name := range removed {
		if onStatus != nil {
			onStatus(name, 0, 0, nil)
		}
	}
	go func() {
		var wg sync.WaitGroup
		for _, name := range changed {
			wg.Go(func() { a.closeMCPServer(name, gens[name]) })
		}
		wg.Wait()
		a.retryMCP(ctx, a.connectMCPServers(ctx, connect, onStatus), onStatus)
	}()
}

// closeMCPServer closes a server's session for the action gen started, unless a newer one owns the server.
func (a *Agent) closeMCPServer(name string, gen int) {
	mu := a.serverConnMu(name)
	mu.Lock()
	defer mu.Unlock()
	if a.currentMCPGen(name) == gen {
		_ = a.mcpManager.CloseServer(name)
	}
}

// definitionsAt are what the session reads as skills and custom commands while it works in the folder of files: those of
// the worktree for the kinds that worktree holds, once its settings are trusted, and what it launched with for the rest.
func (a *Agent) definitionsAt(files *settings.Snapshot) (skills, commands settings.Definitions) {
	root := a.subagentRoot()
	launch := settings.DefinitionsIn(root.defsWorkspaceSnapshot())
	if root.worktree.Load() == nil {
		return launch, launch
	}
	return worktreeDefinitions(launch, files)
}

// worktreeDefinitions is definitionsAt for a session launched with launch's definitions that works in the worktree of files.
func worktreeDefinitions(launch settings.Definitions, files *settings.Snapshot) (skills, commands settings.Definitions) {
	skills, commands = launch, launch
	dir, own := files.Workspace(), files.Definitions()
	holds := func(dirs ...string) bool { return slices.ContainsFunc(dirs, isDirectory) }
	if holds(settings.WorkspaceSkillRoots(dir)...) {
		skills = own
	}
	if holds(filepath.Join(dir, ".agents", "commands"), filepath.Join(dir, ".pw", "code", "commands")) {
		commands = own
	}
	return skills, commands
}

// agentDefsDir is the worktree whose own agent types the session uses, or "" for the checkout it launched in.
func (a *Agent) agentDefsDir() string {
	if wt := a.subagentRoot().worktree.Load(); wt != nil && isDirectory(filepath.Join(wt.Dir, ".agents", "agents")) {
		return wt.Dir
	}
	return ""
}
