package tunnel

import (
	"bufio"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveShouldTryQUIC(t *testing.T) {
	// The override wins when set; otherwise discovery (advertised) decides.
	assert.True(t, ResolveShouldTryQUIC("1", false), "override 1 forces QUIC on")
	assert.True(t, ResolveShouldTryQUIC("1", true), "override 1 forces QUIC on")
	assert.False(t, ResolveShouldTryQUIC("0", true), "override 0 forces QUIC off")
	assert.False(t, ResolveShouldTryQUIC("0", false), "override 0 forces QUIC off")
	assert.True(t, ResolveShouldTryQUIC("", true), "no override follows the advertised capability")
	assert.False(t, ResolveShouldTryQUIC("", false), "no override follows the advertised capability")
	assert.True(t, ResolveShouldTryQUIC("anything-else", true), "unrecognized override follows the advertised capability")
}

func TestQUICAvailabilityCooldown(t *testing.T) {
	avail := NewQUICAvailability(true)
	assert.True(t, avail.Usable(), "fresh availability should be usable")

	avail.MarkBroken()
	assert.False(t, avail.Usable(), "just-broken availability must be suppressed")

	avail.brokenAt = time.Now().Add(-QUICRetryCooldown - time.Second)
	assert.True(t, avail.Usable(), "cooldown elapsed; should re-probe")

	disabled := NewQUICAvailability(false)
	assert.False(t, disabled.Usable(), "disabled QUIC is never usable")
}

// The hello reader must hand buffered bytes past the hello line to the control stream,
// or control messages sent immediately after the hello would be lost.
func TestReadTunnelHelloPreservesBufferedControlBytes(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	go func() {
		_ = WriteTunnelHello(client, TunnelHello{Kind: TunnelKindEndpoint, Port: 8080})
		_ = json.NewEncoder(client).Encode(TunnelExitCommand{Type: MessageTypeTunnelExit, Reason: "replaced"})
	}()

	br := bufio.NewReader(server)
	hello, err := ReadTunnelHello(br)
	require.NoError(t, err)
	assert.Equal(t, TunnelKindEndpoint, hello.Kind)
	assert.Equal(t, 8080, hello.Port)

	control := PrefetchedConn{Reader: br, Conn: server}
	var exit TunnelExitCommand
	require.NoError(t, json.NewDecoder(control).Decode(&exit))
	assert.Equal(t, "replaced", exit.Reason)
}

func TestReadTunnelHelloRejectsOversizedLine(t *testing.T) {
	oversized := strings.Repeat("x", tunnelHelloMaxBytes+1024)
	br := bufio.NewReader(strings.NewReader(oversized))
	_, err := ReadTunnelHello(br)
	require.Error(t, err)
}

// A complete message with no trailing newline (peer wrote then half-closed) must still parse.
func TestReadTunnelHelloNoTrailingNewline(t *testing.T) {
	raw, err := json.Marshal(TunnelHello{Kind: TunnelKindAgent, ClusterName: "c1"})
	require.NoError(t, err)
	br := bufio.NewReader(strings.NewReader(string(raw))) // no '\n'
	hello, err := ReadTunnelHello(br)
	require.NoError(t, err)
	assert.Equal(t, TunnelKindAgent, hello.Kind)
	assert.Equal(t, "c1", hello.ClusterName)
}
