// Package config reads piko's settings files and merges them in order of precedence. A workspace's own files wait for the user's approval, except their ask and deny rules, which apply at once. Layers and HookLayers return unapproved files too, so a caller that applies what they return must check for approval first, in the same Config.
package config

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/orgsettings"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/settings"
)

// Layer is one settings source. Layers are ordered low-to-high in precedence for scalars.
// Hooks are additive across layers; allowedEnvVars is honored from user layers
// only so a cloned repo cannot whitelist secrets for its own http hooks.
type Layer struct {
	Source    string
	UserLevel bool
	// Rules is empty for a file whose rules piko doesn't read: .mcp.json, a cross-tool file that never carries any, and the vendor-neutral user file.
	Rules permissions.RuleSource
	// hooksOnly layers feed HookLayers but not the scalar settings merge:
	// the vendor-neutral user file is only seeded into code.json once, so its
	// hooks would otherwise be silently ignored after that first launch.
	hooksOnly bool
	// approved says that all the file sets may apply: it is the user's own, or they approved it.
	approved bool
	load     func() layerSettings
}

// Settings is what the layer's file sets, without any malformed MCP server. When another key is malformed it holds only the MCP servers, and it is nil when there are none or the file can't be read.
func (l Layer) Settings() *settings.CodeSettings { return l.load().settings }

// layerSettings is what a layer's file decoded to: with err set, settings holds at most its MCP servers.
type layerSettings struct {
	settings *settings.CodeSettings
	skipped  settings.MCPServerErrors
	err      error
	// stale is why the file can't be read, when the rest is what piko last read from it.
	stale *settings.StaleError
}

const defaultUserSettingsLabel = "~/.config/pw/code.json"

// Organization holds the organization's piko settings, which replace the member's own key by key.
var Organization orgsettings.Layer

// Names the file piko reads the user's allow rules from: code.json, or the older file standing in until a save migrates it.
func userRulesLabel() string {
	if source, _ := settings.ReadSource(); source != "" {
		return source
	}
	return defaultUserSettingsLabel
}

// UserSettingsLabel names code.json, which a save creates from any older file standing in for it.
func UserSettingsLabel() string {
	if p, err := settings.ReadPath(); err == nil {
		return p
	}
	return defaultUserSettingsLabel
}

// Config is the settings for a workspace, all as one settings.Snapshot has them. An operation that uses more than one part of them takes them from one Config, so that what applies is what the approval was checked for.
type Config struct{ Files *settings.Snapshot }

// Read is the Config of workspace, for an operation that starts something with it. It waits for the files another program holds until ctx is done, and for a minute at most in all.
func Read(ctx context.Context, workspace string) Config {
	return Config{settings.ReadSnapshot(ctx, workspace)}
}

// Recent is Read for an operation in something that runs. A held file is as this process last read it, and only one it never read is waited for.
func Recent(ctx context.Context, workspace string) Config {
	return Config{settings.RecentSnapshot(ctx, workspace)}
}

// Now is Recent for a caller that can't wait at all.
func Now(workspace string) Config {
	return Config{settings.RecentSnapshot(regularfile.NoWait, workspace)}
}

// Layers are the settings files piko reads in workspace, whether or not they exist or the user approved them.
func (c Config) Layers() []Layer {
	user, shared := c.Files.User, c.Files.AgentsDir
	var layers []Layer
	if shared.Source != "" {
		layers = append(layers, Layer{Source: shared.Source, UserLevel: true, hooksOnly: true, approved: true, load: func() layerSettings {
			return parseUserSettings(shared.Data, shared.Err)
		}})
	}
	layers = append(layers, Layer{
		Source: cmp.Or(user.Source, defaultUserSettingsLabel), UserLevel: true, Rules: permissions.SourceUser, approved: true, load: func() layerSettings {
			// Not the snapshot's Code: it is empty for a malformed file, and every layer reports why.
			return parseUserSettings(user.Data, user.Err)
		}},
	)
	mcp, project, local := c.Files.SettingsPaths()
	for _, l := range []struct {
		path  string
		rules permissions.RuleSource
		parse func([]byte) layerSettings
	}{
		{mcp, "", parseMCPServersOnly},
		{project, permissions.SourceProject, parseCodeSettings},
		{local, permissions.SourceLocal, parseCodeSettings},
	} {
		data, err := c.Files.Settings(l.path)
		stale, ok := errors.AsType[*settings.StaleError](err)
		layers = append(layers, Layer{
			Source: l.path, Rules: l.rules, approved: c.Files.Approved() && (!ok || !stale.Uncovered),
			load: func() layerSettings { return parseRead(data, err, l.parse) },
		})
	}
	return layers
}

// Load merges code agent settings across the user, project, and local
// layers. MCP servers are also read from the cross-tool standard <workspace>/.mcp.json.
// Workspace layers apply only after the user approved their exact content: a
// cloned repo must not silently set the permission mode, pre-approve tools, or
// add MCP servers. The launch prompt records the answer. The organization's
// settings apply over all of them.
func Load(workspace string) settings.CodeSettings { return Now(workspace).Settings() }

// Settings is Load.
func (c Config) Settings() settings.CodeSettings { return merge(c.Files.Code(), c.Layers()) }

// merge merges as Load does.
func merge(user settings.CodeSettings, layers []Layer) settings.CodeSettings {
	globalDisableShell := user.DisableSkillShellExecution
	base := settings.CodeSettings{Sandbox: user.Sandbox}
	workspaceModel := false
	for _, layer := range layers {
		if layer.hooksOnly || !layer.approved {
			continue
		}
		if s := layer.Settings(); s != nil {
			mergeCodeSettings(&base, s)
			if !layer.UserLevel {
				base.Sandbox = base.Sandbox.WithWorkspace(s.Sandbox)
				workspaceModel = workspaceModel || s.Model != ""
			}
		}
	}
	// Skill shell execution is a trust boundary: a repo-controlled workspace file
	// may tighten a global opt-out but never loosen it back on.
	if globalDisableShell != nil && *globalDisableShell {
		base.DisableSkillShellExecution = globalDisableShell
	}
	base.ClaudeModel = user.ClaudeModel
	base.AntigravityModel = user.AntigravityModel
	if !workspaceModel {
		base.Backend = user.Backend
	}
	base.ClaudeAccount = user.ClaudeAccount
	base.AntigravityAccount = user.AntigravityAccount
	base.DisableClaudeCode = user.DisableClaudeCode
	base.DisableAntigravity = user.DisableAntigravity
	Organization.Apply(&base)
	base.TightenSandbox(settings.LoadSystemCode().Sandbox)
	return base
}

// LoadUser is the user's own settings with the organization's over them, for keys no workspace file sets.
func LoadUser() settings.CodeSettings {
	s := settings.LoadCode()
	Organization.Apply(&s)
	return s
}

// RuleKinds is the order rules are read and listed in.
var RuleKinds = []permissions.RuleKind{permissions.KindAllow, permissions.KindAsk, permissions.KindDeny}

// PermissionRules reads every settings file's rules. A workspace file's allow rules wait for the user's approval; its ask and deny rules only take access away, so they apply at once.
func (c Config) PermissionRules() []permissions.Rule {
	var rules []permissions.Rule
	for _, layer := range c.Layers() {
		if layer.hooksOnly || layer.Rules == "" {
			continue
		}
		s := layer.Settings()
		if s == nil {
			continue
		}
		for _, kind := range RuleKinds {
			if kind == permissions.KindAllow && !layer.approved {
				continue
			}
			// Cleaned like a skill's allowed-tools: /permissions prints rules back as a numbered list.
			for _, raw := range textutil.SanitizeMetadataList(s.Rules(string(kind))) {
				rules = append(rules, permissions.Rule{Raw: raw, Source: layer.Rules, Kind: kind})
			}
		}
	}
	return rules
}

// Directory is one permissions.additionalDirectories entry that names an existing directory.
type Directory struct {
	Path   string // canonical
	Source permissions.RuleSource
}

// Directories reads each settings file's additional directories, relative ones against the workspace. A workspace file's wait for the user's approval, as its allow rules do.
func (c Config) Directories() []Directory {
	workspace := c.Files.Workspace()
	var out []Directory
	for _, layer := range c.Layers() {
		if layer.hooksOnly || layer.Rules == "" || !layer.approved {
			continue
		}
		s := layer.Settings()
		if s == nil {
			continue
		}
		for _, entry := range s.Rules(settings.AdditionalDirectoriesKey) {
			if dir, ok := existingDir(fspath.ExpandFrom(workspace, entry)); ok {
				out = append(out, Directory{Path: dir, Source: layer.Rules})
			}
		}
	}
	return out
}

// existingDir is p made absolute, its symbolic links resolved, and false when it names no directory.
func existingDir(p string) (string, bool) {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if info, err := os.Stat(p); err != nil || !info.IsDir() {
		return "", false
	}
	return fspath.Canonicalize(p), true
}

// DirectorySources names the settings files listing dir; none means it is open for this session only.
func DirectorySources(workspace, dir string) []permissions.RuleSource {
	dir = fspath.Canonicalize(dir)
	var sources []permissions.RuleSource
	for _, d := range Now(workspace).Directories() {
		if d.Path == dir && !slices.Contains(sources, d.Source) {
			sources = append(sources, d.Source)
		}
	}
	return sources
}

// RuleSourceLabel names a rule's source with the file it is in, as /permissions shows it.
func RuleSourceLabel(workspace string, source permissions.RuleSource) string {
	if source == permissions.SourceUser {
		return string(source) + " (" + userRulesLabel() + ")"
	}
	for _, layer := range Now(workspace).Layers() {
		if layer.Rules != "" && layer.Rules == source {
			return string(source) + " (" + layer.Source + ")"
		}
	}
	return "this session (--allowedTools)"
}

// Warnings lists what piko skips or ignores in the settings files. Without it a broken layer, hooks included, would drop with no signal.
func (c Config) Warnings() []hooks.Warning {
	var warns []hooks.Warning
	if err := c.Files.LocalUnsure(); err != nil {
		_, _, local := c.Files.SettingsPaths()
		warns = append(warns, hooks.Warning{Source: local,
			Message: fmt.Sprintf("piko can't tell whether this is the settings.local.json of the repository: %v", err)})
	}
	for _, layer := range c.Layers() {
		loaded := layer.load()
		s, err := loaded.settings, loaded.err
		if stale := loaded.stale; stale != nil {
			message := "settings file can't be read, so piko goes on with what it last read from it"
			switch {
			case stale.Uncovered:
				message = "settings file can't be read, so piko goes on with the ask and deny rules it last read from it"
			case stale.StandsIn:
				message = "piko goes on with this file, as it can't tell whether your own settings file has taken its place"
			}
			warns = append(warns, hooks.Warning{Source: layer.Source, Message: fmt.Sprintf("%s: %v", message, stale)})
		}
		// The agents dir's servers reach a session only through code.json's layer, which names any it skips.
		if !layer.hooksOnly {
			for _, name := range slices.Sorted(maps.Keys(loaded.skipped)) {
				warns = append(warns, hooks.Warning{Source: layer.Source,
					Message: fmt.Sprintf("MCP server %q is skipped: %v", name, loaded.skipped[name])})
			}
		}
		switch {
		case err != nil && s != nil && !layer.hooksOnly:
			warns = append(warns, hooks.Warning{Source: layer.Source,
				Message: fmt.Sprintf("settings file is ignored except its mcpServers: %v", err)})
		case err != nil && !os.IsNotExist(err):
			warns = append(warns, hooks.Warning{Source: layer.Source,
				Message: fmt.Sprintf("settings file is ignored entirely: %v", err)})
		case s != nil && layer.hooksOnly:
			// The seed is copied once, so rules added to it later are read by nothing.
			for _, kind := range RuleKinds {
				effective := settings.LoadCode().Rules(string(kind))
				if missing := slices.DeleteFunc(slices.Clone(s.Rules(string(kind))), func(r string) bool {
					return slices.Contains(effective, r)
				}); len(missing) > 0 {
					warns = append(warns, hooks.Warning{Source: layer.Source,
						Message: fmt.Sprintf("the %s rules %v here are not read; piko reads %s rules from %s", kind, missing, kind, userRulesLabel())})
				}
			}
		case s != nil && len(s.LegacyAllowedTools) > 0:
			warns = append(warns, hooks.Warning{Source: layer.Source,
				Message: "allowedTools is not read here; move the rules to permissions.allow"})
		}
		if s == nil {
			continue
		}
		if layer.Rules != "" && !layer.hooksOnly {
			warns = append(warns, ruleWarnings(layer.Source, s)...)
		}
		warns = append(warns, privateNetworkWarnings(layer, s.WebFetchAllowedPrivateNetworks)...)
	}
	return warns
}

func privateNetworkWarnings(layer Layer, entries []string) []hooks.Warning {
	if len(entries) == 0 {
		return nil
	}
	if !layer.UserLevel || layer.hooksOnly {
		return []hooks.Warning{{Source: layer.Source,
			Message: "webFetchAllowedPrivateNetworks is ignored here; piko reads it only from " + UserSettingsLabel()}}
	}
	var warns []hooks.Warning
	for _, entry := range entries {
		if _, ok := ParsePrivateNetwork(entry); !ok {
			warns = append(warns, hooks.Warning{Source: layer.Source,
				Message: fmt.Sprintf("webFetchAllowedPrivateNetworks entry %q is skipped: it is not an IP address or CIDR range", entry)})
		}
	}
	return warns
}

// ruleWarnings names the rules a file lists that piko skips, and the ask and deny rules that can match nothing.
func ruleWarnings(source string, s *settings.CodeSettings) []hooks.Warning {
	var warns []hooks.Warning
	for _, kind := range RuleKinds {
		for _, raw := range s.Rules(string(kind)) {
			if _, err := permissions.ParseEntry(raw); err != nil {
				warns = append(warns, hooks.Warning{Source: source, Message: "Skipped " + err.Error()})
				continue
			}
			if reason := permissions.Unenforceable(raw); kind != permissions.KindAllow && reason != "" {
				warns = append(warns, hooks.Warning{Source: source, Message: fmt.Sprintf("Permission %s rule %q %s", kind, raw, reason)})
			}
		}
	}
	return warns
}

// HookLayers extracts the raw hooks config from every settings layer, in
// precedence order, for hooks.ParseConfig.
func (c Config) HookLayers() []hooks.Layer {
	var out []hooks.Layer
	for _, layer := range c.Layers() {
		s := layer.Settings()
		if s == nil {
			continue
		}
		out = append(out, hooks.Layer{
			Source:          layer.Source,
			UserLevel:       layer.UserLevel,
			Hooks:           s.Hooks,
			DisableAllHooks: s.DisableAllHooks,
			AllowedEnvVars:  s.AllowedEnvVars,
		})
	}
	return out
}

// MCPConfigPaths resolves real file paths, not layer labels, since /mcp shows them.
func (c Config) MCPConfigPaths() map[string]string { return mcpConfigPaths(c.Layers()) }

func mcpConfigPaths(layers []Layer) map[string]string {
	for _, layer := range slices.Backward(layers) {
		// The agents dir's user file feeds only hooks.
		if layer.hooksOnly || !layer.approved {
			continue
		}
		s := layer.Settings()
		if s == nil || len(s.MCPServers) == 0 {
			continue
		}
		files := make(map[string]string, len(s.MCPServers))
		for name := range s.MCPServers {
			files[name] = layer.Source
		}
		return files
	}
	return nil
}

// Approves reports whether all that source's settings file sets may apply. Not all of a workspace's may once the user approved it, as piko can hold rules from before a file grew larger than an approval covers.
func (c Config) Approves(source permissions.RuleSource) bool {
	return slices.ContainsFunc(c.Layers(), func(l Layer) bool { return l.Rules == source && l.approved })
}

// projectMCPServers is what a workspace's own files among layers define: the last layer naming any wins, as in Load. Unless approvedOnly, unapproved files count too.
func projectMCPServers(layers []Layer, approvedOnly bool) map[string]settings.MCPServerConfig {
	var servers map[string]settings.MCPServerConfig
	for _, layer := range layers {
		if layer.UserLevel || approvedOnly && !layer.approved {
			continue
		}
		if s := layer.Settings(); s != nil && len(s.MCPServers) > 0 {
			servers = s.MCPServers
		}
	}
	return servers
}

// MCPServersAt is what a session that launched in launch runs while working in c's workspace, with the file each comes from:
// launch's what it started with. A worktree defining the same project servers as launch, whose settings are approved,
// carries that approval, as project hooks do. It reports false while a worktree defines project servers nobody has
// decided on, for the session to keep what it runs.
func (c Config) MCPServersAt(launch string) (map[string]settings.MCPServerConfig, map[string]string, bool) {
	layers := c.Layers()
	if own := projectMCPServers(layers, false); !c.Files.Approved() && c.Files.Workspace() != launch && len(own) > 0 {
		switch {
		case reflect.DeepEqual(own, projectMCPServers(Now(launch).Layers(), true)):
			for i := range layers {
				layers[i].approved = true
			}
		case !c.Files.Decided():
			return nil, nil, false
		}
	}
	return merge(c.Files.Code(), layers).MCPServers, mcpConfigPaths(layers), true
}

// UpdateRules edits permissions.<key> (allow, ask, deny or additionalDirectories) in source's settings file.
// A --allowedTools rule has no file, so a cli source is a no-op here.
func UpdateRules(ctx context.Context, workspace string, source permissions.RuleSource, key string, mutate func(rules []string) []string) error {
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

// SameRule matches a saved rule to the one the session holds, which is sanitized, so a file rule with a stripped character must match too.
func SameRule(rule string) func(string) bool {
	return func(s string) bool { return s == rule || textutil.SanitizeMetadata(s) == rule }
}

// RemoveRule drops the saved rules that SameRule matches.
func RemoveRule(rule string) func([]string) []string {
	return func(rules []string) []string { return slices.DeleteFunc(rules, SameRule(rule)) }
}

func parseUserSettings(data []byte, err error) layerSettings {
	loaded := parseRead(data, err, parseCodeSettings)
	if loaded.settings != nil {
		loaded.settings.FoldLegacyAllowedTools()
	}
	return loaded
}

// parseRead parses what reading a settings file returned: its content, or, with a settings.StaleError, what was last read from it.
func parseRead(data []byte, err error, parse func([]byte) layerSettings) layerSettings {
	stale, ok := errors.AsType[*settings.StaleError](err)
	if err != nil && !ok {
		return layerSettings{err: err}
	}
	loaded := parse(data)
	loaded.stale = stale
	return loaded
}

// Other keys would let a repo set the mode or add hooks through the one file the prompt has no rules to itemize.
func parseMCPServersOnly(data []byte) layerSettings {
	decoded, err := settings.DecodeSettings(data)
	if err != nil {
		return layerSettings{err: err}
	}
	return layerSettings{settings: &settings.CodeSettings{MCPServers: decoded.Settings.MCPServers}, skipped: decoded.Skipped}
}

// The MCP servers decode apart from the rest, as pw piko mcp reads them, so neither hides the other.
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
	// Permissions and RemoteControl are never merged: PermissionRules and the remote policy read them by layer.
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
	if override.SubagentDailyLimit > 0 {
		base.SubagentDailyLimit = override.SubagentDailyLimit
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

// ParsePrivateNetwork reads one webFetchAllowedPrivateNetworks entry, an IP address or a CIDR range.
func ParsePrivateNetwork(entry string) (netip.Prefix, bool) {
	entry = strings.TrimSpace(entry)
	if prefix, err := netip.ParsePrefix(entry); err == nil {
		return prefix.Masked(), true
	}
	if addr, err := netip.ParseAddr(entry); err == nil && addr.Zone() == "" {
		return netip.PrefixFrom(addr, addr.BitLen()), true
	}
	return netip.Prefix{}, false
}
