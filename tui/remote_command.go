package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// handleRemoteCommand is /remote-control (/rc): it opens this session to the
// web app and says where to find it. The machine-wide switches live in
// /settings.
func (m FSModel) handleRemoteCommand(args string) (tea.Model, tea.Cmd) {
	// /rc runs mid-turn, and a notice behind open streaming draws above the rest of the reply.
	m.finalizeStreamingFor(m.cur())
	switch strings.ToLower(strings.TrimSpace(args)) {
	case "", "on":
		m.agent.SetRemoteControl(true)
	case "off":
		m.agent.SetRemoteControl(false)
	case "status":
	default:
		m.addNotice("usage: /remote-control [on|off|status]", errorStyle)
		m.rebuild()
		return m, nil
	}
	m.addNotice(m.agent.RemoteControlStatus().Message(m.agent.PermissionModeString()), plainStyle)
	m.rebuild()
	return m, nil
}
