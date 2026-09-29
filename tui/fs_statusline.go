package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// activityView is the animated "it's working" line, shown for a turn or for a
// viewed child's delegated task. A running hook dispatch names itself here, so
// a slow hook is distinguishable from a slow model.
func (m FSModel) activityView() string {
	s := m.cur()
	in, out := m.agent.UsageTokens()
	word := s.turnWord
	if m.hookStatus != "" {
		word = m.hookStatus
	}
	if s.id == rootSessionID && m.sessions[0].agent.GoalStatus().Checking {
		word = "Checking the goal"
	}
	return renderActivity(m.spinner.View(), m.reduceMotion, s.activityStart(), word, in, out, len(s.queued))
}

// shellActivityView is the "running a ! shell command" line.
func (m FSModel) shellActivityView() string {
	return renderShellActivity(m.spinner.View(), m.cur().turnStart, m.shellCommand)
}

func (m FSModel) permissionLine() string {
	perm := m.agent.PermissionModeString()
	var indicator string
	var style lipgloss.Style
	switch perm {
	case "read-only":
		indicator = "⏵ read-only"
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("4"))
	case "accept-edits":
		indicator = "⏵⏵ accept edits on"
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	case "bypass-permissions":
		indicator = "⏵⏵⏵ bypass permissions"
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	case "plan":
		indicator = "⏸ plan mode"
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	default:
		indicator = perm
		style = dimStyle
	}
	line := "  " + style.Render(indicator) + dimStyle.Render(" (shift+tab to cycle)")
	if m.agent.RemoteControl() {
		line += dimStyle.Render("  ·  remote control on")
	}
	if m.copyNote != "" {
		line += dimStyle.Render("  ·  " + m.copyNote)
	}
	return line
}

// workingHint is the status-line hint while the viewed session works. The
// interrupt key differs by state: a turn takes ctrl+c, a child's delegated
// task takes esc.
func (m FSModel) workingHint(stopKey string) string {
	if n := len(m.cur().queued); n > 0 {
		return fmt.Sprintf("%s: stop · %d queued · ↑: edit", stopKey, n)
	}
	return stopKey + ": stop · enter: queue a message"
}

func (m FSModel) statusLine() string {
	model := m.agent.Model()
	allocation := m.agent.Allocation()
	usage := m.agent.UsageStatusLine()

	rightParts := []string{}
	if usage != "0 tokens" {
		rightParts = append(rightParts, usage)
	}
	if allocation != "" {
		rightParts = append(rightParts, "alloc: "+allocation)
	}
	switch {
	case m.agent.ToolsEffectivelyDisabled():
		rightParts = append(rightParts, "no tools")
	case m.agent.ToolCallingMode() == "none":
		rightParts = append(rightParts, "tools unavailable")
	case m.agent.ToolCallingMode() == "emulated":
		rightParts = append(rightParts, "emulated tools")
	}
	if m.verbose {
		rightParts = append(rightParts, "verbose")
	}
	// The row above the composer carries this wherever a composer is drawn; the
	// status line keeps it for the states that draw none, so a standing goal is
	// never invisible while a loop waits on the tool call you are approving.
	if !m.composerActive() {
		if goal, _ := m.goalIndicator(); goal != "" {
			rightParts = append(rightParts, goal)
		}
	}
	if effort, active := m.agent.EffectiveEffort(); effort != "" {
		if active {
			rightParts = append(rightParts, "effort: "+effort)
		} else {
			rightParts = append(rightParts, "effort: "+effort+" (dropped)")
		}
	}
	if model != "" {
		rightParts = append(rightParts, model)
	}
	right := strings.Join(rightParts, "  ")

	left := m.statusHint()

	// One row only: effortWashedStatusLine repaints this rune by rune, so a wrap would skew the curtain.
	gap := m.lineW() - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 2 {
		left = ""
		right = truncateLine(right, m.lineW())
		gap = m.lineW() - lipgloss.Width(right)
	}
	return statusBarStyle.Render(left + strings.Repeat(" ", gap) + right)
}

// statusHint is the status line's left side: the key hint for what the footer shows.
func (m FSModel) statusHint() string {
	// A surface renders its own key hint; only an armed exit needs saying here.
	if m.host.owner() != nil {
		if m.exitArmed {
			return exitArmedHint
		}
		return ""
	}
	switch m.state {
	case stateReady:
		empty := strings.TrimSpace(m.textarea.Value()) == ""
		switch {
		case m.exitArmed:
			return exitArmedHint
		// ctrl+c arms the exit in this state, and a draft gives esc to the
		// two-press clear, so only an empty composer's esc reaches the child.
		case m.viewedChildWorking() && empty:
			return m.workingHint("esc")
		case empty:
			return shortcutHint
		}
	case stateStreaming, stateToolExec:
		return m.workingHint("ctrl+c")
	case stateShellExec:
		return "esc: interrupt"
	case stateModelSelect, stateAllocationSelect, stateSessionSelect, stateSettings, stateEffortSelect:
		return "" // these menus render their key hint under the panel, not here
	case stateLoadingAllocations:
		return "fetching allocations..."
	case stateLoadingModels:
		return "fetching models..."
	case stateLoadingSkills:
		return "updating skills..."
	case stateSwitchingSession:
		return "switching session..."
	case stateAskUser:
		switch {
		case m.askFeedback:
			return "enter: submit · esc: deny without feedback"
		case m.askOther && len(m.askOptions) > 0:
			return "enter: submit · esc: back"
		case m.askOther:
			return "enter: submit · esc: interrupt"
		case m.askMultiSelect:
			return "↑/↓ move · space toggle · enter confirm · esc interrupt"
		default:
			return "↑/↓ move · enter select · esc interrupt"
		}
	case stateConfirm:
		return "" // the key hint renders under the prompt, not in the status line
	}
	return ""
}
