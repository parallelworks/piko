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
	m.addNotice(m.remoteMessage(m.agent.RemoteControlStatus()), dimStyle)
	m.rebuild()
	return m, nil
}

func (m FSModel) remoteMessage(rc RemoteControlStatus) string {
	msg := rc.Message(m.agent.PermissionModeString())
	if rc.URL != "" {
		// The link carries the notice's color itself: its per-character resets keep the row's from reaching it.
		msg = strings.Replace(msg, rc.URL, hyperlink(rc.URL, dimStyle.Underline(true).Render(rc.URL)), 1)
	}
	return msg
}

type enableWebMsg struct {
	session  string
	viewOnly bool
}

func (m FSModel) handleWebCommand(args string) (tea.Model, tea.Cmd) {
	if strings.TrimSpace(args) != "" {
		return m.webNotice(noticeMsg{text: "usage: /web", style: errorStyle})
	}
	id := m.agent.SessionId()
	if id == "" {
		return m.webNotice(noticeMsg{text: "Choose a model with /model to start a session, then run /web again.", style: dimStyle})
	}
	rc := m.agent.RemoteControlStatus()
	if rc.Enabled {
		return m.showWebLink(rc)
	}
	consent := enableWebMsg{session: id, viewOnly: rc.ViewOnly(m.agent.PermissionModeString())}
	prompt := "In the web app you can view this session, send messages and approve actions on this machine."
	if consent.viewOnly {
		prompt = "This session is above the permission ceiling. In the web app you can watch and interrupt it, but cannot send messages or approve actions."
	}
	m.openSurface(&choiceSurface{
		title:  "Turn on remote control for this session?",
		prompt: prompt + " Access stays on until you run /rc off.",
		options: []choiceOption{
			{label: "Stay in the terminal"},
			{label: "Turn on remote control and show link", intent: consent},
		},
	})
	return m, nil
}

func (m FSModel) enableWeb(msg enableWebMsg) (tea.Model, tea.Cmd) {
	if m.agent.SessionId() != msg.session || m.archived ||
		(msg.viewOnly && !m.agent.RemoteControlStatus().ViewOnly(m.agent.PermissionModeString())) {
		return m.webNotice(noticeMsg{text: "The session changed. Run /web again.", style: warnStyle})
	}
	if !m.agent.RemoteControl() {
		m.agent.SetRemoteControl(true)
	}
	return m.showWebLink(m.agent.RemoteControlStatus())
}

func (m FSModel) showWebLink(rc RemoteControlStatus) (tea.Model, tea.Cmd) {
	if !rc.Enabled {
		return m.webNotice(noticeMsg{text: "Remote control is still off. Check /rc status.", style: errorStyle})
	}
	if rc.URL == "" {
		return m.webNotice(noticeMsg{text: "Remote control is on, but no web link is available. Check your platform configuration or use /rc off to disconnect.", style: warnStyle})
	}
	return m.webNotice(noticeMsg{text: m.remoteMessage(rc), style: dimStyle})
}

func (m FSModel) webNotice(msg noticeMsg) (tea.Model, tea.Cmd) {
	m.finalizeStreamingFor(m.cur())
	return m.update(msg)
}
