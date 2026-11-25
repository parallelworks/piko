package ossandbox

import (
	"encoding/binary"
	"fmt"
)

// The filter bubblewrap applies on Linux refuses making a Unix socket: a socket on a read-only mount still connects, and one such as the session bus or a tmux server runs a program outside the sandbox. It refuses io_uring too, which can make a socket past the filter, and every call of another architecture, such as 32-bit calls on x86-64, whose numbers differ. socketpair stays open: its sockets connect only to each other.

const (
	bpfLdWAbs  = 0x20 // BPF_LD | BPF_W | BPF_ABS
	bpfJeqK    = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
	bpfJgeK    = 0x35 // BPF_JMP | BPF_JGE | BPF_K
	bpfRetK    = 0x06 // BPF_RET | BPF_K
	retAllow   = 0x7fff0000
	retErrno   = 0x00050000
	errnoEPERM = 1
	afUnix     = 1

	// Offsets in seccomp_data: the call's number, its architecture, and the low half of its first argument on a little-endian machine.
	dataNr    = 0
	dataArch  = 4
	dataArg0  = 16
	x32Marker = 0x40000000
)

type linuxArch struct {
	audit, socket uint32
	// x32 says the architecture's calls may carry the x32 ABI's marker.
	x32 bool
}

// linuxArches are the architectures pw is built for on Linux.
var linuxArches = map[string]linuxArch{
	"amd64": {audit: 0xc000003e, socket: 41, x32: true},
	"arm64": {audit: 0xc00000b7, socket: 198},
}

// ioUringCalls are io_uring_setup, io_uring_enter and io_uring_register, numbered alike on every architecture.
var ioUringCalls = []uint32{425, 426, 427}

// unixSocketFilter is the classic BPF program, as bubblewrap's --seccomp reads it, for goarch.
func unixSocketFilter(goarch string) ([]byte, error) {
	arch, ok := linuxArches[goarch]
	if !ok {
		return nil, fmt.Errorf("pw code can't keep a sandboxed command off Unix sockets on %s", goarch)
	}
	type insn struct {
		code   uint16
		k      uint32
		jt, jf string // the label to jump to, or "" to go on
	}
	prog := []insn{
		{code: bpfLdWAbs, k: dataArch},
		{code: bpfJeqK, k: arch.audit, jf: "deny"},
		{code: bpfLdWAbs, k: dataNr},
	}
	if arch.x32 {
		prog = append(prog, insn{code: bpfJgeK, k: x32Marker, jt: "deny"})
	}
	for _, call := range ioUringCalls {
		prog = append(prog, insn{code: bpfJeqK, k: call, jt: "deny"})
	}
	prog = append(prog,
		insn{code: bpfJeqK, k: arch.socket, jf: "allow"},
		insn{code: bpfLdWAbs, k: dataArg0},
		insn{code: bpfJeqK, k: afUnix, jt: "deny", jf: "allow"},
	)
	labels := map[string]int{"allow": len(prog), "deny": len(prog) + 1}
	prog = append(prog, insn{code: bpfRetK, k: retAllow}, insn{code: bpfRetK, k: retErrno | errnoEPERM})

	out := make([]byte, 0, 8*len(prog))
	for i, in := range prog {
		jt, jf := jump(labels, in.jt, i), jump(labels, in.jf, i)
		// struct sock_filter, in the byte order of the machines pw runs on.
		out = binary.LittleEndian.AppendUint16(out, in.code)
		out = append(out, jt, jf)
		out = binary.LittleEndian.AppendUint32(out, in.k)
	}
	return out, nil
}

// jump is how many instructions after the one at i a label lies.
func jump(labels map[string]int, label string, i int) uint8 {
	if label == "" {
		return 0
	}
	return uint8(labels[label] - i - 1)
}
