package code

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

type preloadedSkill struct {
	name   string
	prompt string
	loaded bool
}

type skillCommandOrigin struct {
	remote  bool
	ceiling func() permissions.Mode
}

type skillCommandOriginKey struct{}

func withSkillCommandOrigin(ctx context.Context, remote bool) context.Context {
	return context.WithValue(ctx, skillCommandOriginKey{}, skillCommandOrigin{remote: remote, ceiling: sync.OnceValue(remoteCeiling)})
}

// remoteCommand reports whether a remote origin, such as the web, sent the command ctx runs.
func remoteCommand(ctx context.Context) bool {
	origin, ok := ctx.Value(skillCommandOriginKey{}).(skillCommandOrigin)
	return ok && origin.remote
}

func (a *Agent) preloadOrigin(ctx context.Context) (remote bool, ceiling permissions.Mode) {
	return skillOrigin(ctx, a.engine)
}

func skillOrigin(ctx context.Context, engine *permissions.Engine) (bool, permissions.Mode) {
	origin, explicit := ctx.Value(skillCommandOriginKey{}).(skillCommandOrigin)
	if !explicit {
		return engine.RemoteTurn(), engine.RemoteCeiling()
	}
	if origin.remote || (engine.Following() && engine.RemoteTurn()) {
		return true, origin.ceiling()
	}
	return false, engine.RemoteCeiling()
}

func (a *Agent) setPromptFraming(ctx context.Context, suffix string, names []string) []string {
	a.promptSuffixMu.Lock()
	a.systemPromptSuffix = suffix
	a.preloadedSkills = make([]preloadedSkill, len(names))
	for i, name := range names {
		a.preloadedSkills[i].name = name
	}
	a.promptSuffixMu.Unlock()
	return a.refreshPreloadedSkills(ctx, "")
}

func (a *Agent) preloadsSkill(name string) bool {
	a.promptSuffixMu.RLock()
	defer a.promptSuffixMu.RUnlock()
	return slices.ContainsFunc(a.preloadedSkills, func(entry preloadedSkill) bool { return entry.name == name })
}

func (a *Agent) refreshPreloadedSkills(ctx context.Context, name string) []string {
	a.promptSuffixMu.RLock()
	preloads := slices.Clone(a.preloadedSkills)
	a.promptSuffixMu.RUnlock()
	if !slices.ContainsFunc(preloads, func(entry preloadedSkill) bool { return name == "" || entry.name == name }) {
		return nil
	}
	skills := a.skillsSnapshot()
	remote, ceiling := a.preloadOrigin(ctx)
	var skipped []string
	for i := range preloads {
		entry := &preloads[i]
		if name != "" && entry.name != name {
			continue
		}
		skill, ok := skills[entry.name]
		entry.loaded = ok && skill.modelInvocable() && !isReservedSlashName(entry.name)
		entry.prompt = ""
		if !entry.loaded {
			skipped = append(skipped, entry.name)
			continue
		}
		entry.prompt = skillPreloadPrompt(ctx, a.engine, a.cwd(), a.disableSkillShell, a.skillRuntime, skill, remote, ceiling, a.repositoryBaseline())
	}
	a.promptSuffixMu.Lock()
	a.preloadedSkills = preloads
	a.promptSuffixMu.Unlock()
	return skipped
}

func (a *Agent) promptSuffix() string {
	a.promptSuffixMu.RLock()
	defer a.promptSuffixMu.RUnlock()
	var b strings.Builder
	for _, entry := range a.preloadedSkills {
		if entry.loaded {
			b.WriteString("\n\n")
			b.WriteString(entry.prompt)
		}
	}
	suffix := a.worktreePrompt() + a.addedDirsPrompt() + a.systemPromptSuffix
	if b.Len() == 0 {
		return suffix
	}
	return suffix + "\n\n# Preloaded skills\nThe skills below are already loaded. Follow their instructions as part of your task; do not invoke them again with the Skill tool." + b.String()
}
