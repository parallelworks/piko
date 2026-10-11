package permissions

import (
	"fmt"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// RemoteControlStatus is what /rc reports and /settings toggles.
type RemoteControlStatus struct {
	Enabled bool
	URL     string
	// NewSessions is the machine's remoteControl setting; RemoteStart its remoteStart setting.
	NewSessions bool
	RemoteStart bool
	Ceiling     string
	// Tunnel is the daemon's own platform link; nil when it has none.
	Tunnel *serverapi.RemoteTunnel
}

// Message is what /rc says about the session running at modeName.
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
	mode, modeOK := ParseMode(modeName)
	ceiling, ceilingOK := ParseMode(s.Ceiling)
	if modeOK && ceilingOK && Clamp(mode, ceiling) != mode {
		out += fmt.Sprintf("\nThis session runs at %s, above that ceiling. Remote clients can watch and interrupt it, but cannot send turns or approve actions.", mode)
	}
	return out
}
