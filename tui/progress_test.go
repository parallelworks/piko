package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

// The working indicator is the terminal's own progress bar, so the view has to
// ask for it while anything runs and clear it the moment nothing does. Leaving
// it set would strand a bar across the window after the turn ends.
func TestProgressBarTracksBusy(t *testing.T) {
	m := goldenFS(t)
	if got := m.View().ProgressBar; got == nil || got.State != tea.ProgressBarNone {
		t.Errorf("idle progress bar = %v, want None", got)
	}

	m.cur().events = make(chan any, 1)
	if got := m.View().ProgressBar; got == nil || got.State != tea.ProgressBarIndeterminate {
		t.Errorf("running-turn progress bar = %v, want Indeterminate", got)
	}

	m.cur().events = nil
	m.state = stateShellExec
	if got := m.View().ProgressBar; got == nil || got.State != tea.ProgressBarIndeterminate {
		t.Errorf("shell-command progress bar = %v, want Indeterminate", got)
	}

	m.state = stateReady
	if got := m.View().ProgressBar; got == nil || got.State != tea.ProgressBarNone {
		t.Errorf("finished progress bar = %v, want None", got)
	}
}
