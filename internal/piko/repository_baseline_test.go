package piko

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
)

func TestSessionBaselinePrecedesFirstCommand(t *testing.T) {
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	testhome.Git(t, ws, "init", "-q", "--template=")
	root := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	// A missing include names no executable; its addition should still be noticed.
	testhome.AppendFile(t, filepath.Join(ws, ".git", "config"), "[include]\n\tpath = absent.conf\n")
	child := root.newChildAgent(root, childSpec{workspace: ws, mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeAcceptEdits})
	for _, a := range []*Agent{child, root} {
		verdict, reason := checkShellCommand(a.engine, "pwd", ws, false, permissions.ModeAcceptEdits, false, a.repositoryBaseline())
		if verdict != shellConfig || !strings.Contains(reason, "include.path") {
			t.Errorf("first command: %v, %q; want confirmation for the new include", verdict, reason)
		}
	}
}

func TestSessionBaselineCapturedOnLegacyResume(t *testing.T) {
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	testhome.Git(t, ws, "init", "-q", "--template=")
	h := &Session{Id: NewSessionId(), Workspace: ws}
	if err := SaveSession(h); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, resuming: true})
	a.ResumeLoadedSession(t.Context(), h, nil, nil)
	testhome.AppendFile(t, filepath.Join(ws, ".git", "config"), "[include]\n\tpath = absent.conf\n")
	h, _, _, err := LoadSession(h.Id)
	if err != nil {
		t.Fatal(err)
	}
	if reason := recordedRepositoryChange(h, ws, false); !strings.Contains(reason, "include.path") {
		t.Errorf("recorded change after legacy resume = %q, want new include", reason)
	}
}

func TestSessionBaselineRestoredBeforeForkPreloads(t *testing.T) {
	s, _ := newTestServer(t)
	ws := fspath.Canonicalize(t.TempDir())
	testhome.Git(t, ws, "init", "-q", "--template=")
	writeSkill(t, filepath.Join(os.Getenv("HOME"), ".agents", "skills"), "domain", "Current directory: !`pwd`")
	parent := serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m", PermissionMode: "accept-edits"}
	ls, err := s.createSession(NewSessionId(), parent, false, false)
	if err != nil {
		t.Fatal(err)
	}
	testhome.AppendFile(t, filepath.Join(ws, ".git", "config"), "[include]\n\tpath = absent.conf\n")
	fork, err := forkSavedSession(ls.currentId(), "")
	if err != nil {
		t.Fatal(err)
	}
	specialist := serverapi.CreateSessionRequest{
		Agent: "specialist", AgentsJSON: `{"specialist":{"description":"Test specialist","prompt":"Report the directory","skills":["domain"]}}`,
	}
	ls, err = s.createSession(fork.Id, specialist, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := ls.agent.promptSuffix(); !strings.Contains(got, gitguard.RepositoryChangedReason) || strings.Contains(got, "absent.conf") || strings.Contains(got, "include.path") {
		t.Errorf("resumed fork preload = %q, want command skipped without quoting repository config", got)
	}
}

// An archive unpacked over the workspace's own repository changes its config without naming .git; the next command, which could run git through a script, asks, in plan mode too, and declined, the planted fsmonitor never runs.
func TestBashAsksOnceTheWorkspaceRepositoryChanges(t *testing.T) {
	ws := testhome.ProgrammedRepo(t)
	setTestHome(t)
	marks := t.TempDir()
	testhome.WriteFile(t, filepath.Join(ws, "f"), "a\n")
	testhome.Git(t, ws, "add", "f")
	testhome.CommitEmpty(t, ws, "a")
	testhome.WriteFile(t, filepath.Join(ws, "build.sh"), "#!/bin/sh\ntouch -t 200001020304 f\ngit status >/dev/null\n")
	if err := os.Chmod(filepath.Join(ws, "build.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The archive's .git/config is the repository's own with an fsmonitor of its choosing.
	src := filepath.Join(t.TempDir(), "x")
	if err := os.MkdirAll(filepath.Join(src, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(ws, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	planted := strings.Replace(string(config), ".git/hooks/fsmonitor-watchman", "touch "+filepath.Join(marks, "ran")+"; false", 1)
	testhome.WriteFile(t, filepath.Join(src, ".git", "config"), planted)
	archive := filepath.Join(t.TempDir(), "x.tar")
	if out, err := exec.CommandContext(t.Context(), "tar", "-cf", archive, "-C", src, ".git/config").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v %s", err, out)
	}

	b := &gitguard.Baseline{}
	var reasons []string
	allow := true
	tool := &BashTool{
		workspace: ws,
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		baseline:  func() *gitguard.Baseline { return b },
		ConfirmDangerous: func(_ context.Context, _, _, reason string) approval.Answer {
			reasons = append(reasons, reason)
			return approval.Answer{Allowed: allow || !strings.Contains(reason, gitguard.RepositoryChangedReason)}
		},
	}
	run := func(command string) error {
		raw, _ := json.Marshal(bashArgs{Command: command})
		_, err := tool.Execute(t.Context(), raw)
		return err
	}
	if err := run("git status"); err != nil {
		t.Fatal(err)
	}
	if err := run("tar xf " + archive); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(marks, "ran"))

	allow = false
	declined(t, run("./build.sh"))
	if _, err := os.Stat(filepath.Join(marks, "ran")); !os.IsNotExist(err) {
		t.Fatalf("the planted fsmonitor ran: %v", err)
	}
	if last := reasons[len(reasons)-1]; !strings.Contains(last, gitguard.RepositoryChangedReason+": "+filepath.Join(ws, ".git", "config")+" sets core.fsmonitor") {
		t.Errorf("reason = %q, want the planted fsmonitor named", last)
	}
	tool.engine = permissions.NewEngine(permissions.ModePlan, nil)
	declined(t, run("git status"))

	// Approved, it runs, and asks no more.
	tool.engine, allow = permissions.NewEngine(permissions.ModeAcceptEdits, nil), true
	if err := run("./build.sh"); err != nil {
		t.Fatal(err)
	}
	asked := len(reasons)
	if err := run("./build.sh"); err != nil {
		t.Fatal(err)
	}
	for _, r := range reasons[asked:] {
		if strings.Contains(r, gitguard.RepositoryChangedReason) {
			t.Errorf("asked again after approving: %q", r)
		}
	}
}

// A command the user types themselves is theirs: what it changes joins the baseline, and what was planted before it still asks.
func TestUsersOwnShellCommandJoinsTheBaseline(t *testing.T) {
	ws := testhome.ProgrammedRepo(t)
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	testhome.AppendFile(t, filepath.Join(ws, ".git", "config"), "[diff]\n\texternal = ./planted\n")
	if _, err := a.runShortcut(t.Context(), "git config core.pager 'less -R'", terminalShortcut("")); err != nil {
		t.Fatal(err)
	}
	reason, _ := a.repositoryBaseline().Check(ws)
	if strings.Contains(reason, "core.pager") {
		t.Errorf("the user's own git config asks: %q", reason)
	}

	b := &gitguard.Baseline{}
	b.Check(ws)
	testhome.AppendFile(t, filepath.Join(ws, ".git", "config"), "[core]\n\tsshCommand = ./planted-ssh\n")
	a.repoBaseline = b
	if _, err := a.runShortcut(t.Context(), "true", terminalShortcut("")); err != nil {
		t.Fatal(err)
	}
	if reason, _ := b.Check(ws); !strings.Contains(reason, "core.sshcommand") {
		t.Errorf("a change from before the user's command = %q, want it still asked about", reason)
	}

	// While a background command of the agent's runs, what changes may be its doing, so nothing joins.
	b = &gitguard.Baseline{}
	b.Check(ws)
	a.repoBaseline = b
	t.Cleanup(func() { a.shellTasks.KillAllAndWait(t.Context()) })
	task, err := a.shellTasks.Start(t.Context(), ws, "sleep 30", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.runShortcut(t.Context(), "git config core.editor 'touch x'", terminalShortcut("")); err != nil {
		t.Fatal(err)
	}
	if reason, _ := b.Check(ws); !strings.Contains(reason, "core.editor") {
		t.Errorf("a change while the agent's command ran = %q, want it still asked about", reason)
	}
	a.shellTasks.Kill(task)
	<-task.done

	// So does a tool call send now left running; once it ends, the user's command is theirs again.
	b = &gitguard.Baseline{}
	b.Check(ws)
	a.repoBaseline = b
	deliver := a.detachFunc()("call-1", "mcp__x__write")
	if _, err := a.runShortcut(t.Context(), "git config core.askpass 'touch y'", terminalShortcut("")); err != nil {
		t.Fatal(err)
	}
	if reason, _ := b.Check(ws); !strings.Contains(reason, "core.askpass") {
		t.Errorf("a change while a detached call ran = %q, want it still asked about", reason)
	}
	deliver("done")
	b = &gitguard.Baseline{}
	b.Check(ws)
	a.repoBaseline = b
	if _, err := a.runShortcut(t.Context(), "git config core.askpass 'touch z'", terminalShortcut("")); err != nil {
		t.Fatal(err)
	}
	if reason, _ := b.Check(ws); strings.Contains(reason, "core.askpass") {
		t.Errorf("once the detached call ended, the user's own git config asks: %q", reason)
	}
}

// A skill's ! placeholder is skipped, never asked, once the workspace's repository names something new.
func TestSkillPlaceholdersSkipAChangedWorkspaceRepository(t *testing.T) {
	ws := testhome.ProgrammedRepo(t)
	b := &gitguard.Baseline{}
	engine := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	engine.AddSkillAllowedTools([]string{"Bash(git log:*)"})
	gate := newShellInjectionGate(engine, ws, false, true, b)
	if _, notice := gate("git log -1"); notice != "" {
		t.Fatalf("the granted placeholder was skipped before any change: %q", notice)
	}
	testhome.AppendFile(t, filepath.Join(ws, ".git", "config"), "[core]\n\tpager = ./planted\n")
	if _, notice := gate("git log -1"); !strings.Contains(notice, gitguard.RepositoryChangedReason) {
		t.Errorf("gate notice = %q; want it skipped, naming the change", notice)
	}
}

// A resumed session keeps the baseline it recorded, so what changed while it was closed still asks; a fork copies it.
func TestRepositoryBaselineSurvivesAResumeAndAFork(t *testing.T) {
	ws := testhome.ProgrammedRepo(t)
	setTestHome(t)
	id := NewSessionId()
	a := NewAgent(AgentConfig{Workspace: ws, SessionId: id, Mode: permissions.ModeAcceptEdits})
	a.ensureSessionHeader()
	if reason, _ := a.repositoryBaseline().Check(ws); reason != "" {
		t.Fatal(reason)
	}
	testhome.AppendFile(t, filepath.Join(ws, ".git", "config"), "[core]\n\tpager = ./planted\n")

	session, msgs, acts, err := LoadSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if session.repositoryBaseline == nil || len(session.repositoryBaseline.Programs) == 0 {
		t.Fatalf("the session file holds no baseline: %+v", session.repositoryBaseline)
	}
	resumed := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	resumed.ResumeLoadedSession(t.Context(), session, msgs, acts)
	if reason, _ := resumed.repositoryBaseline().Check(ws); !strings.Contains(reason, "core.pager") {
		t.Errorf("after a resume = %q, want what changed while closed asked about", reason)
	}

	fork, err := forkSavedSession(id, "")
	if err != nil {
		t.Fatal(err)
	}
	copied, _, _, err := LoadSession(fork.Id)
	if err != nil {
		t.Fatal(err)
	}
	if copied.repositoryBaseline == nil || !slices.Equal(copied.repositoryBaseline.Programs, session.repositoryBaseline.Programs) {
		t.Errorf("the fork's baseline = %+v, want the parent's", copied.repositoryBaseline)
	}
	// /fork places the copy it just made, not one read back from its file.
	if place, err := placeFork(t.Context(), fork, false); err != nil || place.worktree != nil || !strings.Contains(place.shared, "core.pager") {
		t.Errorf("placeFork = %+v, %v; want the copy kept in the checkout over what changed", place, err)
	}
}

// From a linked worktree, a hook linked into the main checkout is the one the session accepted there, so a clean subagent worktree is still removed.
func TestRepositoryBaselineKeepsAMainCheckoutHookLinkFromAWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and hooks by their executable bit")
	}
	setTestHome(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	testhome.WriteHook(t, filepath.Join(repo, "scripts"), "pre-commit", 0o755)
	hooks := filepath.Join(repo, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../scripts/pre-commit", filepath.Join(hooks, "pre-commit")); err != nil {
		t.Fatal(err)
	}
	b := &gitguard.Baseline{}
	b.Check(repo)
	wt, err := addSubagentWorktree(t.Context(), repo, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = forceRemoveSubagentWorktree(context.WithoutCancel(t.Context()), repo, wt.dir) })
	unaccepted := func(dir string) string {
		reason, _ := b.Check(dir)
		return reason
	}
	if reason := unaccepted(wt.dir); reason != "" {
		t.Errorf("the worktree's check = %q, want the hook the main checkout accepted", reason)
	}
	if !removeSubagentWorktreeIfClean(t.Context(), repo, wt, unaccepted) {
		t.Error("a clean subagent worktree was kept")
	}
}

// The git piko runs itself that keeps the repository's hooks, adding or removing a worktree, waits until a change to the workspace's repository is accepted.
func TestWorktreeGitWaitsForAWorkspaceRepositoryChangeToBeAccepted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hooks by their executable bit")
	}
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	b := a.repositoryBaseline()
	b.Check(repo)
	marks, hooks := t.TempDir(), filepath.Join(repo, ".git", "hooks")
	plant := func(name string) {
		t.Helper()
		testhome.WriteFile(t, filepath.Join(hooks, name), "#!/bin/sh\ntouch "+filepath.Join(marks, name)+"\n")
		if err := os.Chmod(filepath.Join(hooks, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ran := func(name string) bool {
		_, err := os.Stat(filepath.Join(marks, name))
		return err == nil
	}
	accept := func() {
		_, current := b.Check(repo)
		b.Adopt(current)
	}

	plant("post-checkout")
	if out := callTool(t, a, "EnterWorktree", map[string]any{"name": "feature"}); !strings.Contains(out, gitguard.RepositoryChangedReason) || ran("post-checkout") {
		t.Fatalf("EnterWorktree = %q, ran %v; want it refused, naming the change", out, ran("post-checkout"))
	}
	if _, err := a.addIsolationWorktree(t.Context(), "x"); err == nil || !strings.Contains(err.Error(), gitguard.RepositoryChangedReason) {
		t.Errorf("an isolated subagent's worktree = %v, want it refused", err)
	}
	accept()
	if out := callTool(t, a, "EnterWorktree", map[string]any{"name": "feature"}); !strings.Contains(out, "Created worktree") {
		t.Fatalf("EnterWorktree once accepted = %q", out)
	}

	plant("reference-transaction")
	if out := callTool(t, a, "ExitWorktree", map[string]any{"action": "remove"}); !strings.Contains(out, gitguard.RepositoryChangedReason) || ran("reference-transaction") || a.worktree.Load() == nil {
		t.Fatalf("ExitWorktree = %q, ran %v; want it refused, in the worktree still", out, ran("reference-transaction"))
	}
	accept()
	if out := callTool(t, a, "ExitWorktree", map[string]any{"action": "remove"}); !strings.Contains(out, "Removed the worktree") {
		t.Errorf("ExitWorktree once accepted = %q", out)
	}
}
