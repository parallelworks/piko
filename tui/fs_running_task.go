package tui

import (
	"errors"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// stoppedForExitMsg follows the goal's pause when the user stops the turn on the way out.
type stoppedForExitMsg struct {
	from        *spinnerSurface
	main        bool
	pauseFailed tea.Msg
}

// askAboutRunningTask is ctrl+c during the viewed window's turn or `!` command; a draft clears first, as at an idle prompt.
func (m FSModel) askAboutRunningTask() (tea.Model, tea.Cmd) {
	if m.host.owner() == nil && strings.TrimSpace(m.composer.value()) != "" {
		m.composer.clearDraft()
		return m, nil
	}
	m.openSurface(newRunningTaskSurface(!m.leavingLosesWork()))
	return m, nil
}

func (m FSModel) answerRunningTask(choice runningTaskChoice) (tea.Model, tea.Cmd) {
	switch {
	case choice == runInBackground:
		return m.leaveRunning()
	case choice == stopAndExit:
		return m.stopTurnAndExit()
	case m.cur().phase() == phaseTurn:
		return m.interruptTurn()
	case m.cur().phase() == phaseShell:
		return m.interruptShell()
	}
	return m.applySurfaceResult(surfaceResult{}, nil)
}

// leaveRunning exits once a `!`, which would end with the window, has moved to the background shells.
func (m FSModel) leaveRunning() (tea.Model, tea.Cmd) {
	if i := slices.IndexFunc(m.sessions, func(s *agentSession) bool { return s.phase() == phaseShell }); i >= 0 {
		moved, err := m.agent.DetachShellCommand(m.ctx)
		if err == nil && !moved {
			// Only a running command can move; one waiting behind a turn would be lost on the way out.
			err = errors.New("it is still waiting for the turn ahead of it")
		}
		if err != nil {
			m.addNotice("Could not move the command to the background: "+err.Error(), errorStyle)
			m.rebuild()
			return m, nil
		}
		m.sessions[i].shell.leaving = true
		return m, nil
	}
	m.quitting = true
	return m, tea.Quit
}

// stopTurnAndExit pauses the goal before leaving and sends nothing queued, either of which would run unattended.
func (m FSModel) stopTurnAndExit() (tea.Model, tea.Cmd) {
	pausing := m.pausesGoal()
	// A `!` ends with the window; stopped now, one that finishes in the moment before gets no reply.
	for _, s := range m.sessions {
		s.endShell()
	}
	// The turn can end while the prompt is up, leaving only the goal to pause.
	stopped := m.cur().phase() == phaseTurn
	main := stopped && m.activeID() == rootSessionID && m.cur().command == nil
	if stopped {
		m.stopTurn(pausing)
	}
	if !pausing {
		m.quitting = true
		m.exitStoppedTurn = main
		return m, tea.Quit
	}
	// The spinner holds the footer until the pause lands, so nothing queued starts a turn meanwhile.
	s := newSpinnerSurface("Pausing the goal...")
	m.openSurface(s)
	pause := m.pauseGoalCmd(true)
	return m, s.start(func() tea.Msg {
		return stoppedForExitMsg{from: s, main: main, pauseFailed: pause()}
	})
}

// leavingLosesWork reports a compaction, queued message, prompt waiting on an allocation, or `!` waiting behind another, which live in this process.
func (m FSModel) leavingLosesWork() bool {
	shells := 0
	for _, s := range m.sessions {
		if s.phase() == phaseShell {
			shells++
		}
	}
	return m.pendingPrompt.text != "" || shells > 1 || slices.ContainsFunc(m.sessions, func(s *agentSession) bool {
		return s.compaction != nil || len(s.queued) > 0
	})
}
