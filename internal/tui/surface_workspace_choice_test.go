package tui

import (
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func pickInWorkspace(t *testing.T, agent *stubAgent, current string, sel SessionInfo) (FSModel, tea.Cmd) {
	t.Helper()
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Workspace: current}), 120, 24)
	next, cmd := m.Update(sessionPickedMsg{sel: sel, ok: true})
	return next.(FSModel), cmd
}

func pressFS(t *testing.T, m FSModel, keys ...tea.KeyPressMsg) (FSModel, tea.Cmd) {
	t.Helper()
	var cmd tea.Cmd
	for _, k := range keys {
		var next tea.Model
		next, cmd = m.Update(k)
		m = next.(FSModel)
	}
	return m, cmd
}

func TestResumeInSameWorkspaceDoesNotAsk(t *testing.T) {
	ws := t.TempDir()
	agent := &stubAgent{mode: "accept-edits"}
	m, cmd := pickInWorkspace(t, agent, ws, SessionInfo{Id: "saved-1", Workspace: ws})
	if _, ok := m.host.owner().(*workspaceChoice); ok {
		t.Fatal("a session from this directory asked where to resume")
	}
	completeSessionSwitch(t, m, cmd)
	if agent.resumedSession != "saved-1" || agent.resumedMoved {
		t.Fatalf("resumed %q moved=%v, want saved-1 in its own directory", agent.resumedSession, agent.resumedMoved)
	}
}

func TestResumeFromAnotherWorkspaceAsksAndCanMoveHere(t *testing.T) {
	current, other := t.TempDir(), t.TempDir()
	agent := &stubAgent{mode: "accept-edits", resumeWorkspace: current}
	m, _ := pickInWorkspace(t, agent, current, SessionInfo{Id: "saved-1", Workspace: other})
	choice, ok := m.host.owner().(*workspaceChoice)
	if !ok {
		t.Fatalf("no directory prompt; owner = %T", m.host.owner())
	}
	if choice.cursor != 0 {
		t.Fatal("the prompt should start on the session's own directory")
	}
	m, cmd := pressFS(t, m, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyEnter})
	m = completeSessionSwitch(t, m, cmd)
	if agent.resumedSession != "saved-1" || !agent.resumedMoved {
		t.Fatalf("resumed %q moved=%v, want saved-1 moved here", agent.resumedSession, agent.resumedMoved)
	}
	if m.sessionWorkspace != current || !transcriptHas(m.cur().items, "Now runs in") {
		t.Fatalf("sessionWorkspace = %q, want %q and a notice naming the move", m.sessionWorkspace, current)
	}
}

func TestResumeWithGoneWorkspaceOffersOnlyThisOne(t *testing.T) {
	current := t.TempDir()
	gone := filepath.Join(t.TempDir(), "work")
	agent := &stubAgent{mode: "accept-edits"}
	m, _ := pickInWorkspace(t, agent, current, SessionInfo{Id: "saved-1", Workspace: gone})
	choice, ok := m.host.owner().(*workspaceChoice)
	if !ok {
		t.Fatalf("no directory prompt; owner = %T", m.host.owner())
	}
	if view := strings.Join(strings.Fields(ansi.Strip(choice.view(120, 24))), " "); !strings.Contains(view, "no longer exists") {
		t.Fatalf("the prompt does not say the session's directory is gone: %s", view)
	}
	m, cmd := pressFS(t, m, tea.KeyPressMsg{Code: tea.KeyUp}, tea.KeyPressMsg{Code: tea.KeyEnter})
	completeSessionSwitch(t, m, cmd)
	if !agent.resumedMoved {
		t.Fatal("a session whose directory is gone resumed there")
	}
}

func TestResumePromptEscResumesNothing(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m, _ := pickInWorkspace(t, agent, t.TempDir(), SessionInfo{Id: "saved-1", Workspace: t.TempDir()})
	m, _ = pressFS(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.host.owner() != nil || agent.resumedSession != "" {
		t.Fatalf("esc left owner %T and resumed %q", m.host.owner(), agent.resumedSession)
	}
}

func TestResumeDoesNotAskForRemoteOrLiveSessions(t *testing.T) {
	current, other := t.TempDir(), t.TempDir()
	for name, tc := range map[string]struct {
		remote bool
		sel    SessionInfo
	}{
		"remote daemon": {remote: true, sel: SessionInfo{Id: "saved-1", Workspace: other}},
		"hosted":        {sel: SessionInfo{Id: "saved-1", Workspace: other, Hosted: true}},
		"running":       {sel: SessionInfo{Id: "saved-1", Workspace: other, Status: "running", LiveHost: "laptop"}},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := pickInWorkspace(t, &stubAgent{mode: "accept-edits", remote: tc.remote}, current, tc.sel)
			if _, ok := m.host.owner().(*workspaceChoice); ok {
				t.Fatal("asked where to resume a session that cannot move")
			}
		})
	}
}

func TestResumeAsksForAnUnloadedSessionWhoseCommandStillRuns(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "work")
	m, _ := pickInWorkspace(t, &stubAgent{mode: "accept-edits"}, t.TempDir(), SessionInfo{Id: "saved-1", Workspace: gone, Status: "running"})
	if _, ok := m.host.owner().(*workspaceChoice); !ok {
		t.Fatalf("a session whose directory is gone can't be continued in another; owner = %T", m.host.owner())
	}
}
