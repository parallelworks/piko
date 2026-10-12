package tui

import (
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

// askAboutRunningTurn is ctrl+c during the viewed window's turn; a draft clears first, as at an idle prompt.
func (m FSModel) askAboutRunningTurn() (tea.Model, tea.Cmd) {
	if m.host.owner() == nil && strings.TrimSpace(m.composer.textarea.Value()) != "" {
		m.composer.clearDraft()
		return m, nil
	}
	m.openSurface(newRunningTaskSurface(!m.leavingLosesWork()))
	return m, nil
}

func (m FSModel) answerRunningTask(choice runningTaskChoice) (tea.Model, tea.Cmd) {
	switch {
	case choice == runInBackground:
		m.quitting = true
		return m, tea.Quit
	case choice == stopAndExit:
		return m.stopTurnAndExit()
	case m.cur().phase() == phaseTurn:
		return m.interruptTurn()
	}
	return m.applySurfaceResult(surfaceResult{}, nil)
}

// stopTurnAndExit pauses the goal before leaving and sends nothing queued, either of which would run unattended.
func (m FSModel) stopTurnAndExit() (tea.Model, tea.Cmd) {
	pausing := m.pausesGoal()
	// The turn can end while the prompt is up, leaving only the goal to pause.
	stopped := m.cur().phase() == phaseTurn
	main := stopped && m.activeID() == rootSessionID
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

// leavingLosesWork reports a `!` command, compaction, queued message or prompt waiting on an allocation, which live in this process.
func (m FSModel) leavingLosesWork() bool {
	return m.pendingPrompt.text != "" || slices.ContainsFunc(m.sessions, func(s *agentSession) bool {
		return s.phase() == phaseShell || s.compaction != nil || len(s.queued) > 0
	})
}
