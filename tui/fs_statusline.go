package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// activityView names a running hook, so a slow hook is distinguishable from a slow model.
func (m FSModel) activityView() string {
	s := m.cur()
	in, out := m.agent.UsageTokens()
	word := s.turnWord
	if m.hookStatus != "" {
		word = m.hookStatus
	}
	if n := len(s.reviewing); n > 0 {
		word = reviewingWord(n)
	}
	if s.id == rootSessionID && m.sessions[0].agent.GoalStatus().Checking {
		word = "Checking the goal"
	}
	// Under a surface ctrl+c reaches the turn unless the surface takes it; a typeahead or a child's delegated task shows no key.
	interruptKey := "esc"
	if m.overlayOpen() {
		interruptKey = ""
		owner := m.host.owner()
		if _, takesCtrlC := owner.(interrupter); owner != nil && !takesCtrlC && m.cur().phase() == phaseTurn {
			interruptKey = "ctrl+c"
		}
	}
	return renderActivity(m.spinner.View(), m.reduceMotion, s.activityStart(), word, in, out, s.pendingCount(), interruptKey)
}

func (m FSModel) shellActivityView() string {
	run := m.cur().shell
	return renderShellActivity(m.spinner.View(), run.start, run.command)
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
	case "auto":
		indicator = "⏵⏵ auto mode on"
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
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
	mode := "  " + style.Render(indicator)
	cycle := dimStyle.Render(" (shift+tab to cycle)")
	var extras string
	if pill := m.shellsPill(); pill != "" {
		extras = dimStyle.Render("  ·  ") + pill
	}
	if m.copyNote != "" {
		extras += dimStyle.Render("  ·  " + m.copyNote)
	}
	// The key hint rides on the right; narrowing drops the cycle hint before it, then it.
	hint := m.statusHint()
	for _, left := range []string{mode + cycle + extras, mode + extras} {
		if hint == "" || lipgloss.Width(left)+2+lipgloss.Width(hint) <= m.lineW() {
			return footerRow(left, statusBarStyle.Render(hint), m.lineW())
		}
	}
	return truncateLine(mode+extras, m.lineW())
}

func (m FSModel) shellsPill() string {
	n := m.sessions[0].agent.RunningShells()
	if n == 0 {
		return ""
	}
	label := plural(n, "shell")
	switch {
	case m.onShellsPill():
		return shellsPillStyle.Reverse(true).Render(label) + dimStyle.Render(" (enter to view tasks)")
	case strings.TrimSpace(m.composer.textarea.Value()) == "":
		return shellsPillStyle.Render(label) + dimStyle.Render(" (↓ to manage)")
	}
	return shellsPillStyle.Render(label)
}

// footerMinLeft is the narrowest a cut left side is still worth showing beside the right.
const footerMinLeft = 12

// hintRowAbove reports whether a row above the status line is drawn to carry the key hint.
func (m FSModel) hintRowAbove() bool {
	return m.composerActive()
}

// footerRow spreads left and right across one row; when both don't fit, left is cut so right stays whole.
func footerRow(left, right string, width int) string {
	rw := lipgloss.Width(right)
	if rw == 0 {
		return truncateLine(left, width)
	}
	if rw > width {
		return truncateLine(right, width)
	}
	if room := width - rw - 2; lipgloss.Width(left) > room {
		if room >= footerMinLeft {
			left = truncateLine(left, room)
		} else {
			left = ""
		}
	}
	return left + strings.Repeat(" ", width-lipgloss.Width(left)-rw) + right
}

// workingHint takes enter's action because enter steers the main turn in flight but queues behind a child's delegated task.
func (m FSModel) workingHint(enter string) string {
	if n := m.cur().pendingCount(); n > 0 {
		return fmt.Sprintf("esc: stop · %d queued · ↑: edit", n)
	}
	return "esc: stop · enter: " + enter
}

func (m FSModel) statusLine() string {
	usage := m.agent.UsageStatusLine()
	rightParts := []string{}
	if usage != "0 tokens" {
		rightParts = append(rightParts, usage)
	}
	if allocation := m.agent.Allocation(); allocation != "" {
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
	// Only where no composer draws the goal row, keeping it visible while you approve a tool call.
	if !m.composerActive() {
		if goal, _ := m.goalIndicator(); goal != "" {
			rightParts = append(rightParts, goal)
		}
	}

	// A key hint outranks the model when no row above can carry it.
	left := m.footerPlace()
	if hint := m.statusHint(); hint != "" && !m.hintRowAbove() {
		left = statusBarStyle.Render(hint)
	}
	right := statusBarStyle.Render(strings.Join(rightParts, "  "))
	if m.agent.RemoteControl() {
		if len(rightParts) > 0 {
			right += "  "
		}
		right += remoteControlStyle.Render("/rc")
	}
	// One row: the effort slider's curtain repaints this rune by rune, so a wrap would skew it.
	return footerRow(left, right, m.lineW())
}

// footerPlace is the model with its effort and the working directory.
func (m FSModel) footerPlace() string {
	modelInk, pathInk := lipgloss.Color("#fae1b1"), lipgloss.Color("#9ce1a1")
	if !mdDark {
		modelInk, pathInk = lipgloss.Color("#8a6a1f"), lipgloss.Color("#2e7d32")
	}
	model := m.agent.Model()
	if effort, active := m.agent.EffectiveEffort(); effort != "" {
		if !active {
			effort += " (dropped)"
		}
		model = strings.TrimSpace(model + " " + effort)
	}
	var parts []string
	if model != "" {
		parts = append(parts, lipgloss.NewStyle().Foreground(modelInk).Render(model))
	}
	if m.workspace != "" {
		parts = append(parts, lipgloss.NewStyle().Foreground(pathInk).Render(homePath(m.workspace)))
	}
	if len(parts) == 0 {
		return ""
	}
	return "  " + strings.Join(parts, dimStyle.Render(" · "))
}

func (m FSModel) statusHint() string {
	// A surface renders its own key hint and spinner line; only an armed exit needs saying here.
	if s := m.host.owner(); s != nil {
		// One that takes ctrl+c itself, as a prompt does, leaves an exit armed before it appeared unreachable.
		if _, takesCtrlC := s.(interrupter); m.exitArmed && !takesCtrlC {
			return exitArmedHint
		}
		return ""
	}
	switch m.cur().phase() {
	case phaseTurn:
		return m.workingHint("steer")
	case phaseShell:
		return "esc: interrupt"
	}
	empty := strings.TrimSpace(m.composer.textarea.Value()) == ""
	switch {
	case m.exitArmed:
		return exitArmedHint
	// ctrl+c arms the exit and a draft owns esc, so only an empty box's esc stops the child.
	case m.viewedChildWorking() && empty:
		return m.workingHint("queue a message")
	case empty:
		return shortcutHint
	}
	return ""
}
