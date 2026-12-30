package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

func skipIfModesDoNotMatter(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a file's mode keeps no one from reading it")
	}
}

func TestUnreadSettingsKeepTheRulesLastRead(t *testing.T) {
	skipIfModesDoNotMatter(t)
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
	want := Now(ws).PermissionRules()
	require.Len(t, want, 6)
	for source, path := range files {
		t.Run(string(source), func(t *testing.T) {
			require.NoError(t, os.Chmod(path, 0))
			t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0o600)) })
			require.Equal(t, want, Now(ws).PermissionRules())
			var told []string
			for _, w := range Now(ws).Warnings() {
				told = append(told, w.String())
			}
			all := strings.Join(told, "\n")
			require.Contains(t, all, path+": settings file can't be read, so piko goes on with what it last read from it")
			require.NotContains(t, all, "ignored")
		})
	}
}

// The file that stands in for code.json can be read, so that isn't what the warning may say.
func TestStandInForACodeFileThatCannotBeLookedForIsNamed(t *testing.T) {
	skipIfModesDoNotMatter(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	code, err := settings.ReadPath()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(code), 0o700))
	standIn, err := configdirs.UserSettings()
	require.NoError(t, err)
	writeJSON(t, standIn, map[string]any{"permissions": map[string]any{"deny": []string{"ReadFile(.env)"}}})
	ws := t.TempDir()
	require.Empty(t, Now(ws).Warnings())
	require.NoError(t, os.Chmod(filepath.Dir(code), 0))
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(code), 0o700) })
	warnings := Now(ws).Warnings()
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0].String(), standIn+": piko goes on with this file, as it can't tell whether your own settings file has taken its place: ")
	require.Contains(t, warnings[0].String(), code)
	require.Len(t, Now(ws).PermissionRules(), 1)
}

func TestUnreadGitFileIsNamed(t *testing.T) {
	skipIfModesDoNotMatter(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	ws := t.TempDir()
	path := filepath.Join(ws, ".git")
	require.NoError(t, os.WriteFile(path, []byte("gitdir: elsewhere\n"), 0o600))
	require.Empty(t, Now(ws).Warnings())
	require.NoError(t, os.Chmod(path, 0))
	warnings := Now(ws).Warnings()
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0].String(), path)
}
