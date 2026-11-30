//go:build linux

package ossandbox

import (
	"encoding/binary"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

func TestNetworkSockFilter(t *testing.T) {
	insns, err := networkSockFilter()
	arch, supported := linuxArches[runtime.GOARCH]
	if !supported {
		if err == nil {
			t.Fatal("got a kernel program for an unsupported architecture")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	prog, err := binary.Append(nil, binary.NativeEndian, insns)
	if err != nil {
		t.Fatal(err)
	}
	const deny = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
	for _, tc := range []struct{ nr, arg0, arg1, want uint32 }{
		{unix.SYS_SOCKET, unix.AF_INET, unix.SOCK_STREAM, deny},
		{unix.SYS_SOCKET, unix.AF_UNIX, unix.SOCK_STREAM, deny},
		{unix.SYS_SOCKETPAIR, unix.AF_UNIX, unix.SOCK_STREAM | unix.SOCK_CLOEXEC, unix.SECCOMP_RET_ALLOW},
		{unix.SYS_SOCKETPAIR, unix.AF_UNIX, unix.SOCK_DGRAM, deny},
		{unix.SYS_IOCTL, 0, unix.TIOCSTI, deny},
		{unix.SYS_IOCTL, 0, unix.TCGETS, unix.SECCOMP_RET_ALLOW},
		{unix.SYS_READ, 0, 0, unix.SECCOMP_RET_ALLOW},
	} {
		if got := runFilter(t, prog, arch.audit, tc.nr, tc.arg0, tc.arg1); got != tc.want {
			t.Errorf("syscall %d(%d, %#x) = %#x, want %#x", tc.nr, tc.arg0, tc.arg1, got, tc.want)
		}
	}
}
