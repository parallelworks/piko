package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// activityView is the animated "it's working" line shown during a turn.
func (m FSModel) activityView() string {
	in, out := m.agent.UsageTokens()
	return renderActivity(m.spinner.View(), m.turnStart, m.turnWord, in, out, len(m.queued))
}

// shellActivityView is the "running a ! shell command" line.
func (m FSModel) shellActivityView() string {
	return renderShellActivity(m.spinner.View(), m.turnStart, m.shellCommand)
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
		if n := len(m.queued); n > 0 {
			left = fmt.Sprintf("ctrl+c: stop · %d queued · ↑: edit", n)
		} else {
			left = "ctrl+c: stop · enter: queue a message"
		}
	case stateShellExec:
		left = "esc: interrupt"
	case stateModelSelect:
		left = "type to filter · ↑/↓ pgup/pgdn · enter · esc"
	case stateAllocationSelect:
		left = "↑/↓ navigate · enter select · esc cancel"
	case stateSessionSelect:
		left = "↑/↓ navigate · enter resume · esc cancel"
	case stateLoadingAllocations:
		left = "fetching allocations..."
	case stateLoadingModels:
		left = "fetching models..."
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
		left = "↑/↓: navigate · enter: select · esc: deny"
	}

	gap := max(m.lineW()-lipgloss.Width(left)-lipgloss.Width(right), 2)
	return statusBarStyle.Render(left + strings.Repeat(" ", gap) + right)
}
