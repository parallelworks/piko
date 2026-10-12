package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
)

type runningTaskChoice int

const (
	cancelTask runningTaskChoice = iota
	runInBackground
	stopAndExit
)

type runningTaskMsg struct{ choice runningTaskChoice }

type runningTaskOption struct {
	label, description string
	choice             runningTaskChoice
}

// runningTaskSurface is what ctrl+c opens while a turn runs: stop it, leave it running, or stop it and leave.
type runningTaskSurface struct {
	options []runningTaskOption
	cursor  int
}

// newRunningTaskSurface offers to leave the task running only when leaving loses nothing this process holds.
func newRunningTaskSurface(canLeave bool) *runningTaskSurface {
	options := []runningTaskOption{{"Cancel task", "Stop the current task and stay in pw code", cancelTask}}
	if canLeave {
		options = append(options, runningTaskOption{"Run in background", "Exit pw code and leave the task running", runInBackground})
	}
	options = append(options, runningTaskOption{"Exit", "Stop the current task and exit pw code", stopAndExit})
	return &runningTaskSurface{options: options}
}

func (*runningTaskSurface) id() string { return "running-task" }

// interrupt closes the prompt, so a second ctrl+c takes the first back.
func (*runningTaskSurface) interrupt() (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true}, nil
}

func (r *runningTaskSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return surfaceResult{}, nil
	}
	switch {
	case key.Matches(keyMsg, pickerKeys.dismiss):
		return surfaceResult{close: true}, nil
	case key.Matches(keyMsg, pickerKeys.up):
		r.cursor = max(r.cursor-1, 0)
	case key.Matches(keyMsg, pickerKeys.down):
		r.cursor = min(r.cursor+1, len(r.options)-1)
	case key.Matches(keyMsg, pickerKeys.confirm):
		return r.choose(r.cursor)
	case key.Matches(keyMsg, runningTaskKeys.pick):
		if i := int(keyMsg.String()[0] - '1'); i < len(r.options) {
			return r.choose(i)
		}
	}
	return surfaceResult{}, nil
}

func (r *runningTaskSurface) choose(i int) (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true, intent: runningTaskMsg{choice: r.options[i].choice}}, nil
}

func (r *runningTaskSurface) view(width, _ int) string {
	labelWidth := 0
	for _, o := range r.options {
		labelWidth = max(labelWidth, lipgloss.Width(o.label))
	}
	var b strings.Builder
	b.WriteString(panelRule(width) + "\n")
	b.WriteString(boldStyle.Render("Task is still running") + "\n")
	b.WriteString(dimStyle.Render("Choose what happens to the current task.") + "\n\n")
	for i, o := range r.options {
		marker, style := "  ", lipgloss.NewStyle()
		if i == r.cursor {
			marker, style = pickerPointer, lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true)
		}
		label := fmt.Sprintf("%d. %-*s", i+1, labelWidth, o.label)
		description := textutil.Clip(o.description, max(width-lipgloss.Width(marker+label)-2, 10))
		b.WriteString(marker + style.Render(label) + "  " + dimStyle.Render(description) + "\n")
	}
	b.WriteString("\n" + dimStyle.Render("↑/↓ choose · enter select · esc back"))
	return b.String()
}
