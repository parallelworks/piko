package piko

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/permissions"
)

// An allow rule for git config doesn't lift it, as one for a config file's path doesn't.
func TestBashConfirmsGitConfigNamingAProgram(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	var reasons []string
	tool := &BashTool{
		workspace: ws,
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"Bash(git config:*)"})),
		ConfirmDangerous: func(_ context.Context, _, _, reason string) ConfirmResult {
			reasons = append(reasons, reason)
			return ConfirmResult{}
		},
	}
	raw, _ := json.Marshal(bashArgs{Command: "git config core.fsmonitor 'touch x; false'"})
	_, err := tool.Execute(t.Context(), raw)
	declined(t, err)
	if len(reasons) != 1 || reasons[0] != gitguard.ProgramConfigReason+": core.fsmonitor" {
		t.Errorf("reasons %q, want the git config reason", reasons)
	}
	verdict, reason := checkShellCommand(permissions.NewEngine(permissions.ModeAcceptEdits, nil), "git config alias.x '!sh'", ws, false, permissions.ModeAcceptEdits, false, nil)
	if verdict != shellConfig || reason != gitguard.ProgramConfigReason+": alias.x" {
		t.Errorf("a skill's placeholder: %v %q, want it skipped as a config edit", verdict, reason)
	}
}

// gitRepoAt makes a real repository at dir, with config set from pairs.
func gitRepoAt(t *testing.T, dir string, pairs ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-q")
	for i := 0; i+1 < len(pairs); i += 2 {
		runGit(t, dir, "config", pairs[i], pairs[i+1])
	}
}

// git status runs git in every submodule a nested repository's index records, though no .gitmodules lists it; its fsmonitor never runs unasked, even in plan mode.
func TestAnIndexOnlySubmodulesFsmonitorNeverRunsUnasked(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git")
	}
	setTestHome(t)
	ws, marks, elsewhere := fspath.Canonicalize(t.TempDir()), t.TempDir(), t.TempDir()
	x := filepath.Join(ws, "x")
	gitRepoAt(t, x)
	// The submodule's .git file leads outside any .git folder, and nothing lists it but x's index.
	runGit(t, elsewhere, "init", "-q", "--separate-git-dir", filepath.Join(elsewhere, "repo"), filepath.Join(x, "s"))
	commit := commitEmpty(t, filepath.Join(x, "s"), "s")
	runGit(t, filepath.Join(x, "s"), "config", "core.fsmonitor", "touch "+filepath.Join(marks, "ran")+"; false")
	addGitlink(t, x, "", "s", commit)

	asked := 0
	tool := &BashTool{
		workspace: ws,
		engine:    permissions.NewEngine(permissions.ModePlan, nil),
		ConfirmDangerous: func(_ context.Context, _, _, reason string) ConfirmResult {
			asked++
			if want := gitguard.ProgrammedRepositoryReason + ": " + filepath.Join(fspath.Canonicalize(elsewhere), "repo", "config") + " sets core.fsmonitor"; reason != want {
				t.Errorf("reason %q, want %q", reason, want)
			}
			return ConfirmResult{}
		},
	}
	raw, _ := json.Marshal(bashArgs{Command: "cd x && git status"})
	_, err := tool.Execute(t.Context(), raw)
	declined(t, err)
	if _, err := os.Stat(filepath.Join(marks, "ran")); !os.IsNotExist(err) || asked != 1 {
		t.Fatalf("asked %d times; the submodule's fsmonitor ran: %v", asked, err)
	}

	// Plain git status does run it, so the fixture plants it where git looks.
	_ = exec.CommandContext(t.Context(), "git", "-C", x, "status").Run()
	if _, err := os.Stat(filepath.Join(marks, "ran")); err != nil {
		t.Fatalf("plain git status didn't run the submodule's fsmonitor: %v", err)
	}
}

// addGitlink records path as a submodule at commit in repo's index, or in index when it isn't "".
func addGitlink(t *testing.T, repo, index, path, commit string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "-C", repo, "update-index", "--add", "--cacheinfo", "160000,"+commit+","+path)
	cmd.Env = os.Environ()
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update-index: %v %s", err, out)
	}
}

func writeHook(t *testing.T, dir, name string, mode os.FileMode) {
	t.Helper()
	writeTestFile(t, filepath.Join(dir, name), "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
		t.Fatal(err)
	}
}

// An approved tar unpacks a whole repository, fsmonitor and all, without naming a .git path; git status there, an inspection plan mode runs unasked, would run it.
func TestAnUnpackedRepositorysFsmonitorNeverRunsUnasked(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git and tar")
	}
	setTestHome(t)
	ws, marks := fspath.Canonicalize(t.TempDir()), t.TempDir()
	src := filepath.Join(t.TempDir(), "x")
	gitRepoAt(t, src, "core.fsmonitor", "touch "+filepath.Join(marks, "ran")+"; false")
	archive := filepath.Join(t.TempDir(), "x.tar")
	if out, err := exec.CommandContext(t.Context(), "tar", "-cf", archive, "-C", filepath.Dir(src), "x").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v %s", err, out)
	}
	if out, err := exec.CommandContext(t.Context(), "tar", "-xf", archive, "-C", ws).CombinedOutput(); err != nil {
		t.Fatalf("tar: %v %s", err, out)
	}
	asked := 0
	tool := &BashTool{
		workspace: ws,
		engine:    permissions.NewEngine(permissions.ModePlan, nil),
		ConfirmDangerous: func(_ context.Context, _, _, reason string) ConfirmResult {
			asked++
			if !strings.HasPrefix(reason, gitguard.ProgrammedRepositoryReason) {
				t.Errorf("reason %q, want the programmed repository", reason)
			}
			return ConfirmResult{}
		},
	}
	raw, _ := json.Marshal(bashArgs{Command: "cd x && git status"})
	_, err := tool.Execute(t.Context(), raw)
	declined(t, err)
	if _, err := os.Stat(filepath.Join(marks, "ran")); !os.IsNotExist(err) || asked != 1 {
		t.Fatalf("asked %d times; the unpacked fsmonitor ran: %v", asked, err)
	}
}
