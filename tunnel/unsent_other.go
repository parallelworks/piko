//go:build !linux

package tunnel

import "net"

// Only Linux holds a write back at the cap: elsewhere the option changes when a socket reads
// as writable, and a write still fills the whole send buffer.
func capUnsent(*net.TCPConn, int) {}
