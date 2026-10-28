package tui

import (
	tea "charm.land/bubbletea/v2"
)

type runningTaskChoice int

const (
	cancelTask runningTaskChoice = iota
	runInBackground
	stopAndExit
)

type runningTaskMsg struct{ choice runningTaskChoice }

// runningTaskSurface is what ctrl+c opens while a turn runs: stop it, leave it running, or stop it and leave.
type runningTaskSurface struct{ choiceSurface }

// newRunningTaskSurface offers to leave the task running only when leaving loses nothing this process holds.
func newRunningTaskSurface(canLeave bool) *runningTaskSurface {
	options := []choiceOption{{"Cancel task", "Stop the current task and stay in pw code", runningTaskMsg{cancelTask}}}
	if canLeave {
		options = append(options, choiceOption{"Run in background", "Exit pw code and leave the task running", runningTaskMsg{runInBackground}})
	}
	options = append(options, choiceOption{"Exit", "Stop the current task and exit pw code", runningTaskMsg{stopAndExit}})
	return &runningTaskSurface{title: "Task is still running", prompt: "Choose what happens to the current task.", options: options}
}

func (*runningTaskSurface) id() string { return "running-task" }

// interrupt closes the prompt, so a second ctrl+c takes the first back.
func (*runningTaskSurface) interrupt() (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true}, nil
}
