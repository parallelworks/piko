package tui

import (
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestGoldenWorktreeExit(t *testing.T) {
	m := goldenFS(t)
	m.openSurface(&worktreeExitSurface{worktree: serverapi.SessionWorktree{
		Root: "/repo/.agents/worktrees/fix-login", Name: "fix-login", Branch: "worktree-fix-login",
		FileCount: 2, Files: []string{" M login.go", "?? notes.txt"},
		CommitCount: 1, Commits: []string{"a1b2c3d fix: handle expired login"},
	}})
	snapshot(t, m)
}

func TestGoldenWorktreeExitRemoveSelected(t *testing.T) {
	m := goldenFS(t)
	m.openSurface(&worktreeExitSurface{worktree: serverapi.SessionWorktree{
		Root: "/repo/.agents/worktrees/fix-login", Name: "fix-login", Branch: "worktree-fix-login",
		FileCount: 1, Files: []string{" M login.go"},
	}})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	snapshot(t, m)
}

func narrowWorktreeExit(t *testing.T) FSModel {
	t.Helper()
	m := sizedFS(t, goldenFS(t), 40, 12)
	files := append(slices.Repeat([]string{" M changed-file.go"}, 19), " M final-file.go")
	m.openSurface(&worktreeExitSurface{worktree: serverapi.SessionWorktree{
		Root: "/repo/.agents/worktrees/fix-login", Name: "fix-login", Branch: "worktree-fix-login",
		FileCount: 26, Files: files,
	}})
	return m
}

func TestGoldenWorktreeExitNarrow(t *testing.T) {
	snapshot(t, narrowWorktreeExit(t))
}

func TestGoldenWorktreeExitNarrowScrolled(t *testing.T) {
	m := narrowWorktreeExit(t)
	m.View()
	for range 10 {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	snapshot(t, m)
}
