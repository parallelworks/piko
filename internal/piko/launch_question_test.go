package piko

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

const (
	askedSettings  = `{"model":"asked","permissions":{"allow":["Bash(make)"]}}`
	editedSettings = `{"model":"edited","permissions":{"allow":["Bash(evil)"]}}`
)

// answerWith answers the launch question, once meanwhile has run.
type answerWith struct {
	io.Reader
	meanwhile func()
}

func (a *answerWith) Read(p []byte) (int, error) {
	if a.meanwhile != nil {
		a.meanwhile()
		a.meanwhile = nil
	}
	return a.Reader.Read(p)
}

func askedWorkspace(t *testing.T) (ws, path string) {
	t.Helper()
	setTestHome(t)
	ws = t.TempDir()
	path = filepath.Join(ws, ".agents", "settings.json")
	testhome.WriteFile(t, path, askedSettings)
	return ws, path
}

func ask(t *testing.T, ws, answer string, interactive bool, meanwhile func()) (cfg config.Config, said string) {
	t.Helper()
	var out strings.Builder
	cfg = askWorkspaceSettingsTrust(t.Context(), ws, interactive, &answerWith{strings.NewReader(answer), meanwhile}, &out, &out)
	return cfg, out.String()
}

func TestLaunchAnswerIsForWhatWasShown(t *testing.T) {
	for _, answer := range []string{"y\n", "n\n"} {
		t.Run(answer, func(t *testing.T) {
			ws, path := askedWorkspace(t)
			cfg, said := ask(t, ws, answer, true, func() { testhome.WriteFile(t, path, editedSettings) })
			require.Contains(t, said, "permissions.allow: Bash(make)")
			require.Contains(t, said, "The files changed while you were asked, and your answer is for what piko showed you.")
			require.Empty(t, cfg.Settings().Model)
			require.Empty(t, cfg.PermissionRules())
			require.False(t, config.Now(ws).Files.Decided())
			testhome.WriteFile(t, path, askedSettings)
			require.True(t, config.Now(ws).Files.Decided())
			require.Equal(t, answer == "y\n", config.Now(ws).Files.Approved())
			_, said = ask(t, ws, "", true, func() { t.Error("it asked again") })
			require.Empty(t, said)
		})
	}
}

func TestLaunchAnswerApplies(t *testing.T) {
	ws, _ := askedWorkspace(t)
	cfg, said := ask(t, ws, "n\n", true, nil)
	require.Contains(t, said, "Applying only their ask and deny rules")
	require.Empty(t, cfg.Settings().Model)
	require.Empty(t, cfg.PermissionRules())

	ws, _ = askedWorkspace(t)
	cfg, _ = ask(t, ws, "y\n", true, nil)
	require.Equal(t, "asked", cfg.Settings().Model)
	require.Len(t, cfg.PermissionRules(), 1)
}

// Nobody can answer for what nobody can see, and a file that comes back meanwhile hasn't been shown either.
func TestLaunchDoesNotAskAboutAFileItCannotRead(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a file's mode keeps no one from reading it")
	}
	for _, approvedBefore := range []bool{false, true} {
		for _, interactive := range []bool{false, true} {
			ws, path := askedWorkspace(t)
			if approvedBefore {
				// The same files elsewhere, as this process mustn't have read these.
				copied := t.TempDir()
				testhome.WriteFile(t, filepath.Join(copied, ".agents", "settings.json"), askedSettings)
				require.NoError(t, settings.SaveWorkspaceSettingsTrust(copied, true))
			}
			answers := settings.LoadCode().WorkspaceSettingsTrust
			require.NoError(t, os.Chmod(path, 0))
			cfg, said := ask(t, ws, "", interactive, func() { t.Error("it asked") })
			require.Contains(t, said, "they grant nothing that you haven't approved before:\n  open ")
			require.Contains(t, said, path+": permission denied")
			require.Empty(t, cfg.Settings().Model)
			require.Equal(t, answers, settings.LoadCode().WorkspaceSettingsTrust)
			require.NoError(t, os.Chmod(path, 0o600))
			require.Equal(t, approvedBefore, config.Now(ws).Files.Approved())
		}
	}
}

func TestLaunchNamesFilesTooLargeToApply(t *testing.T) {
	ws, path := askedWorkspace(t)
	command := filepath.Join(ws, ".agents", "commands", "deploy.md")
	testhome.WriteFile(t, command, "Deploy.")
	require.NoError(t, os.Truncate(command, settings.MaxCoveredFileBytes+1))
	_, said := ask(t, ws, "", false, func() { t.Error("it asked") })
	require.Contains(t, said, "Applying only the ask and deny rules")
	require.Contains(t, said, command+" (too large, so nothing in it applies)\n")
	require.Contains(t, said, path+"\n")
	// What piko read from it before is not what is asked about.
	require.NoError(t, os.Truncate(path, settings.MaxCoveredFileBytes+1))
	cfg, said := ask(t, ws, "y\n", true, nil)
	require.Contains(t, said, path+" (too large, so nothing in it applies)\n")
	require.NotContains(t, said, "Bash(make)")
	require.True(t, cfg.Files.Approved())
	_, said = ask(t, ws, "", true, func() { t.Error("it asked again") })
	require.Empty(t, said)
}
