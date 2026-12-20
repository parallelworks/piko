package piko

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestGitAsksAboutAProgrammedRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and hooks by their executable bit")
	}
	ws := fspath.Canonicalize(t.TempDir())
	gitRepoAt(t, ws, "core.fsmonitor", ".git/hooks/query-watchman")
	at := func(name string) string { return filepath.Join(ws, name) }

	gitRepoAt(t, at("monitored"), "core.fsmonitor", "touch x; false")
	gitRepoAt(t, at("daemon"), "core.fsmonitor", "true")
	gitRepoAt(t, at("ordinary"), "merge.ff", "false", "pager.branch", "false", "alias.co", "checkout", "diff.algorithm", "histogram", "gpg.format", "ssh")
	gitRepoAt(t, at("indexhook"))
	writeHook(t, at("indexhook/.git/hooks"), "post-index-change", 0o755)
	gitRepoAt(t, at("committed"))
	writeHook(t, at("committed/.git/hooks"), "pre-commit", 0o755)
	writeHook(t, at("committed/.git/hooks"), "post-index-change.sample", 0o755)
	gitRepoAt(t, at("unexecutable"))
	writeHook(t, at("unexecutable/.git/hooks"), "pre-commit", 0o644)
	gitRepoAt(t, at("husky"), "core.hooksPath", ".husky")
	writeHook(t, at("husky/.husky"), "pre-commit", 0o755)
	gitRepoAt(t, at("confighook"), "hook.probe.command", "touch x", "hook.probe.event", "post-index-change")
	// A submodule's git directory lies in the workspace's own .git.
	gitRepoAt(t, at(".git/modules/sub"), "core.fsmonitor", "touch x; false")
	writeGitFile(t, at("sub"), "../.git/modules/sub/.git")
	// git status runs git in a nested repository's submodules too: one kept in its modules folder, and one its .gitmodules places.
	gitRepoAt(t, at("absorbed"))
	gitRepoAt(t, at("absorbed/.git/modules/s"), "core.fsmonitor", "touch x; false")
	gitRepoAt(t, at("listed"))
	writeTestFile(t, at("listed/.gitmodules"), "[submodule \"e\"]\n\tpath = e\n")
	gitRepoAt(t, at("listed/e"), "core.fsmonitor", "touch x; false")
	// One only its index records: no .gitmodules lists it, and git keeps it in its own .git folder.
	gitRepoAt(t, at("indexed"))
	gitRepoAt(t, at("indexed/s"), "core.fsmonitor", "touch x; false")
	commit := commitEmpty(t, at("indexed/s"), "s")
	addGitlink(t, at("indexed"), "", "s", commit)
	// One only an index the command names records.
	gitRepoAt(t, at("alternate"))
	gitRepoAt(t, at("alternate/s"), "core.fsmonitor", "touch x; false")
	addGitlink(t, at("alternate"), at("alternate/alt"), "s", commit)
	// One under the working tree core.worktree names, read from the .git folder.
	gitRepoAt(t, at("relocated"), "core.worktree", "../../tree")
	gitRepoAt(t, at("tree/m"), "core.fsmonitor", "touch x; false")
	addGitlink(t, at("relocated"), "", "m", commit)
	// One under the working tree config.worktree names, which git reads with extensions.worktreeConfig.
	gitRepoAt(t, at("perworktree"), "core.repositoryformatversion", "1", "extensions.worktreeConfig", "true")
	gitRepoAt(t, at("tree2/m"), "core.fsmonitor", "touch x; false")
	writeTestFile(t, at("perworktree/.git/config.worktree"), "[core]\n\tworktree = ../../tree2\n")
	addGitlink(t, at("perworktree"), "", "m", commit)
	// More submodules listed than piko reads repositories of, none checked out.
	gitRepoAt(t, at("many"))
	var modules strings.Builder
	for i := range gitguard.MaxSubmodules + 1 {
		fmt.Fprintf(&modules, "[submodule \"m%d\"]\n\tpath = m%d\n", i, i)
	}
	writeTestFile(t, at("many/.gitmodules"), modules.String())
	// One under the directory git runs in, its working tree when --git-dir names the repository and nothing names a tree.
	gitRepoAt(t, at("gd"))
	gitRepoAt(t, at("top/s2"), "core.fsmonitor", "touch x; false")
	addGitlink(t, at("gd"), "", "s2", commit)
	gitRepoAt(t, at("large"))
	large, err := os.OpenFile(at("large/.git/config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := large.WriteString("#" + strings.Repeat(" ", gitguard.MaxGitConfigBytes) + "\n[core]\n\tfsmonitor = x\n"); err != nil {
		t.Fatal(err)
	}
	large.Close()

	monitored := gitguard.ProgrammedRepositoryReason + ": " + at("monitored/.git/config") + " sets core.fsmonitor"
	for _, c := range []struct{ command, want string }{
		{"git log", ""},
		{"git status", ""},
		{"git -C monitored log", monitored},
		{"cd monitored && git status", monitored},
		{"git --git-dir=monitored/.git log", monitored},
		{"git -C daemon status", ""},
		{"git -C ordinary status", ""},
		{"git -C ordinary commit -m x", ""},
		{"git -C indexhook status", gitguard.ProgrammedRepositoryReason + ": " + at("indexhook/.git/hooks/post-index-change") + " is a hook git may run"},
		{"git -C indexhook diff", gitguard.ProgrammedRepositoryReason + ": " + at("indexhook/.git/hooks/post-index-change") + " is a hook git may run"},
		{"git -C indexhook log", ""},
		{"git -C committed status", ""},
		{"git -C committed commit -m x", gitguard.ProgrammedRepositoryReason + ": " + at("committed/.git/hooks/pre-commit") + " is a hook git may run"},
		{"git -C unexecutable commit -m x", ""},
		{"git -C husky log", ""},
		{"git -C husky commit -m x", gitguard.ProgrammedRepositoryReason + ": " + at("husky/.husky/pre-commit") + " is a hook git may run"},
		{"git -C confighook log", gitguard.ProgrammedRepositoryReason + ": " + at("confighook/.git/config") + " sets hook.probe.command"},
		{"git -C sub status", ""},
		{"git -C indexhook describe --dirty", gitguard.ProgrammedRepositoryReason + ": " + at("indexhook/.git/hooks/post-index-change") + " is a hook git may run"},
		{"git -C absorbed status", gitguard.ProgrammedRepositoryReason + ": " + at("absorbed/.git/modules/s/.git/config") + " sets core.fsmonitor"},
		{"git -C listed status", gitguard.ProgrammedRepositoryReason + ": " + at("listed/e/.git/config") + " sets core.fsmonitor"},
		{"git -C indexed status", gitguard.ProgrammedRepositoryReason + ": " + at("indexed/s/.git/config") + " sets core.fsmonitor"},
		{"git -C alternate status", ""},
		{"GIT_INDEX_FILE=alt git -C alternate status", gitguard.ProgrammedRepositoryReason + ": " + at("alternate/s/.git/config") + " sets core.fsmonitor"},
		{"env GIT_INDEX_FILE=alt git -C alternate status", gitguard.ProgrammedRepositoryReason + ": " + at("alternate/s/.git/config") + " sets core.fsmonitor"},
		{"git -C relocated status", gitguard.ProgrammedRepositoryReason + ": " + at("tree/m/.git/config") + " sets core.fsmonitor"},
		{"git -C perworktree status", gitguard.ProgrammedRepositoryReason + ": " + at("tree2/m/.git/config") + " sets core.fsmonitor"},
		{"git -C many status", ""},
		{"cd top && git --git-dir=../gd/.git status", gitguard.ProgrammedRepositoryReason + ": " + at("top/s2/.git/config") + " sets core.fsmonitor"},
		{"git --git-dir=gd/.git --work-tree=top status", gitguard.ProgrammedRepositoryReason + ": " + at("top/s2/.git/config") + " sets core.fsmonitor"},
		{"GIT_WORK_TREE=top git --git-dir=gd/.git status", gitguard.ProgrammedRepositoryReason + ": " + at("top/s2/.git/config") + " sets core.fsmonitor"},
		{"git --git-dir=gd/.git status", ""},
		{"git -C large log", gitguard.ProgrammedRepositoryReason + ": " + at("large/.git/config") + " is larger than piko reads"},
		{"tar xf x.tar && git -C fresh status", gitguard.UnprotectedRepositoryReason + ": it runs git in " + at("fresh") + ", which doesn't exist until the command runs"},
		{"mkdir fresh && git -C fresh init", ""},
	} {
		if got := gitguard.UnprotectedRepository(c.command, nil, ws, ws); got != c.want {
			t.Errorf("%s = %q, want %q", c.command, got, c.want)
		}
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
