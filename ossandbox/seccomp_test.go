package ossandbox

import (
	"encoding/binary"
	"testing"
)

// runFilter runs a classic BPF seccomp program over one call's seccomp_data, as the kernel would, and returns its verdict.
func runFilter(t *testing.T, prog []byte, arch, nr uint32, args ...uint32) uint32 {
	t.Helper()
	data := make([]byte, 64)
	binary.LittleEndian.PutUint32(data[dataNr:], nr)
	binary.LittleEndian.PutUint32(data[dataArch:], arch)
	for i, arg := range args {
		binary.LittleEndian.PutUint32(data[dataArg0+8*i:], arg)
	}
	var acc uint32
	for pc, steps := 0, 0; ; pc, steps = pc+1, steps+1 {
		if pc*8 >= len(prog) || steps > 1000 {
			t.Fatalf("the program ran off its end at %d", pc)
		}
		in := prog[pc*8:]
		code, jt, jf, k := binary.LittleEndian.Uint16(in), in[2], in[3], binary.LittleEndian.Uint32(in[4:])
		switch code {
		case bpfLdWAbs:
			acc = binary.LittleEndian.Uint32(data[k:])
		case bpfAluAndK:
			acc &= k
		case bpfJeqK, bpfJgeK:
			hit := acc == k
			if code == bpfJgeK {
				hit = acc >= k
			}
			if hit {
				pc += int(jt)
			} else {
				pc += int(jf)
			}
		case bpfRetK:
			return k
		default:
			t.Fatalf("unknown instruction %#x at %d", code, pc)
		}
	}
}

func TestSocketFilters(t *testing.T) {
	const deny, allow = retErrno | errnoEPERM, retAllow
	for goarch, c := range map[string]struct{ audit, socket, socketpair, ioctl, read uint32 }{
		"amd64": {audit: 0xc000003e, socket: 41, socketpair: 53, ioctl: 16, read: 0},
		"arm64": {audit: 0xc00000b7, socket: 198, socketpair: 199, ioctl: 29, read: 63},
	} {
		t.Run(goarch, func(t *testing.T) {
			prog, err := unixSocketFilter(goarch)
			if err != nil {
				t.Fatal(err)
			}
			network := socketFilter(linuxArches[goarch], denyAllSockets)
			if len(prog)%8 != 0 || len(network)%8 != 0 {
				t.Fatal("expected whole BPF instructions")
			}
			for name, call := range map[string]struct {
				arch, nr, arg0, arg1, bwrap, standalone uint32
			}{
				"socket(AF_UNIX)":                           {c.audit, c.socket, afUnix, 1, deny, deny},
				"socket(AF_INET)":                           {c.audit, c.socket, 2, 1, allow, deny},
				"socket(AF_INET6)":                          {c.audit, c.socket, 10, 1, allow, deny},
				"socketpair(AF_UNIX, SOCK_STREAM|CLOEXEC)":  {c.audit, c.socketpair, afUnix, 0x80001, allow, allow},
				"socketpair(AF_UNIX, SOCK_SEQPACKET)":       {c.audit, c.socketpair, afUnix, 5, allow, allow},
				"socketpair(AF_UNIX, SOCK_DGRAM)":           {c.audit, c.socketpair, afUnix, 2, allow, deny},
				"socketpair(AF_UNIX, SOCK_RAW)":             {c.audit, c.socketpair, afUnix, 3, allow, deny},
				"socketpair(AF_INET, SOCK_STREAM)":          {c.audit, c.socketpair, 2, 1, allow, deny},
				"ioctl(TIOCSTI)":                            {c.audit, c.ioctl, 0, 0x5412, allow, deny},
				"ioctl(TIOCLINUX)":                          {c.audit, c.ioctl, 0, 0x541c, allow, deny},
				"ioctl(TCGETS)":                             {c.audit, c.ioctl, 0, 0x5401, allow, allow},
				"read":                                      {c.audit, c.read, 0, 0, allow, allow},
				"io_uring_setup":                            {c.audit, 425, 0, 0, deny, deny},
				"io_uring_enter":                            {c.audit, 426, 0, 0, deny, deny},
				"io_uring_register":                         {c.audit, 427, 0, 0, deny, deny},
				"another architecture":                      {0x40000003, c.read, 0, 0, deny, deny},
				"another architecture's #1":                 {0x40000028, c.socket, 2, 1, deny, deny},
				"another architecture's ioctl(TIOCSTI) nr":  {0x40000003, c.ioctl, 0, 0x5412, deny, deny},
				"another architecture's socketpair(stream)": {0x40000003, c.socketpair, afUnix, 1, deny, deny},
			} {
				if got := runFilter(t, prog, call.arch, call.nr, call.arg0, call.arg1); got != call.bwrap {
					t.Errorf("bwrap %s = %#x, want %#x", name, got, call.bwrap)
				}
				if got := runFilter(t, network, call.arch, call.nr, call.arg0, call.arg1); got != call.standalone {
					t.Errorf("standalone %s = %#x, want %#x", name, got, call.standalone)
				}
			}
			if goarch == "amd64" {
				for _, p := range [][]byte{prog, network} {
					if got := runFilter(t, p, c.audit, x32Marker|c.read, 0); got != deny {
						t.Errorf("an x32 call = %#x, want it refused", got)
					}
				}
			}
		})
	}
	if _, err := unixSocketFilter("riscv64"); err == nil {
		t.Error("an architecture without a filter got one")
	}
}
