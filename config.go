package code

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/parallelworks/core/cmd/cli/settings"
)

// LoadSettings loads code agent settings from ~/pw/settings.json
// and optional workspace-local overrides.
func LoadSettings(workspace string) settings.CodeSettings {
	// Load from ~/pw/settings.json.
	base := settings.LoadCode()

	// Project-level override: <workspace>/.pw/code/settings.json
	projectPath := filepath.Join(workspace, ".pw", "code", "settings.json")
	if proj := loadLocalCodeSettings(projectPath); proj != nil {
		mergeCodeSettings(&base, proj)
	}

	// Local override: <workspace>/.pw/code/settings.local.json
	localPath := filepath.Join(workspace, ".pw", "code", "settings.local.json")
	if local := loadLocalCodeSettings(localPath); local != nil {
		mergeCodeSettings(&base, local)
	}

	return base
}

// SaveLastModel persists the last-used model via the shared settings package.
func SaveLastModel(model string) {
	settings.SaveCodeModel(model)
}

// SaveLastAllocation persists the last-used allocation via the shared settings package.
func SaveLastAllocation(allocation string) {
	settings.SaveCodeAllocation(allocation)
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
	if override.IncludeCoAuthoredBy != nil {
		base.IncludeCoAuthoredBy = override.IncludeCoAuthoredBy
	}
	if override.AutoScroll != nil {
		base.AutoScroll = override.AutoScroll
	}
	if override.ReduceMotion != nil {
		base.ReduceMotion = override.ReduceMotion
	}
}
