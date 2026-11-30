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
	bpfAluAndK = 0x54 // BPF_ALU | BPF_AND | BPF_K
	bpfRetK    = 0x06 // BPF_RET | BPF_K
	retAllow   = 0x7fff0000
	retErrno   = 0x00050000
	errnoEPERM = 1
	afUnix     = 1

	sockTypeMask  = 0xf
	sockStream    = 1
	sockSeqpacket = 5
	tiocsti       = 0x5412
	tioclinux     = 0x541c

	// Offsets in seccomp_data: the call's number, its architecture, and the low halves of its first two arguments on a little-endian machine.
	dataNr    = 0
	dataArch  = 4
	dataArg0  = 16
	dataArg1  = 24
	x32Marker = 0x40000000
)

type linuxArch struct {
	audit, socket, socketpair, ioctl uint32
	// x32 says the architecture's calls may carry the x32 ABI's marker.
	x32 bool
}

// linuxArches are the architectures pw is built for on Linux.
var linuxArches = map[string]linuxArch{
	"amd64": {audit: 0xc000003e, socket: 41, socketpair: 53, ioctl: 16, x32: true},
	"arm64": {audit: 0xc00000b7, socket: 198, socketpair: 199, ioctl: 29},
}

// ioUringCalls are io_uring_setup, io_uring_enter and io_uring_register, numbered alike on every architecture.
var ioUringCalls = []uint32{425, 426, 427}

type socketPolicy uint8

const (
	denyUnixSockets socketPolicy = iota // bubblewrap uses a network namespace for IP isolation
	denyAllSockets
)

func seccompArch(goarch string) (linuxArch, error) {
	arch, ok := linuxArches[goarch]
	if !ok {
		return linuxArch{}, fmt.Errorf("%w: pw code has no seccomp socket filter for %s", ErrUnavailable, goarch)
	}
	return arch, nil
}

// unixSocketFilter is the classic BPF program, as bubblewrap's --seccomp reads it, for goarch.
func unixSocketFilter(goarch string) ([]byte, error) {
	arch, err := seccompArch(goarch)
	if err != nil {
		return nil, err
	}
	return socketFilter(arch, denyUnixSockets), nil
}

func socketFilter(arch linuxArch, policy socketPolicy) []byte {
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
	labels := map[string]int{}
	if arch.x32 {
		prog = append(prog, insn{code: bpfJgeK, k: x32Marker, jt: "deny"})
	}
	for _, call := range ioUringCalls {
		prog = append(prog, insn{code: bpfJeqK, k: call, jt: "deny"})
	}
	if policy == denyUnixSockets {
		prog = append(prog,
			insn{code: bpfJeqK, k: arch.socket, jf: "allow"},
			insn{code: bpfLdWAbs, k: dataArg0},
			insn{code: bpfJeqK, k: afUnix, jt: "deny", jf: "allow"},
		)
	} else {
		// Connected stream or seqpacket pairs reach only each other, as Node's and asyncio's child pipes need; a datagram one could send to any named socket.
		prog = append(prog,
			insn{code: bpfJeqK, k: arch.socket, jt: "deny"},
			insn{code: bpfJeqK, k: arch.ioctl, jt: "ioctl"},
			insn{code: bpfJeqK, k: arch.socketpair, jf: "allow"},
			insn{code: bpfLdWAbs, k: dataArg0},
			insn{code: bpfJeqK, k: afUnix, jf: "deny"},
			insn{code: bpfLdWAbs, k: dataArg1},
			insn{code: bpfAluAndK, k: sockTypeMask},
			insn{code: bpfJeqK, k: sockStream, jt: "allow"},
			insn{code: bpfJeqK, k: sockSeqpacket, jt: "allow", jf: "deny"},
		)
		// Without bubblewrap's new session the command keeps the terminal, and TIOCSTI would type into the shell that reads it next. Only the low half: the kernel truncates the request.
		labels["ioctl"] = len(prog)
		prog = append(prog,
			insn{code: bpfLdWAbs, k: dataArg1},
			insn{code: bpfJeqK, k: tiocsti, jt: "deny"},
			insn{code: bpfJeqK, k: tioclinux, jt: "deny", jf: "allow"},
		)
	}
	labels["allow"], labels["deny"] = len(prog), len(prog)+1
	prog = append(prog, insn{code: bpfRetK, k: retAllow}, insn{code: bpfRetK, k: retErrno | errnoEPERM})

	out := make([]byte, 0, 8*len(prog))
	for i, in := range prog {
		jt, jf := jump(labels, in.jt, i), jump(labels, in.jf, i)
		// struct sock_filter, in the byte order of the machines pw runs on.
		out = binary.LittleEndian.AppendUint16(out, in.code)
		out = append(out, jt, jf)
		out = binary.LittleEndian.AppendUint32(out, in.k)
	}
	return out
}

// jump is how many instructions after the one at i a label lies.
func jump(labels map[string]int, label string, i int) uint8 {
	if label == "" {
		return 0
	}
	return uint8(labels[label] - i - 1)
}
