package tui

import (
	"cmp"
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/parallelworks/piko/serverapi"
)

// activityView names a running hook, so a slow hook is distinguishable from a slow model.
func (m FSModel) activityView() string {
	s := m.cur()
	in, out := m.agent.UsageTokens()
	word := cmp.Or(firstTodoWithStatus(s.todos, "in_progress"), s.turnWord)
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
	// Over a child's delegated task a draft takes esc for its clear.
	if m.cur().phase() == phaseIdle && !m.escStopsViewedChild() {
		interruptKey = ""
	}
	switch {
	case s.stopping():
		word, interruptKey = "Stopping", ""
	case m.overlayOpen():
		interruptKey = ""
		owner := m.host.owner()
		if _, takesCtrlC := owner.(interrupter); owner != nil && !takesCtrlC && m.cur().phase() == phaseTurn {
			interruptKey = "ctrl+c"
		}
	}
	return s.renderActivity(m.spinner.View(), m.reduceMotion, word, in, out, interruptKey, m.todoToggleHint(), m.lineW())
}

// permissionLine is the mode row, which says what the keys do instead while the caret browses the agent rows.
func (m FSModel) permissionLine() string {
	if m.switcher.browsing() {
		return truncateLine("  "+dimStyle.Render(m.switcher.browseHint(m.sessions, m.active)), m.lineW())
	}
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
	switch {
	case m.restoring:
		mode, cycle = "  "+warnStyle.Render("⏹ restoring…"), ""
	case m.archived:
		mode, cycle = "  "+warnStyle.Render("⏹ archived"), dimStyle.Render(" (send a message to restore it)")
	}
	var extras string
	if pill := m.shellsPill(); pill != "" {
		extras = dimStyle.Render(" · ") + pill
	}
	if hint := m.manageHint(); hint != "" {
		cycle = ""
		extras += dimStyle.Render(" · " + hint)
	}
	if m.keyNote != "" {
		extras += dimStyle.Render(" · " + m.keyNote)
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
	agent := m.sessions[0].agent
	n := agent.RunningShells()
	if n == 0 {
		return ""
	}
	return shellsPillStyle.Reverse(m.switcher.onShells()).Render(backgroundTasks(n, agent.RunningMonitors()))
}

func backgroundTasks(shells, monitors int) string {
	switch monitors {
	case 0:
		return plural(shells, "shell")
	case shells:
		return plural(monitors, "monitor")
	}
	return plural(shells, "background task")
}

// manageHint names the way into the shells count and the agent list, in the mode cycle's place.
func (m FSModel) manageHint() string {
	switch {
	case m.switcher.onShells():
		return "enter to view tasks"
	case m.shellsPillShown() || m.switcher.visible(m.sessions, m.active):
		return "↓ to manage"
	}
	return ""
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

// queuedHint offers ↑ only at an empty input, the one ↑ recalls the queue into.
func (m FSModel) queuedHint(empty bool) string {
	n := m.cur().pendingCount()
	switch {
	case n == 0:
		return ""
	case !empty:
		return fmt.Sprintf("%d queued", n)
	}
	return fmt.Sprintf("%d queued · ↑: edit", n)
}

func (m FSModel) statusLine() string {
	usage := m.agent.UsageStatusLine()
	rightParts := []string{}
	if usage != "0 tokens" {
		rightParts = append(rightParts, usage)
	}
	if allocation := m.agent.EffectiveAllocation(); allocation != "" {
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
	if m.transcript.verbose {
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
	if badge := m.remoteBadge(); badge != "" {
		if len(rightParts) > 0 {
			right += "  "
		}
		right += badge
	}
	// One row: the effort slider's curtain repaints this rune by rune, so a wrap would skew it.
	return footerRow(left, right, m.lineW())
}

// remoteBadge reports the self-connect tunnel, not host-managed connections.
func (m FSModel) remoteBadge() string {
	rc := m.agent.RemoteControlStatus()
	if !rc.Enabled {
		return ""
	}
	tunnel := rc.Tunnel
	switch {
	case tunnel != nil && tunnel.State == serverapi.RemoteTunnelDisabled:
		return dimStyle.Render("/rc self-connect off")
	case tunnel != nil && tunnel.State == serverapi.RemoteTunnelConnecting:
		return warnStyle.Render("/rc connecting")
	case tunnel != nil && tunnel.State != serverapi.RemoteTunnelConnected:
		return errorStyle.Render("/rc offline")
	case rc.ViewOnly(m.agent.PermissionModeString()):
		return warnStyle.Render("/rc view-only")
	case tunnel == nil:
		return dimStyle.Render("/rc ?")
	}
	return remoteControlStyle.Render("/rc")
}

// footerPlace is the model with its effort and the working directory.
func (m FSModel) footerPlace() string {
	modelInk, pathInk := lipgloss.Color("#fae1b1"), lipgloss.Color("#9ce1a1")
	if !mdDark {
		modelInk, pathInk = lipgloss.Color("#8a6a1f"), lipgloss.Color("#2e7d32")
	}
	model := currentModelName(m.agent)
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
	if place := cmp.Or(m.agent.WorktreeDir(), m.sessionWorkspace); place != "" {
		parts = append(parts, lipgloss.NewStyle().Foreground(pathInk).Render(homePath(place)))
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
	empty := strings.TrimSpace(m.composer.value()) == ""
	switch {
	case m.cur().phase() != phaseIdle:
		return m.queuedHint(empty)
	// ctrl+c asks about a turn or a `!`, but arms the exit over a child's delegated task, which leaves the window idle.
	case m.exitArmed:
		return exitArmedHint
	case m.viewedChildWorking():
		return m.queuedHint(empty)
	case m.canUndoRewind():
		return "alt+u undo rewind"
	case empty:
		return shortcutHint
	}
	return ""
}
