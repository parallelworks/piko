package permissions

import (
	"fmt"

	"github.com/parallelworks/piko/serverapi"
)

// RemoteControlStatus is what /rc reports and /settings toggles.
type RemoteControlStatus struct {
	Enabled bool
	URL     string
	// NewSessions is the machine's remoteControl setting; RemoteStart and RemoteShell its start and shell settings.
	NewSessions bool
	RemoteStart bool
	RemoteShell bool
	Ceiling     string
	// Managed is the machine's administrator setting these, so piko can't change them.
	Managed bool
	// Tunnel is the daemon's own platform link; nil when it has none.
	Tunnel *serverapi.RemoteTunnel
}

// ViewOnly reports whether a session running at modeName is above the ceiling, so remote clients can only watch it.
func (s RemoteControlStatus) ViewOnly(modeName string) bool {
	mode, modeOK := ParseMode(modeName)
	ceiling, ceilingOK := ParseMode(s.Ceiling)
	return modeOK && ceilingOK && Clamp(mode, ceiling) != mode
}

// Message is what /rc says about the session running at modeName.
func (s RemoteControlStatus) Message(modeName string) string {
	if !s.Enabled {
		return "Remote control is off. Already accepted work can continue. /rc turns remote control on."
	}
	out := "Remote control is on for this session"
	offline := false
	if s.Tunnel != nil {
		switch s.Tunnel.State {
		case serverapi.RemoteTunnelConnected:
			out += " and connected to the platform"
		case serverapi.RemoteTunnelConnecting:
			out += ", connecting to the platform"
		case serverapi.RemoteTunnelDisabled:
			offline = true
			out += ", with self-connect off"
		default:
			offline = true
			out += ", but its self-connect tunnel is not connected"
			if s.Tunnel.Detail != "" {
				out += " (" + s.Tunnel.Detail + ")"
			}
		}
	}
	// The URL ends its line: piko's link styling would drop the notice's style from text after it.
	if s.URL != "" {
		out += ":\n" + s.URL + "\n"
	} else {
		out += ". "
	}
	out += fmt.Sprintf("Permission ceiling: %s (/rc setup changes it). /rc off disconnects remote access.", s.Ceiling)
	if offline {
		out += "\nThe web app may still reach this session through a workspace or pw agent connection."
	}
	if s.ViewOnly(modeName) {
		mode, _ := ParseMode(modeName)
		out += fmt.Sprintf("\nThis session runs at %s, above that ceiling. Remote clients can watch and interrupt it, but cannot send messages or approve actions.", mode)
	}
	return out
}
