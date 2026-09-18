package code

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/configdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/settings"
)

// settingsLayer is one settings source, low-to-high precedence for scalars.
// Hooks are additive across layers; allowedEnvVars is honored from user layers
// only so a cloned repo cannot whitelist secrets for its own http hooks.
type settingsLayer struct {
	source    string
	userLevel bool
	// hooksOnly layers feed LoadHookLayers but not the scalar settings merge:
	// the vendor-neutral user file is only seeded into code.json once, so its
	// hooks would otherwise be silently ignored after that first launch.
	hooksOnly bool
	load      func() *settings.CodeSettings
}

func settingsLayers(workspace string) []settingsLayer {
	// Label the user layer with the file LoadCode actually reads, so /hooks and
	// parse warnings point at code.json, not its migration seed.
	userSource := "~/.config/pw/code.json"
	if p, err := settings.FilePath(); err == nil {
		userSource = p
	}
	var layers []settingsLayer
	if p, err := configdirs.UserSettings(); err == nil {
		layers = append(layers, settingsLayer{source: p, userLevel: true, hooksOnly: true, load: func() *settings.CodeSettings {
			return loadLocalCodeSettings(p)
		}})
	}
	layers = append(layers, settingsLayer{
		source: userSource, userLevel: true, load: func() *settings.CodeSettings {
			s := settings.LoadCode()
			return &s
		}},
	)
	for _, p := range []string{
		filepath.Join(workspace, ".mcp.json"),
		configdirs.LegacyProjectSettings(workspace),
		configdirs.ProjectSettings(workspace),
		configdirs.LegacyLocalSettings(workspace),
		configdirs.LocalSettings(workspace),
	} {
		path := p
		layers = append(layers, settingsLayer{source: path, load: func() *settings.CodeSettings {
			return loadLocalCodeSettings(path)
		}})
	}
	return layers
}

// LoadSettings merges code agent settings across the user, project, and local
// layers of both the legacy pw layout and the vendor-neutral .agents layout.
// MCP servers are also read from the cross-tool standard <workspace>/.mcp.json.
// Workspace layers apply only after the user approved their exact content: a
// cloned repo must not silently set the permission mode, pre-approve tools, or
// add MCP servers. The launch prompt records the answer.
func LoadSettings(workspace string) settings.CodeSettings {
	// WorkspaceSettingsTrust is user-level and deliberately dropped by the
	// workspace merge, so read trust from the full user settings, not from the
	// accumulating base.
	globalDisableShell := settings.LoadCode().DisableSkillShellExecution
	trusted := settings.LoadCode().WorkspaceTrusted(workspace)
	var base settings.CodeSettings
	for _, layer := range settingsLayers(workspace) {
		if layer.hooksOnly {
			continue
		}
		if !layer.userLevel && !trusted {
			continue
		}
		if s := layer.load(); s != nil {
			mergeCodeSettings(&base, s)
			// Only user layers may pre-approve tools (mergeCodeSettings drops
			// the field for exactly that reason), so the user's saved allow
			// rules are carried over here rather than in the shared merge.
			if layer.userLevel {
				base.AllowedTools = append(base.AllowedTools, s.AllowedTools...)
			}
		}
	}
	// Skill shell execution is a trust boundary: a repo-controlled workspace file
	// may tighten a global opt-out but never loosen it back on.
	if globalDisableShell != nil && *globalDisableShell {
		base.DisableSkillShellExecution = globalDisableShell
	}
	return base
}

// settingsParseWarnings reports settings files that exist but fail to parse;
// otherwise the whole layer (hooks included) is dropped with no signal.
func settingsParseWarnings(workspace string) []hooks.Warning {
	var warns []hooks.Warning
	for _, layer := range settingsLayers(workspace) {
		data, err := os.ReadFile(layer.source)
		if err != nil {
			continue
		}
		var s settings.CodeSettings
		if err := json.Unmarshal(data, &s); err != nil {
			warns = append(warns, hooks.Warning{Source: layer.source,
				Message: fmt.Sprintf("settings file failed to parse and is ignored entirely: %v", err)})
		}
	}
	return warns
}

// LoadHookLayers extracts the raw hooks config from every settings layer, in
// precedence order, for hooks.ParseConfig.
func LoadHookLayers(workspace string) []hooks.Layer {
	var out []hooks.Layer
	for _, layer := range settingsLayers(workspace) {
		s := layer.load()
		if s == nil {
			continue
		}
		out = append(out, hooks.Layer{
			Source:          layer.source,
			UserLevel:       layer.userLevel,
			Hooks:           s.Hooks,
			DisableAllHooks: s.DisableAllHooks,
			AllowedEnvVars:  s.AllowedEnvVars,
		})
	}
	return out
}

// MCPConfigPath returns the file that supplies the effective mcpServers map
// (local > project > .mcp.json > user > global precedence), or "" when none
// configure any. Used for /mcp display, so it resolves to a real file path.
func MCPConfigPath(workspace string) string {
	base := settings.LoadCode()
	if base.WorkspaceTrusted(workspace) {
		for _, p := range []string{
			configdirs.LocalSettings(workspace),
			configdirs.LegacyLocalSettings(workspace),
			configdirs.ProjectSettings(workspace),
			configdirs.LegacyProjectSettings(workspace),
			filepath.Join(workspace, ".mcp.json"),
		} {
			if s := loadLocalCodeSettings(p); s != nil && len(s.MCPServers) > 0 {
				return p
			}
		}
	}
	if userPath, err := configdirs.UserSettings(); err == nil {
		if s := loadLocalCodeSettings(userPath); s != nil && len(s.MCPServers) > 0 {
			return userPath
		}
	}
	if len(base.MCPServers) > 0 {
		if p, err := settings.FilePath(); err == nil {
			return p
		}
	}
	return ""
}

// SaveLastModel persists the last-used model via the shared settings package.
func SaveLastModel(model string) {
	settings.SaveCodeModel(model)
}

// SaveLastAllocation persists the last-used allocation via the shared settings package.
func SaveLastAllocation(allocation string) {
	settings.SaveCodeAllocation(allocation)
}

// SaveLastEffort persists the last-chosen reasoning effort via the shared settings package.
func SaveLastEffort(effort string) {
	settings.SaveCodeEffort(effort)
}

// SaveLastPermissionMode persists the last-chosen permission mode via the shared
// settings package.
func SaveLastPermissionMode(mode string) {
	settings.SaveCodePermissionMode(mode)
}

// SaveLastIncludeCoAuthoredBy persists the co-authored-by trailer preference.
func SaveLastIncludeCoAuthoredBy(enabled bool) {
	settings.SaveCodeIncludeCoAuthoredBy(enabled)
}

// SaveLastAutoScroll persists the full-screen auto-scroll preference.
func SaveLastAutoScroll(enabled bool) {
	settings.SaveCodeAutoScroll(enabled)
}

// SaveLastSubagentModel persists the default model for delegated tasks.
func SaveLastSubagentModel(model string) {
	settings.SaveCodeSubagentModel(model)
}

// SaveLastMouseClicks persists the mouse-click preference.
func SaveLastMouseClicks(enabled bool) {
	settings.SaveCodeMouseClicks(enabled)
}

// SaveLastReduceMotion persists the reduce-motion preference.
func SaveLastReduceMotion(enabled bool) {
	settings.SaveCodeReduceMotion(enabled)
}

// AddSavedAllowRule appends an allow rule to the user-level settings file.
func AddSavedAllowRule(rule string) {
	saved := settings.LoadCode().AllowedTools
	if slices.Contains(saved, rule) {
		return
	}
	settings.SaveCodeAllowedTools(append(saved, rule))
}

// RemoveSavedAllowRule drops an allow rule from the user-level settings file.
// Rules that came from the --allowedTools flag are not stored there, so
// removing them only lasts for the session.
func RemoveSavedAllowRule(rule string) {
	saved := settings.LoadCode().AllowedTools
	filtered := slices.DeleteFunc(slices.Clone(saved), func(s string) bool { return s == rule })
	if len(filtered) != len(saved) {
		settings.SaveCodeAllowedTools(filtered)
	}
}

// SavedTrustedSkills returns persisted trust decisions as canonical dir → hash.
func SavedTrustedSkills() map[string]string {
	saved := settings.LoadCode().TrustedSkills
	trusted := make(map[string]string, len(saved))
	for _, s := range saved {
		if dir := canonicalSkillDir(s.Directory); dir != "" && s.SHA256 != "" {
			trusted[dir] = s.SHA256
		}
	}
	return trusted
}

// AddSavedTrustedSkill records trust for a skill directory at a specific
// complete-bundle hash; re-trusting an edited skill replaces the old hash.
func AddSavedTrustedSkill(dir, hash string) {
	if hash == "" {
		return
	}
	dir = canonicalSkillDir(dir)
	saved := slices.DeleteFunc(slices.Clone(settings.LoadCode().TrustedSkills), func(s settings.TrustedSkill) bool {
		return canonicalSkillDir(s.Directory) == dir
	})
	settings.SaveCodeTrustedSkills(append(saved, settings.TrustedSkill{Directory: dir, SHA256: hash}))
}

func RemoveSavedTrustedSkillDir(dir string) {
	dir = canonicalSkillDir(dir)
	saved := settings.LoadCode().TrustedSkills
	filtered := slices.DeleteFunc(slices.Clone(saved), func(s settings.TrustedSkill) bool {
		return canonicalSkillDir(s.Directory) == dir
	})
	if len(filtered) != len(saved) {
		settings.SaveCodeTrustedSkills(filtered)
	}
}

func applySavedDisabledSkills(skills map[string]Skill) {
	disabled := settings.LoadCode().DisabledSkills
	for name, skill := range skills {
		skill.Disabled = slices.ContainsFunc(disabled, func(saved settings.DisabledSkill) bool {
			return saved.Name == skill.Name &&
				saved.Source == string(skill.Source) &&
				canonicalSkillDir(saved.Directory) == skill.resourceDir()
		})
		skills[name] = skill
	}
}

func setSavedSkillDisabled(skill Skill, disabled bool) {
	dir := skill.resourceDir()
	saved := slices.DeleteFunc(slices.Clone(settings.LoadCode().DisabledSkills), func(entry settings.DisabledSkill) bool {
		return entry.Name == skill.Name &&
			entry.Source == string(skill.Source) &&
			canonicalSkillDir(entry.Directory) == dir
	})
	if disabled {
		saved = append(saved, settings.DisabledSkill{
			Name: skill.Name, Source: string(skill.Source), Directory: dir,
		})
	}
	slices.SortFunc(saved, func(a, b settings.DisabledSkill) int {
		if n := strings.Compare(a.Source, b.Source); n != 0 {
			return n
		}
		if n := strings.Compare(a.Name, b.Name); n != 0 {
			return n
		}
		return strings.Compare(a.Directory, b.Directory)
	})
	settings.SaveCodeDisabledSkills(saved)
}

func loadLocalCodeSettings(path string) *settings.CodeSettings {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var s settings.CodeSettings
	if err := json.Unmarshal(data, &s); err != nil {
		return nil
	}
	return &s
}

func mergeCodeSettings(base *settings.CodeSettings, override *settings.CodeSettings) {
	if override.Model != "" {
		base.Model = override.Model
	}
	if override.Allocation != "" {
		base.Allocation = override.Allocation
	}
	if override.Effort != "" {
		base.Effort = override.Effort
	}
	if override.PermissionMode != "" {
		base.PermissionMode = override.PermissionMode
	}
	// AllowedTools is intentionally not merged: workspace files are
	// repository-controlled, so like TrustedSkills they can never pre-approve
	// tools. Allow rules come from user settings or the --allowedTools flag.
	// RemoteControl is not merged for the same reason; loadRemotePolicy reads
	// it from the user file alone.
	if override.MaxTurnTokens > 0 {
		base.MaxTurnTokens = override.MaxTurnTokens
	}
	if override.MaxTurns > 0 {
		base.MaxTurns = override.MaxTurns
	}
	if override.CompactAt > 0 {
		base.CompactAt = override.CompactAt
	}
	if override.AutoCompactWindow > 0 {
		base.AutoCompactWindow = override.AutoCompactWindow
	}
	if override.SubagentDepth > 0 {
		base.SubagentDepth = override.SubagentDepth
	}
	if override.DisableSubagents != nil {
		base.DisableSubagents = override.DisableSubagents
	}
	if override.SubagentModel != "" {
		base.SubagentModel = override.SubagentModel
	}
	if override.SubagentConcurrency > 0 {
		base.SubagentConcurrency = override.SubagentConcurrency
	}
	if override.SubagentMaxTurns != 0 {
		base.SubagentMaxTurns = override.SubagentMaxTurns
	}
	if override.SubagentTimeoutMinutes != 0 {
		base.SubagentTimeoutMinutes = override.SubagentTimeoutMinutes
	}
	// SessionRetentionDays is deliberately not merged: it is user-level policy
	// over the global session store, and a repo-supplied value would silently
	// delete transcripts from every workspace on the first launch inside it.
	if override.IncludeCoAuthoredBy != nil {
		base.IncludeCoAuthoredBy = override.IncludeCoAuthoredBy
	}
	if len(override.MCPServers) > 0 {
		base.MCPServers = override.MCPServers
	}
	if override.AutoScroll != nil {
		base.AutoScroll = override.AutoScroll
	}
	if override.MouseClicks != nil {
		base.MouseClicks = override.MouseClicks
	}
	if override.ReduceMotion != nil {
		base.ReduceMotion = override.ReduceMotion
	}
	// Hooks accumulate across layers; scalars override.
	for ev, groups := range override.Hooks {
		if base.Hooks == nil {
			base.Hooks = map[string][]json.RawMessage{}
		}
		base.Hooks[ev] = append(base.Hooks[ev], groups...)
	}
	if override.DisableAllHooks != nil {
		base.DisableAllHooks = override.DisableAllHooks
	}
	if len(override.AllowedEnvVars) > 0 {
		base.AllowedEnvVars = append(base.AllowedEnvVars, override.AllowedEnvVars...)
	}
	if override.DisableSkillShellExecution != nil {
		base.DisableSkillShellExecution = override.DisableSkillShellExecution
	}
}
