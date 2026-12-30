package piko

import (
	"net"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// A daemon too busy to accept fills its backlog, and Linux then turns a dial
// away in another way than on a dead daemon's socket.
func TestSocketWithAFullBacklogIsNotStale(t *testing.T) {
	setShortStateDir(t)
	socket, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	require.NoError(t, appdirs.EnsureParent(socket))
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = unix.Close(fd) })
	require.NoError(t, unix.Bind(fd, &unix.SockaddrUnix{Name: socket}))
	require.NoError(t, unix.Listen(fd, 1))
	var full error
	for range 16 {
		var conn net.Conn
		if conn, full = (&net.Dialer{}).DialContext(t.Context(), "unix", socket); full != nil {
			break
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
	require.ErrorIs(t, full, unix.EAGAIN)

	require.ErrorIs(t, removeStaleSocket(t.Context(), socket), unix.EAGAIN)
	require.FileExists(t, socket)
}
