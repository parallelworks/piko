// Package settings provides loading and saving of CLI settings from ~/pw/settings.json.
package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
)

const (
	pwDirName        = "pw"
	settingsFileName = "settings.json"
)

// Settings is the top-level structure for ~/pw/settings.json.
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
}

// AttributionEnabled reports whether pw code should append its attribution to
// commits and pull requests. It defaults to true when unset.
func (c CodeSettings) AttributionEnabled() bool {
	return c.IncludeCoAuthoredBy == nil || *c.IncludeCoAuthoredBy
}

// FilePath returns the path to ~/pw/settings.json.
func FilePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, pwDirName, settingsFileName), nil
}

// Load reads the full settings from ~/pw/settings.json.
func Load() (*Settings, error) {
	path, err := FilePath()
	if err != nil {
		return &Settings{}, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return &Settings{}, nil // file doesn't exist yet
	}

	var s Settings
	if err := json.Unmarshal(data, &s); err != nil {
		return &Settings{}, nil
	}
	return &s, nil
}

// Save writes settings to ~/pw/settings.json. It overlays only the keys that
// Settings models onto the existing file, so top-level keys written by other
// features (or future versions) are preserved rather than dropped.
func Save(s *Settings) error {
	path, err := FilePath()
	if err != nil {
		return err
	}

	// Start from the current file's raw keys so unmodeled sections survive.
	raw := map[string]json.RawMessage{}
	if data, err := os.ReadFile(path); err == nil {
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
	for k, v := range modeledMap {
		raw[k] = v
	}

	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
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
