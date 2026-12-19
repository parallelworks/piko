package permissions

import (
	"strings"
	"testing"

	"github.com/parallelworks/piko/serverapi"
)

func TestRemoteControlMessageReportsTheTunnel(t *testing.T) {
	base := RemoteControlStatus{Enabled: true, URL: "https://x/code?session=a", Ceiling: "accept-edits"}

	if msg := base.Message("accept-edits"); strings.Contains(msg, "the platform") {
		t.Errorf("no tunnel to report, got %q", msg)
	}

	connected := base
	connected.Tunnel = &serverapi.RemoteTunnel{State: serverapi.RemoteTunnelConnected}
	if msg := connected.Message("accept-edits"); !strings.HasPrefix(msg, "Remote control is on for this session and connected to the platform:\nhttps://x/code?session=a\nPermission ceiling") {
		t.Errorf("a connected tunnel must say so before the link, which sits on its own line, got %q", msg)
	}

	connecting := base
	connecting.Tunnel = &serverapi.RemoteTunnel{State: serverapi.RemoteTunnelConnecting}
	if msg := connecting.Message("accept-edits"); !strings.Contains(msg, "connecting to the platform") {
		t.Errorf("a connecting tunnel must say so, got %q", msg)
	}

	off := base
	off.Tunnel = &serverapi.RemoteTunnel{State: serverapi.RemoteTunnelOff, Detail: "not signed in to the platform"}
	msg := off.Message("accept-edits")
	if !strings.Contains(msg, "self-connect tunnel is not connected (not signed in to the platform)") {
		t.Errorf("a down tunnel must say so and give its reason, got %q", msg)
	}
	if !strings.Contains(msg, "may still reach this session through a workspace or pw agent connection") {
		t.Errorf("a down tunnel must describe other possible connections, got %q", msg)
	}
}

func TestRemoteControlMessageDistinguishesDisabledSelfConnect(t *testing.T) {
	s := RemoteControlStatus{
		Enabled: true, URL: "https://x/code?session=a", Ceiling: "accept-edits",
		Tunnel: &serverapi.RemoteTunnel{State: serverapi.RemoteTunnelDisabled},
	}
	msg := s.Message("accept-edits")
	if !strings.HasPrefix(msg, "Remote control is on for this session, with self-connect off:\nhttps://x/code?session=a\nPermission ceiling") {
		t.Errorf("disabled self-connect must not report the machine offline, got %q", msg)
	}
	if !strings.Contains(msg, "may still reach this session through a workspace or pw agent connection") {
		t.Errorf("disabled self-connect must explain other possible connections, got %q", msg)
	}
	if strings.Contains(msg, "not connected") || strings.Contains(msg, "and connected") {
		t.Errorf("disabled self-connect says nothing about the host connection, got %q", msg)
	}
	if msg := s.Message("bypass-permissions"); !strings.Contains(msg, "cannot send messages or approve actions") {
		t.Errorf("disabled self-connect must still explain a view-only session, got %q", msg)
	}
	s.Enabled = false
	if msg := s.Message("accept-edits"); !strings.HasPrefix(msg, "Remote control is off.") || strings.Contains(msg, "may still reach") {
		t.Errorf("a closed session must not suggest an alternative connection, got %q", msg)
	}
}

func TestRemoteControlViewOnlyAboveTheCeiling(t *testing.T) {
	s := RemoteControlStatus{Enabled: true, Ceiling: "accept-edits"}
	if s.ViewOnly("accept-edits") || s.ViewOnly("read-only") {
		t.Error("a session at or under the ceiling can be driven remotely")
	}
	if !s.ViewOnly("bypass-permissions") {
		t.Error("a session above the ceiling is view-only")
	}
	if !strings.Contains(s.Message("bypass-permissions"), "cannot send messages or approve actions") {
		t.Error("/rc must explain a view-only session")
	}
}
