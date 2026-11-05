package code

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/settings"
)

// followProjectConfig rereads the project configuration where the session now works: its settings' permission rules
// and hooks, and its skills, custom commands and agent types. Definitions a worktree doesn't hold come from the
// checkout the session launched in, and what hooks run on stays ${PW_PROJECT_DIR}.
func (a *Agent) followProjectConfig(ctx context.Context) {
	a.ReloadPermissionRules()
	if a.hooks != nil {
		cfg, warns := loadHookConfig(a.cwd(), a.workspace)
		a.hooks.ReplaceConfig(cfg)
		for _, w := range warns {
			a.queueHookNotices(fmt.Sprintf("hooks: %s", w))
		}
	}
	// Only what moved is reread: a reload resets the tools a running skill was granted.
	skills, commands, agents := a.definitionDirs()
	a.skillStateMu.Lock()
	prev := a.worktreeDefs
	if prev == ([3]string{}) {
		prev = [3]string{a.defsWorkspace, a.defsWorkspace, a.defsWorkspace}
	}
	a.worktreeDefs = [3]string{skills, commands, agents}
	a.skillStateMu.Unlock()
	if agents != prev[2] {
		a.reloadAgentDefs()
	}
	if skills != prev[0] || commands != prev[1] {
		a.ReloadSkills(ctx)
	}
}

// definitionDirs are where the session reads skills, custom commands and agent types: the worktree it works in for
// the kinds that worktree holds, once its settings are trusted, and what it launched with for the rest.
func (a *Agent) definitionDirs() (skills, commands, agents string) {
	root := a.subagentRoot()
	launch := root.defsWorkspaceSnapshot()
	skills, commands, agents = launch, launch, launch
	wt := root.worktree.Load()
	if wt == nil {
		return skills, commands, agents
	}
	own := definitionWorkspace(wt.Dir)
	holds := func(dirs ...string) bool { return slices.ContainsFunc(dirs, isDirectory) }
	if holds(settings.WorkspaceSkillRoots(wt.Dir)...) {
		skills = own
	}
	if holds(filepath.Join(wt.Dir, ".agents", "commands"), filepath.Join(wt.Dir, ".pw", "code", "commands")) {
		commands = own
	}
	if holds(filepath.Join(wt.Dir, ".agents", "agents")) {
		agents = own
	}
	return skills, commands, agents
}

func (a *Agent) agentDefsSnapshot() map[string]AgentDef {
	a.skillStateMu.RLock()
	defer a.skillStateMu.RUnlock()
	return a.agentDefs
}

// reloadAgentDefs rereads the session's agent types from where definitionDirs says, keeping those --agents passed.
func (a *Agent) reloadAgentDefs() {
	_, _, dir := a.definitionDirs()
	defs := LoadAgentDefs(dir)
	root := a.subagentRoot()
	root.skillStateMu.Lock()
	defer root.skillStateMu.Unlock()
	for name, def := range root.agentDefs {
		if def.Source == adhocAgentSource {
			defs[name] = def
		}
	}
	root.agentDefs = withBuiltInAgentDefs(defs)
}

// rebaseHookLayers names each layer from inside dir as the same file inside launch would be named.
func rebaseHookLayers(layers []hooks.Layer, dir, launch string) []hooks.Layer {
	out := slices.Clone(layers)
	for i, l := range out {
		if rel, err := filepath.Rel(dir, l.Source); err == nil && filepath.IsLocal(rel) {
			out[i].Source = filepath.Join(launch, rel)
		}
	}
	return out
}
