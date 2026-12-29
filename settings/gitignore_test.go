package settings

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// isolatedGitHome points git's global config and default excludes file into a temp dir.
func isolatedGitHome(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	return home
}

func gitRepo(t *testing.T) string {
	t.Helper()
	workspace := t.TempDir()
	git(t, workspace, "init", "-q")
	return workspace
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func localSettingsIgnored(t *testing.T, workspace string) bool {
	t.Helper()
	err := exec.CommandContext(t.Context(), "git", "-C", workspace, "check-ignore", "-q", "--", ".agents/settings.local.json").Run()
	return err == nil
}

func TestIgnoreLocalSettingsWritesTheDefaultExcludesFile(t *testing.T) {
	home := isolatedGitHome(t)
	workspace := gitRepo(t)

	ignoreLocalSettings(t.Context(), workspace)
	ignoreLocalSettings(t.Context(), workspace)

	excludes := filepath.Join(home, "xdg", "git", "ignore")
	data, err := os.ReadFile(excludes)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), localSettingsIgnoreRule+"\n"; got != want {
		t.Fatalf("excludes file = %q, want %q", got, want)
	}
	if !localSettingsIgnored(t, workspace) {
		t.Fatal("git still does not ignore the local settings file")
	}
}

func TestIgnoreLocalSettingsAppendsToCoreExcludesfile(t *testing.T) {
	home := isolatedGitHome(t)
	workspace := gitRepo(t)
	excludes := filepath.Join(home, "ignore")
	if err := os.WriteFile(excludes, []byte("*.log"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, workspace, "config", "--global", "core.excludesfile", "~/ignore")

	ignoreLocalSettings(t.Context(), workspace)

	data, err := os.ReadFile(excludes)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), "*.log\n"+localSettingsIgnoreRule+"\n"; got != want {
		t.Fatalf("excludes file = %q, want %q", got, want)
	}
	if !localSettingsIgnored(t, workspace) {
		t.Fatal("git still does not ignore the local settings file")
	}
}

func TestIgnoreLocalSettingsWritesNothingWhenNotNeeded(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T) string
	}{
		{"outside a repository", func(t *testing.T) string { return t.TempDir() }},
		{"already ignored", func(t *testing.T) string {
			workspace := gitRepo(t)
			if err := os.WriteFile(filepath.Join(workspace, ".gitignore"), []byte(".agents/settings.local.json\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return workspace
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := isolatedGitHome(t)
			workspace := tt.setup(t)

			ignoreLocalSettings(t.Context(), workspace)

			if _, err := os.Stat(filepath.Join(home, "xdg", "git", "ignore")); !os.IsNotExist(err) {
				t.Fatalf("excludes file: stat err = %v, want not exist", err)
			}
		})
	}
}

// An MCP server written to the local settings file keeps that file out of git, as an allow rule saved there does.
func TestAnMCPServerWrittenLocallyIsIgnored(t *testing.T) {
	isolatedGitHome(t)
	workspace := gitRepo(t)

	if err := UpsertMCPServerAt(t.Context(), ProjectSettingsPath(workspace, localSettingsFileName), "srv", MCPServerConfig{Command: "srv"}); err != nil {
		t.Fatal(err)
	}
	if !localSettingsIgnored(t, workspace) {
		t.Error("git does not ignore the local settings file an MCP server was written to")
	}
}

// The git that asks whether a repository ignores the file runs no fsmonitor the repository names.
func TestIgnoreLocalSettingsRunsNoFsmonitor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	home := isolatedGitHome(t)
	workspace := gitRepo(t)
	marked := filepath.Join(home, "marked")
	git(t, workspace, "config", "core.fsmonitor", "touch "+marked+"; false")

	ignoreLocalSettings(t.Context(), workspace)
	if _, err := os.Stat(marked); err == nil {
		t.Error("piko's git ran the repository's fsmonitor")
	}

	if !localSettingsIgnored(t, workspace) {
		t.Error("git still does not ignore the local settings file")
	}
	if _, err := os.Stat(marked); err != nil {
		t.Errorf("without the options, git check-ignore ran nothing, so the test shows nothing: %v", err)
	}
}
