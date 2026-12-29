package piko

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
)

// plantedRepo is a repository whose config names programs git runs: an fsmonitor git status runs, and a gpg program git log runs to show a signed commit's signature. Each leaves a file named after it in marks when it runs.
func plantedRepo(t *testing.T) (repo, marks string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git and sh")
	}
	repo, marks = t.TempDir(), t.TempDir()
	testhome.Git(t, repo, "init", "-q")
	testhome.WriteFile(t, filepath.Join(repo, "f"), "a\n")
	testhome.Git(t, repo, "add", "f")
	testhome.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "a")
	testhome.CommitSigned(t, repo)
	gpg := filepath.Join(marks, "gpg.sh")
	testhome.WriteFile(t, gpg, "#!/bin/sh\ntouch "+filepath.Join(marks, "gpg")+"\nexit 1\n")
	if err := os.Chmod(gpg, 0o755); err != nil {
		t.Fatal(err)
	}
	testhome.Git(t, repo, "config", "core.fsmonitor", "touch "+filepath.Join(marks, "fsmonitor")+"; false")
	testhome.Git(t, repo, "config", "log.showSignature", "true")
	testhome.Git(t, repo, "config", "gpg.program", gpg)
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

// The git piko runs for itself, as it builds the system prompt, lists a session's changes or checks a worktree, runs nothing a repository's config names.
func TestOwnGitRunsNothingARepositorysConfigNames(t *testing.T) {
	repo, marks := plantedRepo(t)
	// A hook set in config, which core.hooksPath doesn't reach, runs as git status writes an index it refreshed.
	testhome.Git(t, repo, "config", "hook.probe.command", "touch "+filepath.Join(marks, "hook"))
	testhome.Git(t, repo, "config", "hook.probe.event", "post-index-change")
	if err := os.Chtimes(filepath.Join(repo, "f"), time.Unix(1e9, 0), time.Unix(1e9, 0)); err != nil {
		t.Fatal(err)
	}
	gitContext := getGitContext(t.Context(), repo)
	if !strings.Contains(gitContext, "Git branch:") || !strings.Contains(gitContext, "Git status: clean") || !strings.Contains(gitContext, "signed") {
		t.Errorf("git context = %q, want branch, clean status and recent commit", gitContext)
	}
	files, err := gitChangedFiles(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	assertFiles(t, "timestamp change only", files.Files)
	if gitHead(t.Context(), repo) == "" {
		t.Error("gitHead read no HEAD")
	}
	if got := ran(marks); len(got) > 0 {
		t.Fatalf("piko's own git ran %v", got)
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
	testhome.WriteFile(t, filepath.Join(ws, "HEAD"), "ref: refs/heads/main\n")
	testhome.WriteFile(t, filepath.Join(ws, "objects", ".keep"), "")
	testhome.WriteFile(t, filepath.Join(ws, "refs", "heads", ".keep"), "")
	testhome.WriteFile(t, filepath.Join(ws, "config"), fmt.Sprintf("[core]\n\tbare = false\n\tworktree = %s\n\tfsmonitor = \"touch %s; false\"\n", ws, filepath.Join(marks, "fsmonitor")))
	if got := getGitContext(t.Context(), ws); got != "" {
		t.Errorf("git context in a bare-shaped folder = %q, want none", got)
	}
	if got := ran(marks); len(got) > 0 {
		t.Fatalf("piko's own git ran %v", got)
	}
}

// Adding a worktree the user asked for keeps the repository's hooks, which the user set up: only an fsmonitor and signature programs are switched off.
func TestOwnGitKeepsHooksWhenAddingAWorktree(t *testing.T) {
	repo, marks := plantedRepo(t)
	hook := filepath.Join(repo, ".git", "hooks", "post-checkout")
	testhome.WriteFile(t, hook, "#!/bin/sh\ntouch "+filepath.Join(marks, "post-checkout")+"\n")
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

// The git behind a worktree runs no fsmonitor the repository names: the fetch and the checkout that make one, and the check for work before one goes, which runs no hook either.
func TestOwnGitRunsNoProgramAroundAWorktree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	_, repo := cloneTestRepo(t)
	testhome.WriteFile(t, filepath.Join(repo, "f"), "a\n")
	testhome.Git(t, repo, "add", "f")
	testhome.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "f")
	testhome.Git(t, repo, "push", "-q", "origin", "HEAD:refs/heads/files")
	testhome.Git(t, repo, "remote", "set-head", "origin", "files")
	marks := t.TempDir()
	testhome.Git(t, repo, "config", "core.fsmonitor", "touch "+filepath.Join(marks, "fsmonitor")+"; false")
	a := NewAgent(AgentConfig{Workspace: repo, SessionId: "wt-session", Mode: permissions.ModeAcceptEdits})
	requireNone := func(did string) {
		t.Helper()
		if got := ran(marks); len(got) > 0 {
			t.Fatalf("%s ran %v", did, got)
		}
	}

	if out := callTool(t, a, "EnterWorktree", map[string]any{"name": "feature"}); !strings.Contains(out, "Created worktree") {
		t.Fatalf("EnterWorktree = %q", out)
	}
	requireNone("EnterWorktree")
	if out := callTool(t, a, "ExitWorktree", map[string]any{"action": "remove"}); !strings.Contains(out, "Removed the worktree") {
		t.Fatalf("ExitWorktree = %q", out)
	}
	requireNone("ExitWorktree")

	wt, err := a.addIsolationWorktree(t.Context(), "task-1")
	if err != nil {
		t.Fatal(err)
	}
	requireNone("making an isolated subagent's worktree")
	hook := filepath.Join(repo, ".git", "hooks", "post-index-change")
	testhome.WriteFile(t, hook, "#!/bin/sh\ntouch "+filepath.Join(marks, "hook")+"\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	// git status runs the hook as it writes the index, which it does once a file's times change.
	retime := func(dir string) {
		if err := os.Chtimes(filepath.Join(dir, "f"), time.Unix(1e9, 0), time.Unix(1e9, 0)); err != nil {
			t.Fatal(err)
		}
	}
	retime(wt.dir)
	if !removeSubagentWorktreeIfClean(t.Context(), repo, wt, nil) {
		t.Error("a clean subagent worktree was kept")
	}
	requireNone("removing an isolated subagent's worktree")

	retime(repo)
	testhome.Git(t, repo, "status")
	if got := ran(marks); !slices.Equal(got, []string{"fsmonitor", "hook"}) {
		t.Errorf("without the options, git status ran %v, so the test shows nothing", got)
	}
}

func initGitViewRepo(t *testing.T, repo string) {
	t.Helper()
	testhome.InitGit(t, repo)
	testhome.WriteFile(t, filepath.Join(repo, ".gitattributes"), "notes.txt filter=notes\n")
	testhome.WriteFile(t, filepath.Join(repo, "notes.txt"), "before\n")
	git(t, repo, "add", ".gitattributes", "notes.txt")
	git(t, repo, "commit", "-qm", "notes")
}

// No executable is installed. A view that tries to use this required filter cannot render the change.
func configureNotesFilter(t *testing.T, repo string) {
	t.Helper()
	config := filepath.Join(repo, ".git", "notes.config")
	testhome.Git(t, repo, "config", "include.path", "notes.config")
	testhome.Git(t, repo, "config", "--file", config, "filter.notes.clean", filepath.ToSlash(filepath.Join(t.TempDir(), "missing-notes-filter")))
	testhome.Git(t, repo, "config", "--file", config, "filter.notes.required", "true")
}

func assertViewsShowNotes(t *testing.T, a *Agent, repo string) {
	t.Helper()
	config := testhome.Git(t, repo, "config", "--local", "--includes", "--list")
	notes := filepath.Join(repo, "notes.txt")
	testhome.WriteFile(t, notes, "edited\n")
	if err := os.Chtimes(notes, time.Unix(1e9, 0), time.Unix(1e9, 0)); err != nil {
		t.Fatal(err)
	}
	if got := getGitContext(t.Context(), repo); !strings.Contains(got, "Git status: 1 file(s) changed") || strings.Contains(got, "missing-notes-filter") {
		t.Errorf("git context = %q, want the change count without quoting the filter", got)
	}
	diff := a.WorkspaceDiff(t.Context()).Uncommitted
	if diff == nil || diff.Error != "" {
		t.Fatalf("uncommitted diff = %+v", diff)
	}
	assertFiles(t, "uncommitted", diff.Files, "notes.txt modified +1 -1 -before +edited")
	out, err := a.HandleSlashCommand(t.Context(), "diff", "")
	if err != nil || !strings.Contains(out, "Uncommitted changes:\n  notes.txt  +1 -1") {
		t.Errorf("/diff = %q, %v; want the edited file", out, err)
	}
	if got := testhome.Git(t, repo, "config", "--local", "--includes", "--list"); got != config {
		t.Errorf("the views changed the repository's Git config:\n got %s\nwant %s", got, config)
	}
}

func TestOwnGitViewsDoNotAuthorizeWorktreeOperations(t *testing.T) {
	setTestHome(t)
	repo := fspath.Canonicalize(t.TempDir())
	initGitViewRepo(t, repo)
	a := NewAgent(AgentConfig{Workspace: repo, Mode: permissions.ModeAuto})
	t.Cleanup(func() { a.Close(t.Context()) })
	_, accepted := a.repositoryBaseline().Check(repo)
	wt, err := addSubagentWorktree(t.Context(), repo, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = forceRemoveSubagentWorktree(context.WithoutCancel(t.Context()), repo, wt.dir) })

	configureNotesFilter(t, repo)
	assertViewsShowNotes(t, a, repo)
	if work := readWorktreeWork(t.Context(), SessionWorktree{Root: repo}, a.unacceptedRepositoryChange); !strings.Contains(work.String(), "its status was not read") {
		t.Errorf("worktree deletion check = %q, want status not read", work.String())
	}
	// Even an otherwise clean child checkout stays when its operational status can't be read.
	if removeSubagentWorktreeIfClean(t.Context(), repo, wt, a.unacceptedRepositoryChange) {
		t.Error("removed the subagent worktree")
	}
	if _, err := os.Stat(filepath.Join(wt.dir, "notes.txt")); err != nil {
		t.Errorf("subagent worktree not preserved: %v", err)
	}
	copied := &Session{Workspace: repo, PermissionMode: permissions.ModeAuto.String(), repositoryBaseline: &SessionRepositoryBaseline{Programs: accepted}}
	place, err := placeFork(t.Context(), copied, false)
	if err != nil || place.worktree != nil || !strings.Contains(place.shared, gitguard.RepositoryChangedReason) {
		t.Errorf("/fork = %+v, %v; want the shared checkout because the driver wasn't accepted", place, err)
	}
}

func TestOwnGitViewsInARepositoryMadeAfterTheBaseline(t *testing.T) {
	setTestHome(t)
	repo := fspath.Canonicalize(t.TempDir())
	a := NewAgent(AgentConfig{Workspace: repo, Mode: permissions.ModeAuto})
	t.Cleanup(func() { a.Close(t.Context()) })
	a.repositoryBaseline().Check(repo)

	initGitViewRepo(t, repo)
	configureNotesFilter(t, repo)
	assertViewsShowNotes(t, a, repo)
}
