package code

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/configdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
)

// settingsLayer is one settings source, low-to-high precedence for scalars.
// Hooks are additive across layers; allowedEnvVars is honored from user layers
// only so a cloned repo cannot whitelist secrets for its own http hooks.
type settingsLayer struct {
	source    string
	userLevel bool
	// rules is empty for .mcp.json, a cross-tool file that never carries rules.
	rules permissions.RuleSource
	// hooksOnly layers feed LoadHookLayers but not the scalar settings merge:
	// the vendor-neutral user file is only seeded into code.json once, so its
	// hooks would otherwise be silently ignored after that first launch.
	hooksOnly bool
	// code names the files the user layer's settings come from, from the same read as load.
	code settings.CodeSource
	load func() layerSettings
}

// layerSettings is what a layer's file decoded to: with err set, settings holds at most its MCP servers.
type layerSettings struct {
	settings *settings.CodeSettings
	skipped  settings.MCPServerErrors
	err      error
}

const defaultUserSettingsLabel = "~/.config/pw/code.json"

// Names the file pw code reads the user's allow rules from: code.json, or the older file standing in until a save migrates it.
func userRulesLabel() string {
	if source, _ := settings.ReadSource(); source.File != "" {
		return source.AllowRulesFile()
	}
	return defaultUserSettingsLabel
}

// Names code.json, which a save creates from any older file standing in for it.
func userSettingsLabel() string {
	if p, err := settings.ReadPath(); err == nil {
		return p
	}
	return defaultUserSettingsLabel
}

func settingsLayers(workspace string) []settingsLayer {
	// One read, so the label and the settings come from the same file.
	userData, source, userErr := settings.ReadCode()
	userSource := source.File
	if userSource == "" {
		userSource = defaultUserSettingsLabel
	}
	var layers []settingsLayer
	if p, err := configdirs.UserSettings(); err == nil {
		layers = append(layers, settingsLayer{source: p, userLevel: true, hooksOnly: true, load: func() layerSettings {
			return loadUserSettings(p)
		}})
	}
	layers = append(layers, settingsLayer{
		source: userSource, userLevel: true, rules: permissions.SourceUser, code: source, load: func() layerSettings {
			// Not LoadCode: it returns empty settings for a malformed file, and every layer reports why.
			return parseUserSettings(userData, userErr)
		}},
	)
	mcpPath := filepath.Join(workspace, ".mcp.json")
	layers = append(layers, settingsLayer{source: mcpPath, load: func() layerSettings {
		return loadMCPServersOnly(workspace, mcpPath)
	}})
	for _, l := range []settingsLayer{
		{source: settings.ProjectSettingsPath(workspace, "settings.json"), rules: permissions.SourceProject},
		{source: settings.ProjectSettingsPath(workspace, "settings.local.json"), rules: permissions.SourceLocal},
	} {
		path := l.source
		l.load = func() layerSettings { return loadWorkspaceSettings(workspace, path) }
		layers = append(layers, l)
	}
	return layers
}

// LoadSettings merges code agent settings across the user, project, and local
// layers. MCP servers are also read from the cross-tool standard <workspace>/.mcp.json.
// Workspace layers apply only after the user approved their exact content: a
// cloned repo must not silently set the permission mode, pre-approve tools, or
// add MCP servers. The launch prompt records the answer. The organization's
// settings apply over all of them.
func LoadSettings(workspace string) settings.CodeSettings {
	// WorkspaceSettingsTrust is user-level and deliberately dropped by the
	// workspace merge, so read trust from the full user settings, not from the
	// accumulating base.
	user := settings.LoadCode()
	return loadSettings(user, workspace, user.WorkspaceTrusted(workspace))
}

// loadSettings merges as LoadSettings does, applying the workspace layers when trusted is set.
func loadSettings(user settings.CodeSettings, workspace string, trusted bool) settings.CodeSettings {
	globalDisableShell := user.DisableSkillShellExecution
	var base settings.CodeSettings
	workspaceModel := false
	for _, layer := range settingsLayers(workspace) {
		if layer.hooksOnly {
			continue
		}
		if !layer.userLevel && !trusted {
			continue
		}
		if s := layer.load().settings; s != nil {
			mergeCodeSettings(&base, s)
			workspaceModel = workspaceModel || !layer.userLevel && s.Model != ""
		}
	}
	// Skill shell execution is a trust boundary: a repo-controlled workspace file
	// may tighten a global opt-out but never loosen it back on.
	if globalDisableShell != nil && *globalDisableShell {
		base.DisableSkillShellExecution = globalDisableShell
	}
	// So is the sandbox: a workspace file may turn it on or close loopback, but not the reverse.
	if user.Sandbox != nil || base.Sandbox != nil {
		enabled, localhost := user.SandboxEnabled() || base.SandboxEnabled(), user.SandboxLocalhost() && base.SandboxLocalhost()
		base.Sandbox = &settings.SandboxSettings{Enabled: &enabled, AllowLocalhost: &localhost}
	}
	base.ClaudeModel = user.ClaudeModel
	if !workspaceModel {
		base.Backend = user.Backend
	}
	base.ClaudeAccount = user.ClaudeAccount
	base.DisableClaudeCode = user.DisableClaudeCode
	orgLayer.apply(&base)
	return base
}

// userLevelSettings is the user's own settings with the organization's over them, for keys no workspace file sets.
func userLevelSettings() settings.CodeSettings {
	s := settings.LoadCode()
	orgLayer.apply(&s)
	return s
}

// ruleKinds is the order rules are read and listed in.
var ruleKinds = []permissions.RuleKind{permissions.KindAllow, permissions.KindDeny}

// LoadPermissionRules reads every settings file's rules. A workspace file's allow rules wait for the user's approval; its deny rules only take access away, so they apply at once.
func LoadPermissionRules(workspace string) []permissions.Rule {
	trusted := settings.LoadCode().WorkspaceTrusted(workspace)
	var rules []permissions.Rule
	for _, layer := range settingsLayers(workspace) {
		if layer.hooksOnly || layer.rules == "" {
			continue
		}
		s := layer.load().settings
		if s == nil {
			continue
		}
		for _, kind := range ruleKinds {
			if kind == permissions.KindAllow && !layer.userLevel && !trusted {
				continue
			}
			// Cleaned like a skill's allowed-tools: /permissions prints rules back as a numbered list.
			for _, raw := range sanitizeMetadataList(s.Rules(string(kind))) {
				rules = append(rules, permissions.Rule{Raw: raw, Source: layer.rules, Kind: kind})
			}
		}
	}
	return rules
}

// settingsDirectory is one permissions.additionalDirectories entry that names an existing directory.
type settingsDirectory struct {
	dir    string // canonical
	source permissions.RuleSource
}

// loadSettingsDirectories reads each settings file's additional directories, relative ones against the workspace. A workspace file's wait for the user's approval, as its allow rules do.
func loadSettingsDirectories(workspace string) []settingsDirectory {
	trusted := settings.LoadCode().WorkspaceTrusted(workspace)
	var out []settingsDirectory
	for _, layer := range settingsLayers(workspace) {
		if layer.hooksOnly || layer.rules == "" || (!layer.userLevel && !trusted) {
			continue
		}
		s := layer.load().settings
		if s == nil {
			continue
		}
		for _, entry := range s.Rules(settings.AdditionalDirectoriesKey) {
			if dir, err := resolveDir("permissions.additionalDirectories entry", resolveWorkspacePath(workspace, entry)); err == nil {
				out = append(out, settingsDirectory{dir: dir, source: layer.rules})
			}
		}
	}
	return out
}

// directorySources names the settings files listing dir; none means it is open for this session only.
func directorySources(workspace, dir string) []permissions.RuleSource {
	dir = canonicalizePath(dir)
	var sources []permissions.RuleSource
	for _, d := range loadSettingsDirectories(workspace) {
		if d.dir == dir && !slices.Contains(sources, d.source) {
			sources = append(sources, d.source)
		}
	}
	return sources
}

// sessionAddDirs resolves a session's directories, relative ones against the workspace: the requested ones, which must exist, then kept ones (what an unloaded session had open), which drop out once gone, then the settings' own, each once.
func sessionAddDirs(workspace string, requested, kept []string) ([]string, error) {
	var dirs []string
	add := func(dir string) {
		if !slices.ContainsFunc(dirs, func(d string) bool { return canonicalizePath(d) == canonicalizePath(dir) }) {
			dirs = append(dirs, dir)
		}
	}
	for _, entry := range requested {
		dir, err := resolveDir("--add-dir", resolveWorkspacePath(workspace, entry))
		if err != nil {
			return nil, err
		}
		add(dir)
	}
	for _, entry := range kept {
		if dir, err := resolveDir("directory", entry); err == nil {
			add(dir)
		}
	}
	for _, d := range loadSettingsDirectories(workspace) {
		add(d.dir)
	}
	return dirs, nil
}

func ruleSourceLabel(workspace string, source permissions.RuleSource) string {
	if source == permissions.SourceUser {
		return string(source) + " (" + userRulesLabel() + ")"
	}
	for _, layer := range settingsLayers(workspace) {
		if layer.rules != "" && layer.rules == source {
			return string(source) + " (" + layer.source + ")"
		}
	}
	return "this session (--allowedTools)"
}

// Without this a broken layer, hooks included, would drop with no signal.
func settingsParseWarnings(workspace string) []hooks.Warning {
	var warns []hooks.Warning
	for _, layer := range settingsLayers(workspace) {
		loaded := layer.load()
		s, err := loaded.settings, loaded.err
		// The agents dir's servers reach a session only through code.json's layer, which names any it skips.
		if !layer.hooksOnly {
			for _, name := range slices.Sorted(maps.Keys(loaded.skipped)) {
				warns = append(warns, hooks.Warning{Source: layer.mcpServerFile(name),
					Message: fmt.Sprintf("MCP server %q is skipped: %v", name, loaded.skipped[name])})
			}
		}
		switch {
		case err != nil && s != nil && !layer.hooksOnly:
			warns = append(warns, hooks.Warning{Source: layer.source,
				Message: fmt.Sprintf("settings file is ignored except its mcpServers: %v", err)})
		case err != nil && !os.IsNotExist(err):
			warns = append(warns, hooks.Warning{Source: layer.source,
				Message: fmt.Sprintf("settings file is ignored entirely: %v", err)})
		case s != nil && layer.hooksOnly:
			// The seed is copied once, so rules added to it later are read by nothing.
			for _, kind := range ruleKinds {
				effective := settings.LoadCode().Rules(string(kind))
				if missing := slices.DeleteFunc(slices.Clone(s.Rules(string(kind))), func(r string) bool {
					return slices.Contains(effective, r)
				}); len(missing) > 0 {
					warns = append(warns, hooks.Warning{Source: layer.source,
						Message: fmt.Sprintf("the %s rules %v here are not read; pw code reads %s rules from %s", kind, missing, kind, userRulesLabel())})
				}
			}
		case s != nil && len(s.LegacyAllowedTools) > 0:
			warns = append(warns, hooks.Warning{Source: layer.source,
				Message: "allowedTools is not read here; move the rules to permissions.allow"})
		}
		if s == nil {
			continue
		}
		if layer.rules != "" && !layer.hooksOnly {
			warns = append(warns, ruleWarnings(layer.source, s)...)
		}
		if keys := s.UnenforcedPermissionKeys(); len(keys) > 0 {
			warns = append(warns, hooks.Warning{Source: layer.source,
				Message: strings.Join(keys, " and ") + " is not enforced yet; only permissions.allow, permissions.deny and permissions.additionalDirectories are read"})
		}
		warns = append(warns, privateNetworkWarnings(layer, s.WebFetchAllowedPrivateNetworks)...)
	}
	return warns
}

func privateNetworkWarnings(layer settingsLayer, entries []string) []hooks.Warning {
	if len(entries) == 0 {
		return nil
	}
	if !layer.userLevel || layer.hooksOnly {
		return []hooks.Warning{{Source: layer.source,
			Message: "webFetchAllowedPrivateNetworks is ignored here; pw code reads it only from " + userSettingsLabel()}}
	}
	var warns []hooks.Warning
	for _, entry := range entries {
		if _, ok := parsePrivateNetwork(entry); !ok {
			warns = append(warns, hooks.Warning{Source: layer.source,
				Message: fmt.Sprintf("webFetchAllowedPrivateNetworks entry %q is skipped: it is not an IP address or CIDR range", entry)})
		}
	}
	return warns
}

// ruleWarnings names the rules a file lists that pw code skips, and the deny rules that can match nothing.
func ruleWarnings(source string, s *settings.CodeSettings) []hooks.Warning {
	var warns []hooks.Warning
	for _, kind := range ruleKinds {
		for _, raw := range s.Rules(string(kind)) {
			if _, err := permissions.ParseEntry(raw); err != nil {
				warns = append(warns, hooks.Warning{Source: source, Message: "Skipped " + err.Error()})
				continue
			}
			if reason := permissions.Unenforceable(raw); kind == permissions.KindDeny && reason != "" {
				warns = append(warns, hooks.Warning{Source: source, Message: fmt.Sprintf("Permission deny rule %q %s", raw, reason)})
			}
		}
	}
	return warns
}

// LoadHookLayers extracts the raw hooks config from every settings layer, in
// precedence order, for hooks.ParseConfig.
func LoadHookLayers(workspace string) []hooks.Layer {
	var out []hooks.Layer
	for _, layer := range settingsLayers(workspace) {
		s := layer.load().settings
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

// MCPConfigPaths resolves real file paths, not layer labels, since /mcp shows them.
func MCPConfigPaths(workspace string) map[string]string {
	return mcpConfigPaths(workspace, settings.LoadCode().WorkspaceTrusted(workspace))
}

func mcpConfigPaths(workspace string, trusted bool) map[string]string {
	for _, layer := range slices.Backward(settingsLayers(workspace)) {
		// The agents dir's user file feeds only hooks.
		if layer.hooksOnly || (!layer.userLevel && !trusted) {
			continue
		}
		s := layer.load().settings
		if s == nil || len(s.MCPServers) == 0 {
			continue
		}
		files := make(map[string]string, len(s.MCPServers))
		for name := range s.MCPServers {
			files[name] = layer.mcpServerFile(name)
		}
		return files
	}
	return nil
}

// projectMCPServers is what workspace's own files define, approved or not: the last layer naming any wins, as in LoadSettings.
func projectMCPServers(workspace string) map[string]settings.MCPServerConfig {
	var servers map[string]settings.MCPServerConfig
	for _, layer := range settingsLayers(workspace) {
		if layer.userLevel {
			continue
		}
		if s := layer.load().settings; s != nil && len(s.MCPServers) > 0 {
			servers = s.MCPServers
		}
	}
	return servers
}

// mcpServersAt is what a session that launched in launch runs while working in dir, with the file each comes from:
// launch's what it started with. A worktree defining the same project servers as launch, whose settings are approved,
// carries that approval, as project hooks do. It reports false while a worktree defines project servers nobody has
// decided on, for the session to keep what it runs.
func mcpServersAt(dir, launch string) (map[string]settings.MCPServerConfig, map[string]string, bool) {
	user := settings.LoadCode()
	trusted := user.WorkspaceTrusted(dir)
	if own := projectMCPServers(dir); !trusted && dir != launch && len(own) > 0 {
		switch {
		case user.WorkspaceTrusted(launch) && reflect.DeepEqual(own, projectMCPServers(launch)):
			trusted = true
		case !user.WorkspaceTrustDecided(dir):
			return nil, nil, false
		}
	}
	return loadSettings(user, dir, trusted).MCPServers, mcpConfigPaths(dir, trusted), true
}

// mcpServerFile names the file server name comes from as pw code mcp list names it, since older files stand in until code.json exists.
func (l settingsLayer) mcpServerFile(name string) string {
	if l.code.File != "" {
		return l.code.Of("mcpServers", name)
	}
	return l.source
}

// SaveLastModel persists the last-used model via the shared settings package.
func SaveLastModel(model string) error {
	if serverapi.IsClaudeModel(model) {
		return settings.SaveCodeClaudeModel(model)
	}
	return settings.SaveCodeModel(model)
}

// SaveLastAllocation persists the last-used allocation via the shared settings package.
func SaveLastAllocation(allocation string) error {
	return settings.SaveCodeAllocation(allocation)
}

// SaveLastEffort persists the last-chosen reasoning effort via the shared settings package.
func SaveLastEffort(effort string) error {
	return settings.SaveCodeEffort(effort)
}

// SaveLastPermissionMode persists the last-chosen permission mode via the shared
// settings package.
func SaveLastPermissionMode(mode string) error {
	return settings.SaveCodePermissionMode(mode)
}

// SaveLastIncludeCoAuthoredBy persists the co-authored-by trailer preference.
func SaveLastIncludeCoAuthoredBy(enabled bool) error {
	return settings.SaveCodeIncludeCoAuthoredBy(enabled)
}

// SaveLastAutoScroll persists the full-screen auto-scroll preference.
func SaveLastAutoScroll(enabled bool) error {
	return settings.SaveCodeAutoScroll(enabled)
}

// SaveLastSubagentModel persists the default model for delegated tasks.
func SaveLastSubagentModel(model string) error {
	return settings.SaveCodeSubagentModel(model)
}

// SaveLastMouseClicks persists the mouse-click preference.
func SaveLastMouseClicks(enabled bool) error {
	return settings.SaveCodeMouseClicks(enabled)
}

// SaveLastReduceMotion persists the reduce-motion preference.
func SaveLastReduceMotion(enabled bool) error {
	return settings.SaveCodeReduceMotion(enabled)
}

// A --allowedTools rule has no file, so a cli source is a no-op here.
// updateSavedRules edits permissions.<key> (allow, deny or additionalDirectories) in source's settings file.
func updateSavedRules(ctx context.Context, workspace string, source permissions.RuleSource, key string, mutate func(rules []string) []string) error {
	switch source {
	case permissions.SourceUser:
		return settings.UpdateCodeRules(key, mutate)
	case permissions.SourceProject:
		return settings.SaveWorkspaceRules(ctx, workspace, "settings.json", key, mutate)
	case permissions.SourceLocal:
		return settings.SaveWorkspaceRules(ctx, workspace, "settings.local.json", key, mutate)
	}
	return nil
}

// The session holds the sanitized text, so a file rule with a stripped character must match too.
func sameRule(rule string) func(string) bool {
	return func(s string) bool { return s == rule || sanitizeMetadataText(s) == rule }
}

func removeRule(rule string) func([]string) []string {
	return func(rules []string) []string { return slices.DeleteFunc(rules, sameRule(rule)) }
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
func AddSavedTrustedSkill(dir, hash string) error {
	if hash == "" {
		return nil
	}
	dir = canonicalSkillDir(dir)
	canonical := canonicalTrustedSkillDirs()
	return settings.UpdateCodeTrustedSkills(func(saved []settings.TrustedSkill) []settings.TrustedSkill {
		return append(withoutTrustedSkillDir(saved, dir, canonical), settings.TrustedSkill{Directory: dir, SHA256: hash})
	})
}

func RemoveSavedTrustedSkillDir(dir string) error {
	dir = canonicalSkillDir(dir)
	canonical := canonicalTrustedSkillDirs()
	return settings.UpdateCodeTrustedSkills(func(saved []settings.TrustedSkill) []settings.TrustedSkill {
		return withoutTrustedSkillDir(saved, dir, canonical)
	})
}

func canonicalTrustedSkillDirs() map[string]string {
	return canonicalSkillDirs(settings.LoadCode().TrustedSkills, func(s settings.TrustedSkill) string { return s.Directory })
}

func withoutTrustedSkillDir(saved []settings.TrustedSkill, dir string, canonical map[string]string) []settings.TrustedSkill {
	return slices.DeleteFunc(saved, func(s settings.TrustedSkill) bool {
		return sameSkillDir(canonical, s.Directory, dir)
	})
}

// canonicalSkillDirs runs before the settings lock, so a hung mount cannot hold every save.
func canonicalSkillDirs[T any](saved []T, dir func(T) string) map[string]string {
	canonical := make(map[string]string, len(saved))
	for _, s := range saved {
		canonical[dir(s)] = canonicalSkillDir(dir(s))
	}
	return canonical
}

// sameSkillDir reports whether saved is dir, comparing an entry newer than canonical as written.
func sameSkillDir(canonical map[string]string, saved, dir string) bool {
	c, ok := canonical[saved]
	return saved == dir || (ok && c == dir)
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

func setSavedSkillDisabled(skill Skill, disabled bool) error {
	dir := skill.resourceDir()
	canonical := canonicalSkillDirs(settings.LoadCode().DisabledSkills, func(s settings.DisabledSkill) string { return s.Directory })
	return settings.UpdateCodeDisabledSkills(func(saved []settings.DisabledSkill) []settings.DisabledSkill {
		saved = slices.DeleteFunc(saved, func(entry settings.DisabledSkill) bool {
			return entry.Name == skill.Name &&
				entry.Source == string(skill.Source) &&
				sameSkillDir(canonical, entry.Directory, dir)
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
		return saved
	})
}

// The user's own file: symlinked dotfiles are fine and no digest covers it.
func loadUserSettings(path string) layerSettings {
	return parseUserSettings(os.ReadFile(path))
}

func parseUserSettings(data []byte, err error) layerSettings {
	if err != nil {
		return layerSettings{err: err}
	}
	loaded := parseCodeSettings(data)
	if loaded.settings != nil {
		loaded.settings.FoldLegacyAllowedTools()
	}
	return loaded
}

// Repository-controlled, so it applies only as the trust digest hashed it.
func loadWorkspaceSettings(workspace, path string) layerSettings {
	data, err := settings.ReadWorkspaceSettingsFile(workspace, path)
	if err != nil {
		return layerSettings{err: err}
	}
	return parseCodeSettings(data)
}

// Other keys would let a repo set the mode or add hooks through the one file the prompt has no rules to itemize.
func loadMCPServersOnly(workspace, path string) layerSettings {
	data, err := settings.ReadWorkspaceSettingsFile(workspace, path)
	if err != nil {
		return layerSettings{err: err}
	}
	decoded, err := settings.DecodeSettings(data)
	if err != nil {
		return layerSettings{err: err}
	}
	return layerSettings{settings: &settings.CodeSettings{MCPServers: decoded.Settings.MCPServers}, skipped: decoded.Skipped}
}

// The MCP servers decode apart from the rest, as pw code mcp reads them, so neither hides the other.
func parseCodeSettings(data []byte) layerSettings {
	decoded, err := settings.DecodeSettings(data)
	switch {
	case err != nil:
		return layerSettings{err: err}
	case decoded.Err != nil && len(decoded.Settings.MCPServers) == 0:
		return layerSettings{skipped: decoded.Skipped, err: decoded.Err}
	}
	return layerSettings{settings: &decoded.Settings, skipped: decoded.Skipped, err: decoded.Err}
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
	// Permissions and RemoteControl are never merged: LoadPermissionRules and loadRemotePolicy read them by layer.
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
	if override.PromptBackgroundWaitMinutes != 0 {
		base.PromptBackgroundWaitMinutes = override.PromptBackgroundWaitMinutes
	}
	if override.Sandbox != nil {
		merged := settings.SandboxSettings{}
		if base.Sandbox != nil {
			merged = *base.Sandbox
		}
		if override.Sandbox.Enabled != nil {
			merged.Enabled = override.Sandbox.Enabled
		}
		if override.Sandbox.AllowLocalhost != nil {
			merged.AllowLocalhost = override.Sandbox.AllowLocalhost
		}
		base.Sandbox = &merged
	}
	if override.Worktree != nil && override.Worktree.BaseRef != "" {
		base.Worktree = &settings.WorktreeSettings{BaseRef: override.Worktree.BaseRef}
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
	if len(override.Announcements) > 0 {
		base.Announcements = override.Announcements
	}
	if override.AwaySummaryEnabled != nil {
		base.AwaySummaryEnabled = override.AwaySummaryEnabled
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
