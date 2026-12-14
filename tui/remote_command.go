package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// handleRemoteCommand is /remote-control (/rc): it opens this session to the
// web app and says where to find it. /rc setup walks through the machine-wide
// switches, then offers to open existing sessions.
func (m FSModel) handleRemoteCommand(args string) (tea.Model, tea.Cmd) {
	// /rc runs mid-turn, and a notice behind open streaming draws above the rest of the reply.
	m.finalizeStreamingFor(m.cur())
	switch strings.ToLower(strings.TrimSpace(args)) {
	case "", "on":
		m.agent.SetRemoteControl(true)
	case "off":
		m.agent.SetRemoteControl(false)
	case "status":
	case "setup":
		if m.agent.RemoteControlStatus().Managed {
			m.addNotice(msgRemoteManaged, errorStyle)
			m.rebuild()
			return m, nil
		}
		m.openSurface(newRemoteSetupSurface(m.agent))
		return m, nil
	default:
		m.addNotice("usage: /remote-control [on|off|status|setup]", errorStyle)
		m.rebuild()
		return m, nil
	}
	rc := m.agent.RemoteControlStatus()
	msg := rc.Message(m.agent.PermissionModeString())
	if rc.URL != "" {
		// The link carries the notice's color itself: its per-character resets keep the row's from reaching it.
		msg = strings.Replace(msg, rc.URL, hyperlink(rc.URL, dimStyle.Underline(true).Render(rc.URL)), 1)
	}
	m.addNotice(msg, dimStyle)
	m.rebuild()
	return m, nil
}
