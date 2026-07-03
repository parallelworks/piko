// Package settings loads and saves CLI settings at ~/.config/pw/settings.json,
// migrating the legacy ~/pw/settings.json on first access.
package settings

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"

	"github.com/parallelworks/core/internal/paths"
)

const (
	pwDirName        = "pw"
	settingsFileName = "settings.json"
)

// Settings is the top-level structure for the settings file.
// Each CLI feature stores its config under a dedicated key.
type Settings struct {
	Code *CodeSettings `json:"code,omitempty"`
	// Additional feature configs can be added here:
	// AI   *AISettings `json:"ai,omitempty"`
}

// CodeSettings holds configuration for the pw code agent.
type CodeSettings struct {
	Model               string   `json:"model,omitempty"`
	Allocation          string   `json:"allocation,omitempty"`
	PermissionMode      string   `json:"permissionMode,omitempty"`
	AllowedTools        []string `json:"allowedTools,omitempty"`
	MaxTurnTokens       int64    `json:"maxTurnTokens,omitempty"`
	CompactAt           int64    `json:"compactAt,omitempty"`
	IncludeCoAuthoredBy *bool    `json:"includeCoAuthoredBy,omitempty"`
	// AutoScroll keeps the full-screen transcript pinned to the bottom as output
	// streams. nil defaults to on.
	AutoScroll *bool `json:"autoScroll,omitempty"`
	// ReduceMotion disables the working-spinner animation. nil defaults to off.
	ReduceMotion *bool `json:"reduceMotion,omitempty"`
}

// AttributionEnabled reports whether pw code should append its attribution to
// commits and pull requests. It defaults to true when unset.
func (c CodeSettings) AttributionEnabled() bool {
	return c.IncludeCoAuthoredBy == nil || *c.IncludeCoAuthoredBy
}

// AutoScrollEnabled reports whether the full-screen transcript follows new
// output. It defaults to true when unset.
func (c CodeSettings) AutoScrollEnabled() bool {
	return c.AutoScroll == nil || *c.AutoScroll
}

// ReduceMotionEnabled reports whether spinner animation should be suppressed. It
// defaults to false when unset.
func (c CodeSettings) ReduceMotionEnabled() bool {
	return c.ReduceMotion != nil && *c.ReduceMotion
}

// FilePath returns the settings file path, migrating the legacy
// ~/pw/settings.json into place on first access.
func FilePath() (string, error) {
	newPath, err := paths.ConfigFile(settingsFileName)
	if err != nil {
		return "", err
	}
	if legacy, err := legacyFilePath(); err == nil {
		_, _ = paths.MigrateOnce(legacy, newPath)
	}
	return newPath, nil
}

func legacyFilePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, pwDirName, settingsFileName), nil
}

// Load reads the full settings, falling back to the legacy location if a
// migration could not complete.
func Load() (*Settings, error) {
	path, err := FilePath()
	if err != nil {
		return &Settings{}, nil
	}

	data, err := readSettingsFile(path)
	if err != nil {
		return &Settings{}, nil // file doesn't exist yet
	}

	var s Settings
	if err := json.Unmarshal(data, &s); err != nil {
		return &Settings{}, nil
	}
	return &s, nil
}

func readSettingsFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		return data, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	legacy, lerr := legacyFilePath()
	if lerr != nil {
		return nil, err
	}
	return os.ReadFile(legacy)
}

// Save overlays only modeled keys so unknown top-level keys from other features are preserved.
func Save(s *Settings) error {
	path, err := FilePath()
	if err != nil {
		return err
	}

	// Start from the current file's raw keys so unmodeled sections survive.
	raw := map[string]json.RawMessage{}
	if data, err := readSettingsFile(path); err == nil {
		_ = json.Unmarshal(data, &raw)
	}

	// Overlay the modeled settings (omitempty means only set keys appear).
	modeled, err := json.Marshal(s)
	if err != nil {
		return err
	}
	var modeledMap map[string]json.RawMessage
	if err := json.Unmarshal(modeled, &modeledMap); err != nil {
		return err
	}
	maps.Copy(raw, modeledMap)

	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}

	// FilePath already created the parent dir (via paths.ConfigFile).
	return os.WriteFile(path, data, 0o644)
}

// LoadCode returns just the code settings, loading from ~/pw/settings.json.
func LoadCode() CodeSettings {
	s, _ := Load()
	if s != nil && s.Code != nil {
		return *s.Code
	}
	return CodeSettings{}
}

// updateCode applies mutate to the persisted code settings (load, modify, save),
// creating the sections if absent.
func updateCode(mutate func(*CodeSettings)) {
	s, _ := Load()
	if s == nil {
		s = &Settings{}
	}
	if s.Code == nil {
		s.Code = &CodeSettings{}
	}
	mutate(s.Code)
	_ = Save(s)
}

// SaveCodeModel persists the last-used model for pw code.
func SaveCodeModel(model string) {
	updateCode(func(c *CodeSettings) { c.Model = model })
}

// SaveCodeAllocation persists the last-used allocation for pw code.
func SaveCodeAllocation(allocation string) {
	updateCode(func(c *CodeSettings) { c.Allocation = allocation })
}

// SaveCodePermissionMode persists the last-chosen permission mode for pw code.
func SaveCodePermissionMode(mode string) {
	updateCode(func(c *CodeSettings) { c.PermissionMode = mode })
}

// SaveCodeAllowedTools persists the allowed tool rules for pw code.
func SaveCodeAllowedTools(tools []string) {
	updateCode(func(c *CodeSettings) { c.AllowedTools = tools })
}

// SaveCodeIncludeCoAuthoredBy persists whether pw code appends its co-authored-by
// trailer to commits and pull requests.
func SaveCodeIncludeCoAuthoredBy(enabled bool) {
	updateCode(func(c *CodeSettings) { c.IncludeCoAuthoredBy = &enabled })
}

// SaveCodeAutoScroll persists the full-screen auto-scroll (follow) preference.
func SaveCodeAutoScroll(enabled bool) {
	updateCode(func(c *CodeSettings) { c.AutoScroll = &enabled })
}

// SaveCodeReduceMotion persists the reduce-motion (spinner animation) preference.
func SaveCodeReduceMotion(enabled bool) {
	updateCode(func(c *CodeSettings) { c.ReduceMotion = &enabled })
}
