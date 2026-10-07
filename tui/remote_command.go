package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func (s RemoteControlStatus) Message(modeName string) string {
	if !s.Enabled {
		return "Remote control is off. Already accepted work can continue. /rc turns remote control on."
	}
	out := "Remote control is on for this session"
	if s.Tunnel != nil && s.Tunnel.State == serverapi.RemoteTunnelConnecting {
		out += " (connecting to the platform)"
	}
	if s.URL != "" {
		out += ": " + s.URL
	}
	out += fmt.Sprintf(". Permission ceiling: %s (under /settings). /rc off disconnects remote access.", s.Ceiling)
	if s.Tunnel != nil && s.Tunnel.State == serverapi.RemoteTunnelOff && s.Tunnel.Detail != "" {
		out += "\nThis machine is not connected to the platform: " + s.Tunnel.Detail + ". It is reachable only through a pw agent."
	}
	mode, modeOK := permissions.ParseMode(modeName)
	ceiling, ceilingOK := permissions.ParseMode(s.Ceiling)
	if modeOK && ceilingOK && permissions.Clamp(mode, ceiling) != mode {
		out += fmt.Sprintf("\nThis session runs at %s, above that ceiling. Remote clients can watch and interrupt it, but cannot send turns or approve actions.", mode)
	}
	return out
}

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
