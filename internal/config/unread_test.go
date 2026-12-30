package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

func TestUnreadSettingsKeepTheRulesLastRead(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a file's mode keeps no one from reading it")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	ws := t.TempDir()
	user, err := settings.ReadPath()
	require.NoError(t, err)
	files := map[permissions.RuleSource]string{
		permissions.SourceUser:    user,
		permissions.SourceProject: filepath.Join(ws, ".agents", "settings.json"),
		permissions.SourceLocal:   filepath.Join(ws, ".agents", "settings.local.json"),
	}
	for source, path := range files {
		writeJSON(t, path, map[string]any{"permissions": map[string]any{"allow": []string{"Bash(" + string(source) + ")"}, "deny": []string{"ReadFile(" + string(source) + ")"}}})
	}
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	want := PermissionRules(ws)
	require.Len(t, want, 6)
	for source, path := range files {
		t.Run(string(source), func(t *testing.T) {
			require.NoError(t, os.Chmod(path, 0))
			t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0o600)) })
			require.Equal(t, want, PermissionRules(ws))
			var told []string
			for _, w := range Warnings(ws) {
				told = append(told, w.String())
			}
			all := strings.Join(told, "\n")
			require.Contains(t, all, path+": settings file can't be read, so piko goes on with what it last read from it")
			require.NotContains(t, all, "ignored")
		})
	}
}
