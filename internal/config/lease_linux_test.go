package config

import (
	"path/filepath"
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testlease"
	"github.com/stretchr/testify/require"
)

func TestLeasedSettingsKeepTheirDenyRules(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	for _, name := range []string{"settings.json", "settings.local.json"} {
		t.Run(name, func(t *testing.T) {
			ws := t.TempDir()
			path := filepath.Join(ws, ".agents", name)
			writeJSON(t, path, map[string]any{"permissions": map[string]any{"deny": []string{"ReadFile(.env)"}}})
			testlease.HoldUntilAsked(t, path)
			rules := Read(t.Context(), ws).PermissionRules()
			require.Len(t, rules, 1)
			require.Equal(t, permissions.KindDeny, rules[0].Kind)
		})
	}
}
