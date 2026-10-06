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
	if s.id == rootSessionID && m.sessions[0].agent.GoalStatus().Checking {
		word = "Checking the goal"
	}
	return renderActivity(m.spinner.View(), m.reduceMotion, s.activityStart(), word, in, out, len(s.queued))
}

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
	mode := "  " + style.Render(indicator)
	cycle := dimStyle.Render(" (shift+tab to cycle)")
	var extras string
	if m.copyNote != "" {
		extras = dimStyle.Render("  ·  " + m.copyNote)
	}
	// The key hint rides on the right; narrowing drops the cycle hint before it, then it.
	hint := m.statusHint()
	for _, left := range []string{mode + cycle + extras, mode + extras} {
		if hint == "" || lipgloss.Width(left)+2+lipgloss.Width(hint) <= m.lineW() {
			return footerRow(left, statusBarStyle.Render(hint), m.lineW())
		}
	}
	return truncateLine(mode+cycle+extras, m.lineW())
}

// footerMinLeft is the narrowest a cut left side is still worth showing beside the right.
const footerMinLeft = 12

// hintRowAbove reports whether a row above the status line is drawn to carry the key hint.
func (m FSModel) hintRowAbove() bool {
	return m.host.owner() == nil && (m.state == stateReady || m.state == stateStreaming || m.state == stateToolExec)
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

// workingHint takes stopKey because a turn stops on ctrl+c and a child's delegated task on esc.
func (m FSModel) workingHint(stopKey string) string {
	if n := len(m.cur().queued); n > 0 {
		return fmt.Sprintf("%s: stop · %d queued · ↑: edit", stopKey, n)
	}
	return stopKey + ": stop · enter: queue a message"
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
	// A surface renders its own key hint; only an armed exit or the work it waits on needs saying here.
	if s := m.host.owner(); s != nil {
		if m.exitArmed {
			return exitArmedHint
		}
		if l, ok := s.(loader); ok {
			return l.loading()
		}
		return ""
	}
	switch m.state {
	case stateReady:
		empty := strings.TrimSpace(m.textarea.Value()) == ""
		switch {
		case m.exitArmed:
			return exitArmedHint
		// ctrl+c arms the exit and a draft owns esc, so only an empty box's esc stops the child.
		case m.viewedChildWorking() && empty:
			return m.workingHint("esc")
		case empty:
			return shortcutHint
		}
	case stateStreaming, stateToolExec:
		return m.workingHint("ctrl+c")
	case stateShellExec:
		return "esc: interrupt"
	case stateSettings:
		return "" // the menu renders its key hint under the panel, not here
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
