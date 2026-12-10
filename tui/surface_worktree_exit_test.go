package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

type worktreeTestAgent struct{ *stubAgent }

func (*worktreeTestAgent) SessionId() string { return "session-1" }

func worktreeExitFS(t *testing.T, check func(context.Context, string, bool) (serverapi.SessionWorktree, bool, error)) FSModel {
	t.Helper()
	return sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &worktreeTestAgent{&stubAgent{mode: "accept-edits"}}, WorktreeExit: check}), 100, 30)
}

var editedFiles = []string{" M file.go"}

func TestWorktreeExitSelection(t *testing.T) {
	wt := serverapi.SessionWorktree{
		Name: "feature", Root: "/repo/feature", Instance: "instance-1", Branch: "worktree-feature",
		FileCount: 1, Files: editedFiles,
		CommitCount: 1, Commits: []string{"a1b2c3d fix: handle expired login"},
	}
	for _, tc := range []struct {
		name string
		keys []tea.KeyPressMsg
		want *WorktreeExitDecision
	}{
		{"keep by default", []tea.KeyPressMsg{{Code: tea.KeyEnter}}, nil},
		{"remove", []tea.KeyPressMsg{{Code: tea.KeyDown}, {Code: tea.KeyEnter}}, &WorktreeExitDecision{Session: "session-1", Root: wt.Root, Instance: wt.Instance, Discard: true}},
		{"navigate back to keep", []tea.KeyPressMsg{{Code: 'j', Text: "j"}, {Code: 'k', Text: "k"}, {Code: tea.KeyEnter}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := worktreeExitFS(t, func(_ context.Context, id string, stopped bool) (serverapi.SessionWorktree, bool, error) {
				if id != "session-1" || stopped {
					t.Errorf("check(%q, %v), want session-1 and no stopped turn", id, stopped)
				}
				return wt, false, nil
			})
			next, cmd := m.Update(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
			m = next.(FSModel)
			s := requireSurface[*worktreeExitSurface](t, m)
			if !s.loading || m.quitting {
				t.Fatal("exit should wait for the worktree check")
			}
			next, _ = m.Update(cmd())
			m = next.(FSModel)
			view := ansi.Strip(requireSurface[*worktreeExitSurface](t, m).view(100, 30))
			for _, text := range []string{wt.Root, "the branch " + wt.Branch, "   M file.go", "a1b2c3d fix: handle expired login", "1 uncommitted file and 1 unpushed commit", "1. Keep worktree", "2. Remove worktree"} {
				if !strings.Contains(view, text) {
					t.Errorf("dialog missing %q:\n%s", text, view)
				}
			}
			var msgs []tea.Msg
			for _, key := range tc.keys {
				m, msgs = choose(t, m, key)
			}
			if !m.quitting || !quits(msgs) {
				t.Fatal("choice did not quit")
			}
			if got := m.ExitWorktree(); (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Errorf("decision = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestWorktreeExitCleanUnnamedChoice(t *testing.T) {
	wt := serverapi.SessionWorktree{Name: "feature", Root: "/repo/feature", Instance: "instance-1"}
	for _, tc := range []struct {
		name string
		keys []tea.KeyPressMsg
		quit bool
		want *WorktreeExitDecision
	}{
		{name: "keep by default", keys: []tea.KeyPressMsg{{Code: tea.KeyEnter}}, quit: true},
		{name: "remove", keys: []tea.KeyPressMsg{{Code: tea.KeyDown}, {Code: tea.KeyEnter}}, quit: true, want: &WorktreeExitDecision{Session: "session-1", Root: wt.Root, Instance: wt.Instance, Discard: true}},
		{name: "cancel", keys: []tea.KeyPressMsg{{Code: tea.KeyEscape}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := worktreeExitFS(t, func(context.Context, string, bool) (serverapi.SessionWorktree, bool, error) {
				return wt, false, nil
			})
			next, cmd := m.requestExit()
			next, cmd = next.(FSModel).Update(cmd())
			m = next.(FSModel)
			if m.quitting || quits(collectCmdMsgs(cmd)) {
				t.Fatal("clean unnamed worktree exited without a choice")
			}
			requireSurface[*worktreeExitSurface](t, m)
			var msgs []tea.Msg
			for _, k := range tc.keys {
				m, msgs = choose(t, m, k)
			}
			if m.quitting != tc.quit || quits(msgs) != tc.quit {
				t.Fatalf("quitting = %v, want %v", m.quitting, tc.quit)
			}
			if got := m.ExitWorktree(); (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Errorf("decision = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestWorktreeExitCheckOutcomes(t *testing.T) {
	wt := serverapi.SessionWorktree{Name: "feature", Root: "/repo/feature", Instance: "instance-1"}
	for _, tc := range []struct {
		name         string
		wt           serverapi.SessionWorktree
		named        bool
		wantDialog   bool
		wantQuit     bool
		wantDecision *WorktreeExitDecision
	}{
		{name: "no worktree or running session", wantQuit: true},
		{name: "unnamed clean worktree", wt: wt, wantDialog: true},
		{name: "named session", wt: wt, named: true, wantDialog: true},
		{name: "hook worktree", wt: serverapi.SessionWorktree{Name: wt.Name, Root: wt.Root, Hook: true}, wantDialog: true},
		{name: "worktree with changes", wt: serverapi.SessionWorktree{Name: wt.Name, Root: wt.Root, FileCount: 1, Files: editedFiles}, wantDialog: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := worktreeExitFS(t, func(context.Context, string, bool) (serverapi.SessionWorktree, bool, error) {
				return tc.wt, tc.named, nil
			})
			next, cmd := m.requestExit()
			next, quit := next.(FSModel).Update(cmd())
			m = next.(FSModel)
			_, dialog := m.host.owner().(*worktreeExitSurface)
			if dialog != tc.wantDialog || m.quitting != tc.wantQuit || quits(collectCmdMsgs(quit)) != tc.wantQuit {
				t.Errorf("dialog %v, quitting %v; want dialog %v, quitting %v", dialog, m.quitting, tc.wantDialog, tc.wantQuit)
			}
			if got := m.ExitWorktree(); (got == nil) != (tc.wantDecision == nil) || got != nil && *got != *tc.wantDecision {
				t.Errorf("decision = %+v, want %+v", got, tc.wantDecision)
			}
		})
	}
}

func TestWorktreeExitCancelAndLateCheck(t *testing.T) {
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEscape}, ctrlC} {
		for _, loaded := range []bool{false, true} {
			m := worktreeExitFS(t, func(context.Context, string, bool) (serverapi.SessionWorktree, bool, error) {
				return serverapi.SessionWorktree{Name: "feature", Root: "/repo/feature", FileCount: 1, Files: editedFiles}, false, nil
			})
			next, cmd := m.requestExit()
			m = next.(FSModel)
			msg := cmd()
			if loaded {
				next, _ = m.Update(msg)
				m = next.(FSModel)
			}
			m, msgs := choose(t, m, key)
			if m.host.owner() != nil || m.quitting || quits(msgs) || m.ExitWorktree() != nil {
				t.Fatalf("key %v, loaded %v: cancel did not stay in the session", key, loaded)
			}
			if !loaded {
				next, cmd = m.Update(msg)
				m = next.(FSModel)
				if m.host.owner() != nil || m.quitting || quits(collectCmdMsgs(cmd)) || m.ExitWorktree() != nil {
					t.Fatal("late check changed a canceled exit")
				}
			}
		}
	}
}

func TestWorktreeExitCheckFailureExitsWithoutRemoving(t *testing.T) {
	checkErr := errors.New("daemon unreachable")
	m := worktreeExitFS(t, func(context.Context, string, bool) (serverapi.SessionWorktree, bool, error) {
		return serverapi.SessionWorktree{}, false, checkErr
	})
	m.exitStoppedTurn, m.exitMovedShell = true, "old command"
	next, cmd := m.requestExit()
	next, quit := next.(FSModel).Update(cmd())
	m = next.(FSModel)
	if m.host.owner() != nil || !m.quitting || !quits(collectCmdMsgs(quit)) || m.ExitWorktree() != nil {
		t.Fatal("failed check did not exit immediately without removing the worktree")
	}
	if !errors.Is(m.ExitWorktreeError(), checkErr) || !m.ExitStoppedTurn() || m.ExitMovedShell() != "old command" {
		t.Fatal("failed check did not preserve the exit details")
	}
}

func TestWorktreeExitCanceledBeforeCheckFailure(t *testing.T) {
	m := worktreeExitFS(t, func(context.Context, string, bool) (serverapi.SessionWorktree, bool, error) {
		return serverapi.SessionWorktree{}, false, errors.New("daemon unreachable")
	})
	next, cmd := m.requestExit()
	m, _ = choose(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyEscape})
	next, quit := m.Update(cmd())
	m = next.(FSModel)
	if m.quitting || quits(collectCmdMsgs(quit)) || m.ExitWorktreeError() != nil {
		t.Fatal("late check failure changed a canceled exit")
	}
}

func TestWorktreeExitCancelResetsStoppedState(t *testing.T) {
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEscape}, ctrlC} {
		var checks []bool
		agent := &worktreeTestAgent{&stubAgent{mode: "accept-edits"}}
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, WorktreeExit: func(_ context.Context, _ string, stopped bool) (serverapi.SessionWorktree, bool, error) {
			checks = append(checks, stopped)
			return serverapi.SessionWorktree{Name: "feature", Root: "/repo/feature", FileCount: 1, Files: editedFiles}, false, nil
		}}), 100, 30)
		m = fsKey(t, beginTurn(t, m, "audit"), ctrlC)
		m, msgs := choose(t, m, tea.KeyPressMsg{Code: '3', Text: "3"})
		for _, msg := range msgs {
			next, _ := m.Update(msg)
			m = next.(FSModel)
		}
		requireSurface[*worktreeExitSurface](t, m)
		m.exitMovedShell = "old command"
		m = fsKey(t, m, key)
		if m.ExitStoppedTurn() || m.ExitMovedShell() != "" {
			t.Fatalf("%v left stale exit state: stopped %v, moved %q", key, m.ExitStoppedTurn(), m.ExitMovedShell())
		}
		next, cmd := m.requestExit()
		_ = next
		cmd()
		if len(checks) != 2 || !checks[0] || checks[1] {
			t.Fatalf("check stopped flags = %v, want [true false]", checks)
		}
	}
}

func TestWorktreeExitSmallTerminalScrollsDetails(t *testing.T) {
	files := append(slices.Repeat([]string{" M changed.go"}, 30), "?? last-change.go")
	s := &worktreeExitSurface{worktree: serverapi.SessionWorktree{Name: "feature", Root: "/repo/feature", Branch: "feature", FileCount: len(files), Files: files}}
	const width, height = 40, 12
	check := func() string {
		t.Helper()
		view := s.view(width, height)
		lines := strings.Split(view, "\n")
		if len(lines) > height {
			t.Errorf("dialog has %d rows, want at most %d:\n%s", len(lines), height, ansi.Strip(view))
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > width {
				t.Errorf("line exceeds %d columns: %q", width, ansi.Strip(line))
			}
		}
		plain := ansi.Strip(view)
		if !strings.Contains(plain, "Keep worktree") || !strings.Contains(plain, "Remove worktree") {
			t.Errorf("choices not visible:\n%s", plain)
		}
		return plain
	}
	first := check()
	for range 40 {
		s.update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	last := check()
	if !strings.Contains(last, "last-change.go") || first == last {
		t.Errorf("page down did not reveal the last change:\n%s", last)
	}
	for range 40 {
		s.update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	}
	if top := check(); top != first {
		t.Errorf("page up did not return to the first page:\n%s", top)
	}
}

func TestWorktreeExitWaitsForCheckBeforeChoosing(t *testing.T) {
	s := &worktreeExitSurface{loading: true}
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyDown}, {Code: tea.KeyEnter}} {
		result, _ := s.update(key)
		if result.close || result.intent != nil || s.cursor != 0 {
			t.Fatalf("loading accepted %v: %+v", key, result)
		}
	}
}

func TestWorktreeExitFromIdleKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys []tea.KeyPressMsg
	}{
		{"ctrl+d", []tea.KeyPressMsg{{Code: 'd', Mod: tea.ModCtrl}}},
		{"double ctrl+c", []tea.KeyPressMsg{ctrlC, ctrlC}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			m := worktreeExitFS(t, func(context.Context, string, bool) (serverapi.SessionWorktree, bool, error) {
				called = true
				return serverapi.SessionWorktree{}, false, nil
			})
			var cmd tea.Cmd
			for _, key := range tc.keys {
				next, nextCmd := m.Update(key)
				m, cmd = next.(FSModel), nextCmd
			}
			msgs := collectCmdMsgs(cmd)
			if !called || m.quitting || quits(msgs) {
				t.Fatal("idle exit did not wait for the worktree check")
			}
			requireSurface[*worktreeExitSurface](t, m)
		})
	}
}

func TestWorktreeExitLeavesRunningTurnAlone(t *testing.T) {
	called := false
	agent := &worktreeTestAgent{&stubAgent{mode: "accept-edits"}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, WorktreeExit: func(context.Context, string, bool) (serverapi.SessionWorktree, bool, error) {
		called = true
		return serverapi.SessionWorktree{}, false, nil
	}}), 100, 30)
	m = fsKey(t, beginTurn(t, m, "audit"), ctrlC)
	m, msgs := choose(t, m, tea.KeyPressMsg{Code: '2', Text: "2"})
	if called || !m.quitting || !quits(msgs) || agent.turnCtxs[0].Err() != nil || m.ExitWorktree() != nil {
		t.Fatal("background exit should leave the turn and worktree alone")
	}
}

func TestWorktreeExitAfterStoppingTurn(t *testing.T) {
	var checked, stopped bool
	agent := &worktreeTestAgent{&stubAgent{mode: "accept-edits"}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, WorktreeExit: func(_ context.Context, id string, wasStopped bool) (serverapi.SessionWorktree, bool, error) {
		checked, stopped = id == "session-1", wasStopped
		return serverapi.SessionWorktree{Name: "feature", Root: "/repo/feature", FileCount: 1, Files: editedFiles}, false, nil
	}}), 100, 30)
	m = fsKey(t, beginTurn(t, m, "audit"), ctrlC)
	m, msgs := choose(t, m, tea.KeyPressMsg{Code: '3', Text: "3"})
	if agent.turnCtxs[0].Err() == nil || !m.ExitStoppedTurn() || m.quitting || !checked || !stopped {
		t.Fatalf("stopped %v, exit stopped %v, quitting %v, checked %v, check stopped %v", agent.turnCtxs[0].Err() != nil, m.ExitStoppedTurn(), m.quitting, checked, stopped)
	}
	for _, msg := range msgs {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	requireSurface[*worktreeExitSurface](t, m)
}

func loadedWorktreeExit(t *testing.T, wt serverapi.SessionWorktree) (FSModel, tea.Cmd) {
	t.Helper()
	m := worktreeExitFS(t, func(context.Context, string, bool) (serverapi.SessionWorktree, bool, error) { return wt, false, nil })
	next, cmd := m.requestExit()
	next, cmd = next.(FSModel).Update(cmd())
	return next.(FSModel), cmd
}

func TestWorktreeExitNumberKeysChoose(t *testing.T) {
	wt := serverapi.SessionWorktree{Name: "feature", Root: "/repo/feature", Instance: "instance-1", FileCount: 1, Files: editedFiles}
	for _, tc := range []struct {
		key  string
		want *WorktreeExitDecision
	}{
		{"1", nil},
		{"2", &WorktreeExitDecision{Session: "session-1", Root: wt.Root, Instance: wt.Instance, Discard: true}},
	} {
		loaded, _ := loadedWorktreeExit(t, wt)
		m, msgs := choose(t, loaded, tea.KeyPressMsg{Code: rune(tc.key[0]), Text: tc.key})
		if got := m.ExitWorktree(); !quits(msgs) || (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s: quits %v, decision %+v; want %+v", tc.key, quits(msgs), got, tc.want)
		}
	}
}

func TestWorktreeExitKeepsASharedWorktreeWithoutAsking(t *testing.T) {
	m, quit := loadedWorktreeExit(t, serverapi.SessionWorktree{Name: "fix-login", Root: "/repo/fix-login", Shared: true, FileCount: 1, Files: editedFiles})
	if m.host.owner() != nil || !m.quitting || !quits(collectCmdMsgs(quit)) {
		t.Fatal("a shared worktree asked instead of leaving")
	}
	if m.ExitWorktree() != nil || m.ExitWorktreeShared() != "/repo/fix-login" {
		t.Fatalf("decision %+v, kept %q; want no removal and the kept worktree named", m.ExitWorktree(), m.ExitWorktreeShared())
	}
}

func TestWorktreeExitSummarySaysWhatRemovingLoses(t *testing.T) {
	for _, tc := range []struct {
		name string
		wt   serverapi.SessionWorktree
		want string
	}{
		{"clean", serverapi.SessionWorktree{}, "This session works in a worktree. Keep it if you'll work there again, or remove it to tidy up."},
		{"one file", serverapi.SessionWorktree{FileCount: 1, Files: editedFiles}, "You have 1 uncommitted file. It will be lost if you remove the worktree."},
		{"commits", serverapi.SessionWorktree{CommitCount: 3, Commits: []string{"a1b2c3d fix"}}, "You have 3 unpushed commits. They will be lost if you remove the worktree."},
		{"both", serverapi.SessionWorktree{FileCount: 2, CommitCount: 1}, "You have 2 uncommitted files and 1 unpushed commit. All will be lost if you remove the worktree."},
		{"hook", serverapi.SessionWorktree{Hook: true}, "A WorktreeCreate hook made this worktree, so pw code can't tell everything removing it deletes."},
		{"unchecked", serverapi.SessionWorktree{Unchecked: true}, "git couldn't check the worktree for work, so removing it may delete changes."},
	} {
		if got := worktreeExitSummary(tc.wt); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestWorktreeExitShowsGitNamesOnOneRowWithoutEscapes(t *testing.T) {
	s := &worktreeExitSurface{worktree: serverapi.SessionWorktree{
		Name: "feature", Root: "/repo/feature",
		FileCount: 1, Files: []string{"?? evil\x1b[2Jname\nnext"},
		CommitCount: 1, Commits: []string{"a1b2c3d subject\x1b]0;title\x07end"},
	}}
	view := s.view(100, 30)
	if strings.Contains(view, "\x1b[2J") || strings.Contains(view, "\x1b]0;") {
		t.Fatalf("a git name's escape reached the terminal: %q", view)
	}
	plain := ansi.Strip(view)
	for _, row := range []string{"?? evil[2Jname next", "a1b2c3d subject]0;titleend"} {
		if !strings.Contains(plain, row) {
			t.Errorf("view lacks the one-row %q:\n%s", row, plain)
		}
	}
}
