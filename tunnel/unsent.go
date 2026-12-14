package tunnel

import (
	"crypto/tls"
	"net"
)

// TunnelUnsentCap is the most a tunnel's socket takes from the tunnel beyond what it has sent.
// Every stream of a tunnel shares its one socket, and what the kernel has taken is sent in the
// order it was taken: without a cap a slow link's socket holds megabytes of one stream's
// download, and a frame of another stream waits behind all of it.
const TunnelUnsentCap = 32 << 10

// CapUnsent applies TunnelUnsentCap to the TCP socket under conn, through TLS. It does nothing
// for another kind of connection, or where the kernel has no such cap.
func CapUnsent(conn net.Conn) {
	if secured, ok := conn.(*tls.Conn); ok {
		conn = secured.NetConn()
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		capUnsent(tcp, TunnelUnsentCap)
	}
}
