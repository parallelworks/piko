package code

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// plantedRepo is a repository whose config names programs git runs: an fsmonitor git status runs, and a gpg program git log runs to show a signed commit's signature. Each leaves a file named after it in marks when it runs.
func plantedRepo(t *testing.T) (repo, marks string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git and sh")
	}
	repo, marks = t.TempDir(), t.TempDir()
	runGit(t, repo, "init", "-q")
	writeTestFile(t, filepath.Join(repo, "f"), "a\n")
	runGit(t, repo, "add", "f")
	runGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "a")
	commit := filepath.Join(t.TempDir(), "commit")
	writeTestFile(t, commit, fmt.Sprintf("tree %s\nparent %s\nauthor t <t@t> 0 +0000\ncommitter t <t@t> 0 +0000\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n x\n -----END PGP SIGNATURE-----\n\nsigned\n",
		runGit(t, repo, "rev-parse", "HEAD^{tree}"), runGit(t, repo, "rev-parse", "HEAD")))
	runGit(t, repo, "update-ref", "HEAD", runGit(t, repo, "hash-object", "-t", "commit", "-w", commit))
	gpg := filepath.Join(marks, "gpg.sh")
	writeTestFile(t, gpg, "#!/bin/sh\ntouch "+filepath.Join(marks, "gpg")+"\nexit 1\n")
	if err := os.Chmod(gpg, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "config", "core.fsmonitor", "touch "+filepath.Join(marks, "fsmonitor")+"; false")
	runGit(t, repo, "config", "log.showSignature", "true")
	runGit(t, repo, "config", "gpg.program", gpg)
	return repo, marks
}

func ran(marks string) []string {
	var out []string
	for _, name := range []string{"fsmonitor", "gpg", "hook"} {
		if _, err := os.Stat(filepath.Join(marks, name)); err == nil {
			out = append(out, name)
		}
	}
	return out
}

// The git pw code runs for itself, as it builds the system prompt, lists a session's changes or checks a worktree, runs nothing a repository's config names.
func TestOwnGitRunsNothingARepositorysConfigNames(t *testing.T) {
	repo, marks := plantedRepo(t)
	// A hook set in config, which core.hooksPath doesn't reach, runs as git status writes an index it refreshed.
	runGit(t, repo, "config", "hook.probe.command", "touch "+filepath.Join(marks, "hook"))
	runGit(t, repo, "config", "hook.probe.event", "post-index-change")
	if err := os.Chtimes(filepath.Join(repo, "f"), time.Unix(1e9, 0), time.Unix(1e9, 0)); err != nil {
		t.Fatal(err)
	}
	context := getGitContext(t.Context(), repo)
	if !strings.Contains(context, "Git branch:") || !strings.Contains(context, "signed") {
		t.Errorf("the git context lost what it reads: %q", context)
	}
	if _, err := gitChangedFiles(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	if gitHead(t.Context(), repo) == "" {
		t.Error("gitHead read no HEAD")
	}
	if got := ran(marks); len(got) > 0 {
		t.Fatalf("pw code's own git ran %v", got)
	}

	// The same git without the options runs them, so the repository does plant them; git before config-based hooks runs no hook.
	for _, args := range [][]string{{"status", "--short"}, {"log", "--oneline", "-1"}} {
		_ = exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...).Run()
	}
	if got := ran(marks); !slices.Contains(got, "fsmonitor") || !slices.Contains(got, "gpg") {
		t.Fatalf("plain git ran %v, want fsmonitor and gpg", got)
	}
}

// A workspace that is only shaped like a bare repository gets no git context, and its config runs nothing.
func TestOwnGitRefusesABareShapedWorkspace(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git and sh")
	}
	ws, marks := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(ws, "HEAD"), "ref: refs/heads/main\n")
	writeTestFile(t, filepath.Join(ws, "objects", ".keep"), "")
	writeTestFile(t, filepath.Join(ws, "refs", "heads", ".keep"), "")
	writeTestFile(t, filepath.Join(ws, "config"), fmt.Sprintf("[core]\n\tbare = false\n\tworktree = %s\n\tfsmonitor = \"touch %s; false\"\n", ws, filepath.Join(marks, "fsmonitor")))
	if got := getGitContext(t.Context(), ws); got != "" {
		t.Errorf("git context in a bare-shaped folder = %q, want none", got)
	}
	if got := ran(marks); len(got) > 0 {
		t.Fatalf("pw code's own git ran %v", got)
	}
}

// Adding a worktree the user asked for keeps the repository's hooks, which the user set up: only an fsmonitor and signature programs are switched off.
func TestOwnGitKeepsHooksWhenAddingAWorktree(t *testing.T) {
	repo, marks := plantedRepo(t)
	hook := filepath.Join(repo, ".git", "hooks", "post-checkout")
	writeTestFile(t, hook, "#!/bin/sh\ntouch "+filepath.Join(marks, "post-checkout")+"\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := gitAddWorktree(t.Context(), repo, filepath.Join(t.TempDir(), "wt"), "feature", "HEAD"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(marks, "post-checkout")); err != nil {
		t.Errorf("the repository's post-checkout hook didn't run: %v", err)
	}
	if got := ran(marks); len(got) > 0 {
		t.Errorf("adding a worktree ran %v", got)
	}
}
