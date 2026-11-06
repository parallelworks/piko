package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestGoldenWorktreeExit(t *testing.T) {
	m := goldenFS(t)
	m.openSurface(&worktreeExitSurface{worktree: serverapi.SessionWorktree{
		Root: "/repo/.agents/worktrees/fix-login", Name: "fix-login", Branch: "worktree-fix-login",
		Changes: "Uncommitted files:\n M login.go\n1 commit since abc123:\n42cdef fix: handle expired login",
	}})
	snapshot(t, m)
}

func TestGoldenWorktreeExitRemoveSelected(t *testing.T) {
	m := goldenFS(t)
	m.openSurface(&worktreeExitSurface{worktree: serverapi.SessionWorktree{
		Root: "/repo/.agents/worktrees/fix-login", Name: "fix-login", Branch: "worktree-fix-login",
		Changes: "Uncommitted files:\n M login.go",
	}})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	snapshot(t, m)
}

func narrowWorktreeExit(t *testing.T) FSModel {
	t.Helper()
	m := sizedFS(t, goldenFS(t), 40, 12)
	m.openSurface(&worktreeExitSurface{worktree: serverapi.SessionWorktree{
		Root: "/repo/.agents/worktrees/fix-login", Name: "fix-login", Branch: "worktree-fix-login",
		Changes: strings.Repeat(" M changed-file.go\n", 20) + " M final-file.go",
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
