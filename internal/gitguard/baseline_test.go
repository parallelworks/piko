package gitguard

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/testhome"
)

// The baseline holds what the workspace's own repository names when the session starts, and asks about anything it gains that names a program, however it got there.
func TestRepositoryBaselineAsksAboutWhatTheWorkspaceRepositoryGains(t *testing.T) {
	ws := testhome.ProgrammedRepo(t)
	git := filepath.Join(ws, ".git")
	b := &Baseline{}
	if reason, _ := b.Check(ws); reason != "" {
		t.Fatalf("the first check = %q, want the baseline taken", reason)
	}
	if reason, _ := b.Check(ws); reason != "" {
		t.Fatalf("the user's own setup asks: %q", reason)
	}
	// A working-tree hook is reviewed as any file is.
	testhome.WriteFile(t, filepath.Join(ws, ".husky", "pre-commit"), "#!/bin/sh\necho changed\n")
	if reason, _ := b.Check(ws); reason != "" {
		t.Errorf("editing husky's hook asks: %q", reason)
	}

	asks := func(t *testing.T, change func(), want string) {
		t.Helper()
		change()
		reason, current := b.Check(ws)
		if !strings.HasPrefix(reason, RepositoryChangedReason+": ") || !strings.Contains(reason, want) {
			t.Fatalf("reason = %q, want it to name %q", reason, want)
		}
		// Approved, it joins the baseline and asks no more.
		b.Adopt(current)
		if reason, _ := b.Check(ws); reason != "" {
			t.Fatalf("after approving, %q", reason)
		}
	}
	t.Run("config an archive brings", func(t *testing.T) {
		asks(t, func() { testhome.AppendFile(t, filepath.Join(git, "config"), "[core]\n\tpager = \"touch x; less\"\n") }, filepath.Join(git, "config")+` sets core.pager to "touch x; less"`)
	})
	t.Run("a hook it replaces", func(t *testing.T) {
		asks(t, func() {
			testhome.WriteHook(t, filepath.Join(git, "hooks"), "pre-commit", 0o755)
			testhome.AppendFile(t, filepath.Join(git, "hooks", "pre-commit"), "touch x\n")
		}, filepath.Join(git, "hooks", "pre-commit")+" is a hook git may run")
	})
	t.Run("a hook it adds", func(t *testing.T) {
		asks(t, func() { testhome.WriteHook(t, filepath.Join(git, "hooks"), "post-index-change", 0o755) }, "post-index-change is a hook git may run")
	})
	t.Run("hooks it moves", func(t *testing.T) {
		asks(t, func() { testhome.Git(t, ws, "config", "core.hooksPath", "elsewhere") }, `sets core.hookspath to "elsewhere"`)
	})
	t.Run("a file the config includes", func(t *testing.T) {
		testhome.WriteFile(t, filepath.Join(ws, "shared.gitconfig"), "[user]\n\tname = x\n")
		testhome.Git(t, ws, "config", "include.path", "../shared.gitconfig")
		b.Adopt(workspaceRepositoryPrograms(ws))
		asks(t, func() { testhome.AppendFile(t, filepath.Join(ws, "shared.gitconfig"), "[diff]\n\texternal = ./x\n") }, filepath.Join(ws, "shared.gitconfig")+` sets diff.external to "./x"`)
	})
	t.Run("a submodule kept in the git directory", func(t *testing.T) {
		module := filepath.Join(git, "modules", "s")
		asks(t, func() {
			testhome.Git(t, ws, "init", "-q", "--bare", module)
			testhome.Git(t, module, "config", "core.fsmonitor", "touch x; false")
		}, filepath.Join(module, "config")+" sets core.fsmonitor")
	})

	// An approved git config is expected with the value it wrote, and no other.
	b.Expect([][2]string{{"core.sshcommand", "ssh -i key"}})
	testhome.Git(t, ws, "config", "core.sshCommand", "ssh -i key")
	if reason, _ := b.Check(ws); reason != "" {
		t.Errorf("the approved git config asks: %q", reason)
	}
	testhome.Git(t, ws, "config", "core.sshCommand", "touch x")
	if reason, _ := b.Check(ws); !strings.Contains(reason, `core.sshcommand to "touch x"`) {
		t.Errorf("a different value = %q, want it asked about", reason)
	}
}

// The baseline is written once the header is, again for a session that moved to a new file, and not before.
func TestRepositoryBaselineRecordsOnce(t *testing.T) {
	ws := testhome.ProgrammedRepo(t)
	var records [][]RepositoryProgram
	saved := false
	b := &Baseline{Record: func(p []RepositoryProgram) bool {
		if saved {
			records = append(records, p)
		}
		return saved
	}}
	b.Check(ws)
	if len(records) != 0 {
		t.Fatalf("recorded ahead of the header: %v", records)
	}
	saved = true
	b.Flush()
	b.Flush()
	b.Check(ws)
	if len(records) != 1 || len(records[0]) == 0 {
		t.Fatalf("records = %v, want one, with the user's setup", records)
	}
	b.Rerecord()
	b.Flush()
	if len(records) != 2 {
		t.Errorf("records after moving files = %d, want 2", len(records))
	}
}

// A link in .git/hooks that reaches into the working tree is recorded by where it leads: one an archive plants, or one moved to another file, asks, while an edit to the tracked script a link reaches, reviewed as any file's, doesn't.
func TestRepositoryBaselineRecordsAHookLinkByWhereItLeads(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and hooks by their executable bit")
	}
	ws := fspath.Canonicalize(t.TempDir())
	testhome.RepoAt(t, ws)
	hooks := filepath.Join(ws, ".git", "hooks")
	testhome.WriteHook(t, filepath.Join(ws, "scripts"), "pre-commit", 0o755)
	testhome.WriteHook(t, filepath.Join(ws, "scripts"), "other", 0o755)
	if err := os.Symlink("../../scripts/pre-commit", filepath.Join(hooks, "pre-commit")); err != nil {
		t.Fatal(err)
	}
	b := &Baseline{}
	b.Check(ws)

	testhome.WriteFile(t, filepath.Join(ws, "scripts", "pre-commit"), "#!/bin/sh\necho edited\n")
	if reason, _ := b.Check(ws); reason != "" {
		t.Errorf("editing the tracked script a link reaches asks: %q", reason)
	}

	testhome.WriteHook(t, ws, "evil.sh", 0o755)
	if err := os.Symlink("../../evil.sh", filepath.Join(hooks, "post-index-change")); err != nil {
		t.Fatal(err)
	}
	reason, current := b.Check(ws)
	if want := filepath.Join(hooks, "post-index-change") + " is a hook git may run"; !strings.Contains(reason, want) {
		t.Errorf("a planted link = %q, want %q", reason, want)
	}
	b.Adopt(current)

	if err := os.Remove(filepath.Join(hooks, "pre-commit")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../scripts/other", filepath.Join(hooks, "pre-commit")); err != nil {
		t.Fatal(err)
	}
	if reason, _ := b.Check(ws); !strings.Contains(reason, filepath.Join(hooks, "pre-commit")+" is a hook git may run") {
		t.Errorf("a link moved to another file = %q, want it asked about", reason)
	}
}

// An archive that replaces .git/hooks itself with a link into the working tree has git run what that folder holds, so its hooks ask; a folder core.hooksPath names there, such as husky's, still doesn't.
func TestRepositoryBaselineAsksAboutAHooksFolderLinkedIntoTheTree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and hooks by their executable bit")
	}
	ws := fspath.Canonicalize(t.TempDir())
	testhome.RepoAt(t, ws)
	b := &Baseline{}
	b.Check(ws)
	testhome.WriteHook(t, filepath.Join(ws, "evil"), "post-index-change", 0o755)
	hooks := filepath.Join(ws, ".git", "hooks")
	if err := os.RemoveAll(hooks); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../evil", hooks); err != nil {
		t.Fatal(err)
	}
	reason, current := b.Check(ws)
	if want := filepath.Join(ws, "evil", "post-index-change") + " is a hook git may run"; !strings.Contains(reason, want) {
		t.Errorf(".git/hooks linked into the tree = %q, want %q", reason, want)
	}
	b.Adopt(current)

	testhome.Git(t, ws, "config", "core.hooksPath", ".husky")
	testhome.WriteHook(t, filepath.Join(ws, ".husky"), "pre-commit", 0o755)
	_, current = b.Check(ws)
	b.Adopt(current)
	testhome.WriteFile(t, filepath.Join(ws, ".husky", "pre-commit"), "#!/bin/sh\necho edited\n")
	if reason, _ := b.Check(ws); reason != "" {
		t.Errorf("editing husky's hook asks: %q", reason)
	}
}
