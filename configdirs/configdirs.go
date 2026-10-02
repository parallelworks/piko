// Package configdirs resolves the vendor-neutral agents config layout.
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
