package tunnel

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// unsentCap is the cap the kernel holds for the socket: zero for none of its own.
func unsentCap(t *testing.T, conn *net.TCPConn) int {
	t.Helper()
	raw, err := conn.SyscallConn()
	require.NoError(t, err)
	held := 0
	require.NoError(t, raw.Control(func(fd uintptr) {
		held, err = unix.GetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT)
	}))
	require.NoError(t, err)
	return held
}

func dialedSocket(t *testing.T) *net.TCPConn {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { listener.Close() })
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	return conn.(*net.TCPConn)
}

func TestCapUnsentCapsTheSocket(t *testing.T) {
	t.Run("of a connection as it is dialed", func(t *testing.T) {
		socket := dialedSocket(t)
		require.Zero(t, unsentCap(t, socket), "a socket has no cap of its own")
		CapUnsent(socket)
		assert.Equal(t, TunnelUnsentCap, unsentCap(t, socket))
	})

	// A tunnel is dialed over TLS, which holds the socket.
	t.Run("under TLS", func(t *testing.T) {
		socket := dialedSocket(t)
		CapUnsent(tls.Client(socket, &tls.Config{InsecureSkipVerify: true})) //nolint:gosec // never handshakes
		assert.Equal(t, TunnelUnsentCap, unsentCap(t, socket))
	})

	// A tunnel dialed through another tunnel rides a stream of it, which has no socket.
	t.Run("and leaves a connection that is no socket alone", func(t *testing.T) {
		near, far := net.Pipe()
		defer near.Close()
		defer far.Close()
		CapUnsent(near)
		CapUnsent(tls.Client(near, &tls.Config{InsecureSkipVerify: true})) //nolint:gosec // never handshakes
	})
}

// On a slow link a socket without the cap holds megabytes of one stream, and a frame of another
// stream waits behind them.
func TestDialTunnelCapsWhatItsSocketHoldsUnsent(t *testing.T) {
	platform := startFakeAgentdPlatform(t, http.StatusOK)
	var socket *net.TCPConn
	cfg := AgentdServeConfig{
		MachineID:    testMachineID,
		HandleStream: func(c net.Conn) { c.Close() },
		NetDialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err == nil {
				socket = conn.(*net.TCPConn)
			}
			return conn, err
		},
	}
	session, _, _, _, err := Dial(t.Context(), platform.host, cfg.dialSpec("test-token"), true, &QUICAvailability{})
	require.NoError(t, err)
	defer session.Close()

	require.NotNil(t, socket)
	assert.Equal(t, TunnelUnsentCap, unsentCap(t, socket))
}
