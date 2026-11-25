package ossandbox

import (
	"encoding/binary"
	"testing"
)

// runFilter runs a classic BPF seccomp program over one call's seccomp_data, as the kernel would, and returns its verdict.
func runFilter(t *testing.T, prog []byte, arch, nr, arg0 uint32) uint32 {
	t.Helper()
	data := make([]byte, 64)
	binary.LittleEndian.PutUint32(data[dataNr:], nr)
	binary.LittleEndian.PutUint32(data[dataArch:], arch)
	binary.LittleEndian.PutUint32(data[dataArg0:], arg0)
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

func TestUnixSocketFilter(t *testing.T) {
	const deny, allow = retErrno | errnoEPERM, retAllow
	for goarch, c := range map[string]struct{ socketpair, read uint32 }{
		"amd64": {socketpair: 53, read: 0},
		"arm64": {socketpair: 199, read: 63},
	} {
		t.Run(goarch, func(t *testing.T) {
			prog, err := unixSocketFilter(goarch)
			if err != nil {
				t.Fatal(err)
			}
			if len(prog)%8 != 0 {
				t.Fatalf("%d bytes, not whole instructions", len(prog))
			}
			arch := linuxArches[goarch]
			for name, call := range map[string]struct {
				arch, nr, arg0, want uint32
			}{
				"socket(AF_UNIX)":           {arch.audit, arch.socket, afUnix, deny},
				"socket(AF_INET)":           {arch.audit, arch.socket, 2, allow},
				"socket(AF_INET6)":          {arch.audit, arch.socket, 10, allow},
				"socketpair(AF_UNIX)":       {arch.audit, c.socketpair, afUnix, allow},
				"read":                      {arch.audit, c.read, 0, allow},
				"io_uring_setup":            {arch.audit, 425, 0, deny},
				"io_uring_enter":            {arch.audit, 426, 0, deny},
				"io_uring_register":         {arch.audit, 427, 0, deny},
				"another architecture":      {0x40000003, c.read, 0, deny},
				"another architecture's #1": {0x40000028, arch.socket, 2, deny},
			} {
				if got := runFilter(t, prog, call.arch, call.nr, call.arg0); got != call.want {
					t.Errorf("%s = %#x, want %#x", name, got, call.want)
				}
			}
			if arch.x32 {
				if got := runFilter(t, prog, arch.audit, x32Marker|arch.socket, 2); got != deny {
					t.Errorf("an x32 call = %#x, want it refused", got)
				}
			}
		})
	}
	if _, err := unixSocketFilter("riscv64"); err == nil {
		t.Error("an architecture without a filter got one")
	}
}
