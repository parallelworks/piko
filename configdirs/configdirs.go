// Package configdirs resolves the vendor-neutral agents config layout
// (~/.config/agents + <workspace>/.agents) and the legacy pw locations.
package configdirs

import (
	"path/filepath"

	"github.com/parallelworks/core/internal/paths"
)

// UserSettings returns ~/.config/agents/settings.json (honoring XDG_CONFIG_HOME
// with the same absolute-only rule as every other pw config path).
func UserSettings() (string, error) {
	base, err := paths.ConfigBase()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "agents", "settings.json"), nil
}

// ProjectSettings returns <workspace>/.agents/settings.json.
func ProjectSettings(workspace string) string {
	return filepath.Join(workspace, ".agents", "settings.json")
}

// LocalSettings returns <workspace>/.agents/settings.local.json.
func LocalSettings(workspace string) string {
	return filepath.Join(workspace, ".agents", "settings.local.json")
}

// LegacyProjectSettings returns <workspace>/.pw/code/settings.json.
func LegacyProjectSettings(workspace string) string {
	return filepath.Join(workspace, ".pw", "code", "settings.json")
}

// LegacyLocalSettings returns <workspace>/.pw/code/settings.local.json.
func LegacyLocalSettings(workspace string) string {
	return filepath.Join(workspace, ".pw", "code", "settings.local.json")
}
