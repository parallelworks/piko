package permissions

import (
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestRemoteControlMessageReportsTheTunnel(t *testing.T) {
	base := RemoteControlStatus{Enabled: true, URL: "https://x/agents?session=a", Ceiling: "accept-edits"}

	if msg := base.Message("accept-edits"); strings.Contains(msg, "connecting") || strings.Contains(msg, "not connected") {
		t.Errorf("no tunnel to report, got %q", msg)
	}

	connecting := base
	connecting.Tunnel = &serverapi.RemoteTunnel{State: serverapi.RemoteTunnelConnecting}
	if msg := connecting.Message("accept-edits"); !strings.Contains(msg, "connecting") {
		t.Errorf("a connecting tunnel must say so, got %q", msg)
	}

	off := base
	off.Tunnel = &serverapi.RemoteTunnel{State: serverapi.RemoteTunnelOff, Detail: "not signed in to the platform"}
	if msg := off.Message("accept-edits"); !strings.Contains(msg, "not signed in to the platform") {
		t.Errorf("a down tunnel must give its reason, got %q", msg)
	}
}
