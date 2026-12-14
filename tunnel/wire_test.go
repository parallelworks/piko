package tunnel

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each golden line records the wire format that existing peers expect.
func TestTheWireIsWhatSshwsSent(t *testing.T) {
	hellos := []struct {
		hello TunnelHello
		want  string
	}{
		{TunnelHello{
			Kind: TunnelKindAgent, Authorization: "Bearer pwt_test", Port: 8080, SocketPath: "/run/app.sock", KeepAlive: true,
			ClusterName: "c1", AgentVersion: "v7.150.0", Capabilities: []string{"files", "watch-job"}, MachineID: "0123456789abcdef0123456789abcdef",
			Hostname: "laptop", HostKeys: &HostKeys{PwServer: []string{"ssh-ed25519 AAAA pw"}, Sshd: []string{"ssh-rsa BBBB sshd"}}, Logs: true,
		}, `{"kind":"agent","authorization":"Bearer pwt_test","port":8080,"socketPath":"/run/app.sock","keepAlive":true,"clusterName":"c1","agentVersion":"v7.150.0","capabilities":["files","watch-job"],"machineId":"0123456789abcdef0123456789abcdef","hostname":"laptop","hostKeys":{"pwServer":["ssh-ed25519 AAAA pw"],"sshd":["ssh-rsa BBBB sshd"]},"logs":true}`},
		{TunnelHello{Kind: TunnelKindAgentd}, `{"kind":"agentd","authorization":"","capabilities":null}`},
		{TunnelHello{Kind: TunnelKindEndpoint, Capabilities: []string{}, HostKeys: &HostKeys{}}, `{"kind":"endpoint","authorization":"","capabilities":[],"hostKeys":{}}`},
	}
	for _, tc := range hellos {
		var sent strings.Builder
		require.NoError(t, WriteTunnelHello(&sent, tc.hello))
		assert.Equal(t, tc.want+"\n", sent.String())
	}

	for _, tc := range []struct {
		message any
		want    string
	}{
		{TunnelAckMessage{Success: true, Error: "e", Exit: true, PoolOK: true, AgentAliveRecorded: true, Capabilities: []string{TunnelCapabilityGoodbye, TunnelCapabilityPortunus}},
			`{"success":true,"error":"e","exit":true,"poolOk":true,"agentAliveRecorded":true,"capabilities":["goodbye","portunus"]}`},
		{TunnelAckMessage{}, `{"success":false}`},
		{TunnelExitCommand{Type: MessageTypeTunnelExit, Reason: TunnelExitReasonReplaced}, `{"type":"tunnel-exit","reason":"replaced"}`},
		{TunnelExitCommand{Type: MessageTypeTunnelExit}, `{"type":"tunnel-exit"}`},
		{TunnelGoodbyeMessage{Type: MessageTypeTunnelGoodbye}, `{"type":"tunnel-goodbye"}`},
		{TunnelMoveMessage{Type: MessageTypeTunnelMove}, `{"type":"tunnel-move"}`},
	} {
		sent, err := json.Marshal(tc.message)
		require.NoError(t, err)
		assert.Equal(t, tc.want, string(sent))
	}
}
