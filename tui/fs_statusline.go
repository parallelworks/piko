package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// activityView is the animated "it's working" line shown during a turn.
func (m FSModel) activityView() string {
	in, out := m.agent.UsageTokens()
	return renderActivity(m.spinner.View(), m.reduceMotion, m.cur().turnStart, m.turnWord, in, out, len(m.cur().queued))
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
	if m.copyNote != "" {
		line += dimStyle.Render("  ·  " + m.copyNote)
	}
	return line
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

	var left string
	switch m.state {
	case stateReady:
		if m.exitArmed {
			left = "press ctrl+c again to exit"
		} else if strings.TrimSpace(m.textarea.Value()) == "" {
			left = shortcutHint
		}
	case stateStreaming, stateToolExec:
		if n := len(m.cur().queued); n > 0 {
			left = fmt.Sprintf("ctrl+c: stop · %d queued · ↑: edit", n)
		} else {
			left = "ctrl+c: stop · enter: queue a message"
		}
	case stateShellExec:
		left = "esc: interrupt"
	case stateModelSelect:
		// Only advertise mouse interactions when capture is actually on
		// (PW_CODE_MOUSE=0 disables it). The grouped picker renders no hint under
		// the panel, so the status line carries it.
		if m.mouseOn && m.mouseClicks {
			left = "type to filter · ↑/↓ or scroll · click or enter · esc"
		} else {
			left = "type to filter · ↑/↓ · enter · esc"
		}
	case stateAllocationSelect, stateSessionSelect, stateSettings, stateEffortSelect:
		left = "" // these menus render their key hint under the panel, not here
	case stateLoadingAllocations:
		left = "fetching allocations..."
	case stateLoadingModels:
		left = "fetching models..."
	case stateLoadingSkills:
		left = "updating skills..."
	case stateAskUser:
		switch {
		case m.askFeedback:
			left = "enter: submit · esc: deny without feedback"
		case m.askOther && len(m.askOptions) > 0:
			left = "enter: submit · esc: back"
		case m.askOther:
			left = "enter: submit · esc: interrupt"
		case m.askMultiSelect:
			left = "↑/↓ move · space toggle · enter confirm · esc interrupt"
		default:
			left = "↑/↓ move · enter select · esc interrupt"
		}
	case stateConfirm:
		left = "" // the key hint renders under the prompt, not in the status line
	}

	gap := max(m.lineW()-lipgloss.Width(left)-lipgloss.Width(right), 2)
	return statusBarStyle.Render(left + strings.Repeat(" ", gap) + right)
}
