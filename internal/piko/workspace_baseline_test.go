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

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
)

// baselineWorkspace is a repository with the user's own setup: an fsmonitor, a pre-commit hook in .git/hooks, and husky's hooks in the working tree.
func baselineWorkspace(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and hooks by their executable bit")
	}
	ws := fspath.Canonicalize(t.TempDir())
	gitRepoAt(t, ws, "core.fsmonitor", ".git/hooks/fsmonitor-watchman", "core.hooksPath", ".husky")
	writeHook(t, filepath.Join(ws, ".git", "hooks"), "pre-commit", 0o755)
	writeHook(t, filepath.Join(ws, ".husky"), "pre-commit", 0o755)
	return ws
}

func appendConfig(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func TestSessionBaselinePrecedesFirstCommand(t *testing.T) {
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	runGit(t, ws, "init", "-q", "--template=")
	root := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	// A missing include names no executable; its addition should still be noticed.
	appendConfig(t, filepath.Join(ws, ".git", "config"), "[include]\n\tpath = absent.conf\n")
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
	runGit(t, ws, "init", "-q", "--template=")
	h := &Session{Id: NewSessionId(), Workspace: ws}
	if err := SaveSession(h); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, resuming: true})
	a.ResumeLoadedSession(t.Context(), h, nil, nil)
	appendConfig(t, filepath.Join(ws, ".git", "config"), "[include]\n\tpath = absent.conf\n")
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
	runGit(t, ws, "init", "-q", "--template=")
	writeSkill(t, filepath.Join(os.Getenv("HOME"), ".agents", "skills"), "domain", "Current directory: !`pwd`")
	parent := serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m", PermissionMode: "accept-edits"}
	ls, err := s.createSession(NewSessionId(), parent, false, false)
	if err != nil {
		t.Fatal(err)
	}
	appendConfig(t, filepath.Join(ws, ".git", "config"), "[include]\n\tpath = absent.conf\n")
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
	if got := ls.agent.promptSuffix(); !strings.Contains(got, workspaceRepositoryChangedReason) || strings.Contains(got, "absent.conf") || strings.Contains(got, "include.path") {
		t.Errorf("resumed fork preload = %q, want command skipped without quoting repository config", got)
	}
}

// The baseline holds what the workspace's own repository names when the session starts, and asks about anything it gains that names a program, however it got there.
func TestRepositoryBaselineAsksAboutWhatTheWorkspaceRepositoryGains(t *testing.T) {
	ws := baselineWorkspace(t)
	git := filepath.Join(ws, ".git")
	b := &repositoryBaseline{}
	if reason, _ := b.check(ws); reason != "" {
		t.Fatalf("the first check = %q, want the baseline taken", reason)
	}
	if reason, _ := b.check(ws); reason != "" {
		t.Fatalf("the user's own setup asks: %q", reason)
	}
	// A working-tree hook is reviewed as any file is.
	writeTestFile(t, filepath.Join(ws, ".husky", "pre-commit"), "#!/bin/sh\necho changed\n")
	if reason, _ := b.check(ws); reason != "" {
		t.Errorf("editing husky's hook asks: %q", reason)
	}

	asks := func(t *testing.T, change func(), want string) {
		t.Helper()
		change()
		reason, current := b.check(ws)
		if !strings.HasPrefix(reason, workspaceRepositoryChangedReason+": ") || !strings.Contains(reason, want) {
			t.Fatalf("reason = %q, want it to name %q", reason, want)
		}
		// Approved, it joins the baseline and asks no more.
		b.adopt(current)
		if reason, _ := b.check(ws); reason != "" {
			t.Fatalf("after approving, %q", reason)
		}
	}
	t.Run("config an archive brings", func(t *testing.T) {
		asks(t, func() { appendConfig(t, filepath.Join(git, "config"), "[core]\n\tpager = \"touch x; less\"\n") }, filepath.Join(git, "config")+` sets core.pager to "touch x; less"`)
	})
	t.Run("a hook it replaces", func(t *testing.T) {
		asks(t, func() {
			writeHook(t, filepath.Join(git, "hooks"), "pre-commit", 0o755)
			appendConfig(t, filepath.Join(git, "hooks", "pre-commit"), "touch x\n")
		}, filepath.Join(git, "hooks", "pre-commit")+" is a hook git may run")
	})
	t.Run("a hook it adds", func(t *testing.T) {
		asks(t, func() { writeHook(t, filepath.Join(git, "hooks"), "post-index-change", 0o755) }, "post-index-change is a hook git may run")
	})
	t.Run("hooks it moves", func(t *testing.T) {
		asks(t, func() { runGit(t, ws, "config", "core.hooksPath", "elsewhere") }, `sets core.hookspath to "elsewhere"`)
	})
	t.Run("a file the config includes", func(t *testing.T) {
		writeTestFile(t, filepath.Join(ws, "shared.gitconfig"), "[user]\n\tname = x\n")
		runGit(t, ws, "config", "include.path", "../shared.gitconfig")
		b.adopt(workspaceRepositoryPrograms(ws))
		asks(t, func() { appendConfig(t, filepath.Join(ws, "shared.gitconfig"), "[diff]\n\texternal = ./x\n") }, filepath.Join(ws, "shared.gitconfig")+` sets diff.external to "./x"`)
	})
	t.Run("a submodule kept in the git directory", func(t *testing.T) {
		module := filepath.Join(git, "modules", "s")
		asks(t, func() {
			runGit(t, ws, "init", "-q", "--bare", module)
			runGit(t, module, "config", "core.fsmonitor", "touch x; false")
		}, filepath.Join(module, "config")+" sets core.fsmonitor")
	})

	// An approved git config is expected with the value it wrote, and no other.
	b.expect([][2]string{{"core.sshcommand", "ssh -i key"}})
	runGit(t, ws, "config", "core.sshCommand", "ssh -i key")
	if reason, _ := b.check(ws); reason != "" {
		t.Errorf("the approved git config asks: %q", reason)
	}
	runGit(t, ws, "config", "core.sshCommand", "touch x")
	if reason, _ := b.check(ws); !strings.Contains(reason, `core.sshcommand to "touch x"`) {
		t.Errorf("a different value = %q, want it asked about", reason)
	}
}

// The baseline is written once the header is, again for a session that moved to a new file, and not before.
func TestRepositoryBaselineRecordsOnce(t *testing.T) {
	ws := baselineWorkspace(t)
	var records [][]repositoryProgram
	saved := false
	b := &repositoryBaseline{record: func(p []repositoryProgram) bool {
		if saved {
			records = append(records, p)
		}
		return saved
	}}
	b.check(ws)
	if len(records) != 0 {
		t.Fatalf("recorded ahead of the header: %v", records)
	}
	saved = true
	b.flush()
	b.flush()
	b.check(ws)
	if len(records) != 1 || len(records[0]) == 0 {
		t.Fatalf("records = %v, want one, with the user's setup", records)
	}
	b.rerecord()
	b.flush()
	if len(records) != 2 {
		t.Errorf("records after moving files = %d, want 2", len(records))
	}
}

// An archive unpacked over the workspace's own repository changes its config without naming .git; the next command, which could run git through a script, asks, in plan mode too, and declined, the planted fsmonitor never runs.
func TestBashAsksOnceTheWorkspaceRepositoryChanges(t *testing.T) {
	ws := baselineWorkspace(t)
	setTestHome(t)
	marks := t.TempDir()
	writeTestFile(t, filepath.Join(ws, "f"), "a\n")
	runGit(t, ws, "add", "f")
	commitEmpty(t, ws, "a")
	writeTestFile(t, filepath.Join(ws, "build.sh"), "#!/bin/sh\ntouch -t 200001020304 f\ngit status >/dev/null\n")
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
	writeTestFile(t, filepath.Join(src, ".git", "config"), planted)
	archive := filepath.Join(t.TempDir(), "x.tar")
	if out, err := exec.CommandContext(t.Context(), "tar", "-cf", archive, "-C", src, ".git/config").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v %s", err, out)
	}

	b := &repositoryBaseline{}
	var reasons []string
	allow := true
	tool := &BashTool{
		workspace: ws,
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		baseline:  func() *repositoryBaseline { return b },
		ConfirmDangerous: func(_ context.Context, _, _, reason string) ConfirmResult {
			reasons = append(reasons, reason)
			return ConfirmResult{Allowed: allow || !strings.Contains(reason, workspaceRepositoryChangedReason)}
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
	if last := reasons[len(reasons)-1]; !strings.Contains(last, workspaceRepositoryChangedReason+": "+filepath.Join(ws, ".git", "config")+" sets core.fsmonitor") {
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
		if strings.Contains(r, workspaceRepositoryChangedReason) {
			t.Errorf("asked again after approving: %q", r)
		}
	}
}

// A command the user types themselves is theirs: what it changes joins the baseline, and what was planted before it still asks.
func TestUsersOwnShellCommandJoinsTheBaseline(t *testing.T) {
	ws := baselineWorkspace(t)
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	appendConfig(t, filepath.Join(ws, ".git", "config"), "[diff]\n\texternal = ./planted\n")
	if _, err := a.runShortcut(t.Context(), "git config core.pager 'less -R'", terminalShortcut("")); err != nil {
		t.Fatal(err)
	}
	reason, _ := a.repositoryBaseline().check(ws)
	if strings.Contains(reason, "core.pager") {
		t.Errorf("the user's own git config asks: %q", reason)
	}

	b := &repositoryBaseline{}
	b.check(ws)
	appendConfig(t, filepath.Join(ws, ".git", "config"), "[core]\n\tsshCommand = ./planted-ssh\n")
	a.repoBaseline = b
	if _, err := a.runShortcut(t.Context(), "true", terminalShortcut("")); err != nil {
		t.Fatal(err)
	}
	if reason, _ := b.check(ws); !strings.Contains(reason, "core.sshcommand") {
		t.Errorf("a change from before the user's command = %q, want it still asked about", reason)
	}

	// While a background command of the agent's runs, what changes may be its doing, so nothing joins.
	b = &repositoryBaseline{}
	b.check(ws)
	a.repoBaseline = b
	t.Cleanup(func() { a.shellTasks.KillAllAndWait(t.Context()) })
	task, err := a.shellTasks.Start(t.Context(), ws, "sleep 30", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.runShortcut(t.Context(), "git config core.editor 'touch x'", terminalShortcut("")); err != nil {
		t.Fatal(err)
	}
	if reason, _ := b.check(ws); !strings.Contains(reason, "core.editor") {
		t.Errorf("a change while the agent's command ran = %q, want it still asked about", reason)
	}
	a.shellTasks.Kill(task)
	<-task.done

	// So does a tool call send now left running; once it ends, the user's command is theirs again.
	b = &repositoryBaseline{}
	b.check(ws)
	a.repoBaseline = b
	deliver := a.detachFunc()("call-1", "mcp__x__write")
	if _, err := a.runShortcut(t.Context(), "git config core.askpass 'touch y'", terminalShortcut("")); err != nil {
		t.Fatal(err)
	}
	if reason, _ := b.check(ws); !strings.Contains(reason, "core.askpass") {
		t.Errorf("a change while a detached call ran = %q, want it still asked about", reason)
	}
	deliver("done")
	b = &repositoryBaseline{}
	b.check(ws)
	a.repoBaseline = b
	if _, err := a.runShortcut(t.Context(), "git config core.askpass 'touch z'", terminalShortcut("")); err != nil {
		t.Fatal(err)
	}
	if reason, _ := b.check(ws); strings.Contains(reason, "core.askpass") {
		t.Errorf("once the detached call ended, the user's own git config asks: %q", reason)
	}
}

// A skill's ! placeholder is skipped, never asked, once the workspace's repository names something new.
func TestSkillPlaceholdersSkipAChangedWorkspaceRepository(t *testing.T) {
	ws := baselineWorkspace(t)
	b := &repositoryBaseline{}
	engine := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	engine.AddSkillAllowedTools([]string{"Bash(git log:*)"})
	gate := newShellInjectionGate(engine, ws, false, true, b)
	if _, notice := gate("git log -1"); notice != "" {
		t.Fatalf("the granted placeholder was skipped before any change: %q", notice)
	}
	appendConfig(t, filepath.Join(ws, ".git", "config"), "[core]\n\tpager = ./planted\n")
	if _, notice := gate("git log -1"); !strings.Contains(notice, workspaceRepositoryChangedReason) {
		t.Errorf("gate notice = %q; want it skipped, naming the change", notice)
	}
}

// A resumed session keeps the baseline it recorded, so what changed while it was closed still asks; a fork copies it.
func TestRepositoryBaselineSurvivesAResumeAndAFork(t *testing.T) {
	ws := baselineWorkspace(t)
	setTestHome(t)
	id := NewSessionId()
	a := NewAgent(AgentConfig{Workspace: ws, SessionId: id, Mode: permissions.ModeAcceptEdits})
	a.ensureSessionHeader()
	if reason, _ := a.repositoryBaseline().check(ws); reason != "" {
		t.Fatal(reason)
	}
	appendConfig(t, filepath.Join(ws, ".git", "config"), "[core]\n\tpager = ./planted\n")

	session, msgs, acts, err := LoadSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if session.repositoryBaseline == nil || len(session.repositoryBaseline.Programs) == 0 {
		t.Fatalf("the session file holds no baseline: %+v", session.repositoryBaseline)
	}
	resumed := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	resumed.ResumeLoadedSession(t.Context(), session, msgs, acts)
	if reason, _ := resumed.repositoryBaseline().check(ws); !strings.Contains(reason, "core.pager") {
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

// A link in .git/hooks that reaches into the working tree is recorded by where it leads: one an archive plants, or one moved to another file, asks, while an edit to the tracked script a link reaches, reviewed as any file's, doesn't.
func TestRepositoryBaselineRecordsAHookLinkByWhereItLeads(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and hooks by their executable bit")
	}
	ws := fspath.Canonicalize(t.TempDir())
	gitRepoAt(t, ws)
	hooks := filepath.Join(ws, ".git", "hooks")
	writeHook(t, filepath.Join(ws, "scripts"), "pre-commit", 0o755)
	writeHook(t, filepath.Join(ws, "scripts"), "other", 0o755)
	if err := os.Symlink("../../scripts/pre-commit", filepath.Join(hooks, "pre-commit")); err != nil {
		t.Fatal(err)
	}
	b := &repositoryBaseline{}
	b.check(ws)

	writeTestFile(t, filepath.Join(ws, "scripts", "pre-commit"), "#!/bin/sh\necho edited\n")
	if reason, _ := b.check(ws); reason != "" {
		t.Errorf("editing the tracked script a link reaches asks: %q", reason)
	}

	writeHook(t, ws, "evil.sh", 0o755)
	if err := os.Symlink("../../evil.sh", filepath.Join(hooks, "post-index-change")); err != nil {
		t.Fatal(err)
	}
	reason, current := b.check(ws)
	if want := filepath.Join(hooks, "post-index-change") + " is a hook git may run"; !strings.Contains(reason, want) {
		t.Errorf("a planted link = %q, want %q", reason, want)
	}
	b.adopt(current)

	if err := os.Remove(filepath.Join(hooks, "pre-commit")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../scripts/other", filepath.Join(hooks, "pre-commit")); err != nil {
		t.Fatal(err)
	}
	if reason, _ := b.check(ws); !strings.Contains(reason, filepath.Join(hooks, "pre-commit")+" is a hook git may run") {
		t.Errorf("a link moved to another file = %q, want it asked about", reason)
	}
}

// From a linked worktree, a hook linked into the main checkout is the one the session accepted there, so a clean subagent worktree is still removed.
func TestRepositoryBaselineKeepsAMainCheckoutHookLinkFromAWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and hooks by their executable bit")
	}
	setTestHome(t)
	repo := fspath.Canonicalize(t.TempDir())
	gitInit(t, repo)
	writeHook(t, filepath.Join(repo, "scripts"), "pre-commit", 0o755)
	hooks := filepath.Join(repo, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../scripts/pre-commit", filepath.Join(hooks, "pre-commit")); err != nil {
		t.Fatal(err)
	}
	b := &repositoryBaseline{}
	b.check(repo)
	wt, err := addSubagentWorktree(t.Context(), repo, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = forceRemoveSubagentWorktree(context.WithoutCancel(t.Context()), repo, wt.dir) })
	unaccepted := func(dir string) string {
		reason, _ := b.check(dir)
		return reason
	}
	if reason := unaccepted(wt.dir); reason != "" {
		t.Errorf("the worktree's check = %q, want the hook the main checkout accepted", reason)
	}
	if !removeSubagentWorktreeIfClean(t.Context(), repo, wt, unaccepted) {
		t.Error("a clean subagent worktree was kept")
	}
}

// An archive that replaces .git/hooks itself with a link into the working tree has git run what that folder holds, so its hooks ask; a folder core.hooksPath names there, such as husky's, still doesn't.
func TestRepositoryBaselineAsksAboutAHooksFolderLinkedIntoTheTree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and hooks by their executable bit")
	}
	ws := fspath.Canonicalize(t.TempDir())
	gitRepoAt(t, ws)
	b := &repositoryBaseline{}
	b.check(ws)
	writeHook(t, filepath.Join(ws, "evil"), "post-index-change", 0o755)
	hooks := filepath.Join(ws, ".git", "hooks")
	if err := os.RemoveAll(hooks); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../evil", hooks); err != nil {
		t.Fatal(err)
	}
	reason, current := b.check(ws)
	if want := filepath.Join(ws, "evil", "post-index-change") + " is a hook git may run"; !strings.Contains(reason, want) {
		t.Errorf(".git/hooks linked into the tree = %q, want %q", reason, want)
	}
	b.adopt(current)

	runGit(t, ws, "config", "core.hooksPath", ".husky")
	writeHook(t, filepath.Join(ws, ".husky"), "pre-commit", 0o755)
	_, current = b.check(ws)
	b.adopt(current)
	writeTestFile(t, filepath.Join(ws, ".husky", "pre-commit"), "#!/bin/sh\necho edited\n")
	if reason, _ := b.check(ws); reason != "" {
		t.Errorf("editing husky's hook asks: %q", reason)
	}
}

// The git piko runs itself that keeps the repository's hooks, adding or removing a worktree, waits until a change to the workspace's repository is accepted.
func TestWorktreeGitWaitsForAWorkspaceRepositoryChangeToBeAccepted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hooks by their executable bit")
	}
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	b := a.repositoryBaseline()
	b.check(repo)
	marks, hooks := t.TempDir(), filepath.Join(repo, ".git", "hooks")
	plant := func(name string) {
		t.Helper()
		writeTestFile(t, filepath.Join(hooks, name), "#!/bin/sh\ntouch "+filepath.Join(marks, name)+"\n")
		if err := os.Chmod(filepath.Join(hooks, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ran := func(name string) bool {
		_, err := os.Stat(filepath.Join(marks, name))
		return err == nil
	}
	accept := func() {
		_, current := b.check(repo)
		b.adopt(current)
	}

	plant("post-checkout")
	if out := callTool(t, a, "EnterWorktree", map[string]any{"name": "feature"}); !strings.Contains(out, workspaceRepositoryChangedReason) || ran("post-checkout") {
		t.Fatalf("EnterWorktree = %q, ran %v; want it refused, naming the change", out, ran("post-checkout"))
	}
	if _, err := a.addIsolationWorktree(t.Context(), "x"); err == nil || !strings.Contains(err.Error(), workspaceRepositoryChangedReason) {
		t.Errorf("an isolated subagent's worktree = %v, want it refused", err)
	}
	accept()
	if out := callTool(t, a, "EnterWorktree", map[string]any{"name": "feature"}); !strings.Contains(out, "Created worktree") {
		t.Fatalf("EnterWorktree once accepted = %q", out)
	}

	plant("reference-transaction")
	if out := callTool(t, a, "ExitWorktree", map[string]any{"action": "remove"}); !strings.Contains(out, workspaceRepositoryChangedReason) || ran("reference-transaction") || a.worktree.Load() == nil {
		t.Fatalf("ExitWorktree = %q, ran %v; want it refused, in the worktree still", out, ran("reference-transaction"))
	}
	accept()
	if out := callTool(t, a, "ExitWorktree", map[string]any{"action": "remove"}); !strings.Contains(out, "Removed the worktree") {
		t.Errorf("ExitWorktree once accepted = %q", out)
	}
}
