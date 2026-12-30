package settings

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func linkedWorktree(t *testing.T) (main, worktree string) {
	t.Helper()
	main = gitRepo(t)
	git(t, main, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "init")
	worktree = filepath.Join(t.TempDir(), "wt")
	git(t, main, "worktree", "add", "-q", "--detach", worktree)
	return canonicalDir(main), worktree
}

func TestLocalSettingsPathFollowsWorktreesToTheMainCheckout(t *testing.T) {
	isolatedGitHome(t)
	main, worktree := linkedWorktree(t)
	nested := filepath.Join(worktree, "pkg")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(main, ".agents", "settings.local.json")
	for _, ws := range []string{main, filepath.Join(main, "."), worktree, nested} {
		if got := ProjectSettingsPath(ws, "settings.local.json"); canonicalDir(filepath.Dir(got)) != filepath.Dir(want) {
			t.Errorf("local settings for %s = %s, want %s", ws, got, want)
		}
	}
	if got, want := ProjectSettingsPath(worktree, "settings.json"), filepath.Join(worktree, ".agents", "settings.json"); got != want {
		t.Errorf("shared settings must stay in the workspace: %s, want %s", got, want)
	}
}

func TestLocalSettingsPathIgnoresAStrayGitFile(t *testing.T) {
	ws := t.TempDir()
	elsewhere := t.TempDir()
	gitdir := filepath.Join(elsewhere, "gitdir")
	writeText(t, filepath.Join(gitdir, "commondir"), "../.git\n")
	if err := os.Mkdir(filepath.Join(elsewhere, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(ws, ".git"), "gitdir: "+gitdir+"\n")
	if got, want := ProjectSettingsPath(ws, "settings.local.json"), filepath.Join(ws, ".agents", "settings.local.json"); got != want {
		t.Errorf("a gitdir outside a worktrees list must not move the file: %s, want %s", got, want)
	}
	plain := t.TempDir()
	if got, want := ProjectSettingsPath(plain, "settings.local.json"), filepath.Join(plain, ".agents", "settings.local.json"); got != want {
		t.Errorf("outside git the file stays in the workspace: %s, want %s", got, want)
	}
}

func TestWorktreeSavesAndTrustsTheMainCheckoutLocalSettings(t *testing.T) {
	isolatedGitHome(t)
	main, worktree := linkedWorktree(t)
	add := func(rules []string) []string { return append(rules, "Bash(go test *)") }
	if err := SaveWorkspaceRules(t.Context(), worktree, "settings.local.json", "allow", add); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(main, ".agents", "settings.local.json")
	data, err := ReadWorkspaceSettingsFile(worktree, ProjectSettingsPath(worktree, "settings.local.json"))
	if err != nil {
		t.Fatalf("the worktree must read the main checkout's file: %v", err)
	}
	if onDisk, _ := os.ReadFile(local); string(onDisk) != string(data) {
		t.Fatalf("the rule did not land in %s", local)
	}
	if _, err := os.Stat(filepath.Join(worktree, ".agents", "settings.local.json")); !os.IsNotExist(err) {
		t.Errorf("the worktree must not hold its own local settings: %v", err)
	}
	if !slices.Contains(WorkspaceSettingsPaths(worktree), ProjectSettingsPath(worktree, "settings.local.json")) {
		t.Error("the main checkout's local file must be on the worktree's trust surface")
	}
	if !LoadCode().WorkspaceTrusted(worktree) {
		t.Error("a save into a workspace with nothing to approve keeps it trusted")
	}
}

// Taken for no .git file, one that a sync client keeps in the cloud would send a linked worktree to the wrong settings.local.json.
func TestGitLinkMayBeAFileKeptInTheCloud(t *testing.T) {
	for mode, want := range map[fs.FileMode]bool{0o644: true, fs.ModeIrregular | 0o644: true, fs.ModeDir: false, fs.ModeNamedPipe: false, fs.ModeSocket: false, fs.ModeDevice | fs.ModeCharDevice: false} {
		if got := mayHoldText(mode); got != want {
			t.Errorf("%v: %v, want %v", mode, got, want)
		}
	}
}
