package code

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/parallelworks/core/cmd/cli/settings"
)

// LoadSettings loads code-agent settings — global (~/.config/pw/code.json)
// then workspace overrides — with MCP servers also read from <workspace>/.mcp.json.
// Project files prefer <workspace>/.agents/, falling back to legacy <workspace>/.pw/code/.
func LoadSettings(workspace string) settings.CodeSettings {
	base := settings.LoadCode()

	// Workspace files apply only after the user approved their exact content:
	// a cloned repo must not silently set the permission mode, pre-approve
	// tools, or add MCP servers. The launch prompt records the answer.
	if !base.WorkspaceTrusted(workspace) {
		return base
	}

	// MCP servers from the cross-tool standard <workspace>/.mcp.json.
	if mcp := loadLocalCodeSettings(filepath.Join(workspace, ".mcp.json")); mcp != nil {
		mergeCodeSettings(&base, mcp)
	}
	if proj := loadLocalCodeSettings(projectSettingsPath(workspace, "settings.json")); proj != nil {
		mergeCodeSettings(&base, proj)
	}
	if local := loadLocalCodeSettings(projectSettingsPath(workspace, "settings.local.json")); local != nil {
		mergeCodeSettings(&base, local)
	}

	return base
}

// projectSettingsPath returns the effective workspace config file for name:
// <workspace>/.agents/<name> when present, else the legacy <workspace>/.pw/code/<name>.
func projectSettingsPath(workspace, name string) string {
	return settings.ProjectSettingsPath(workspace, name)
}

// MCPConfigPath returns the file that supplies the effective mcpServers map
// (local > project > .mcp.json > global precedence), or "" when none configure any.
func MCPConfigPath(workspace string) string {
	base := settings.LoadCode()
	if base.WorkspaceTrusted(workspace) {
		for _, p := range []string{
			projectSettingsPath(workspace, "settings.local.json"),
			projectSettingsPath(workspace, "settings.json"),
			filepath.Join(workspace, ".mcp.json"),
		} {
			if s := loadLocalCodeSettings(p); s != nil && len(s.MCPServers) > 0 {
				return p
			}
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
// Rules that came from project settings or the --allowedTools flag are not
// stored there, so removing them only lasts for the session.
func RemoveSavedAllowRule(rule string) {
	saved := settings.LoadCode().AllowedTools
	filtered := slices.DeleteFunc(slices.Clone(saved), func(s string) bool { return s == rule })
	if len(filtered) != len(saved) {
		settings.SaveCodeAllowedTools(filtered)
	}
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
	if len(override.AllowedTools) > 0 {
		base.AllowedTools = override.AllowedTools
	}
	if override.MaxTurnTokens > 0 {
		base.MaxTurnTokens = override.MaxTurnTokens
	}
	if override.CompactAt > 0 {
		base.CompactAt = override.CompactAt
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
}
