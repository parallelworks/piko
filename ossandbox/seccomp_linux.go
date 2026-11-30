//go:build linux

package ossandbox

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// probeNetworkSeccomp checks kernel action support without installing anything; it can't promise filter installation is permitted.
func probeNetworkSeccomp() error {
	if _, err := seccompArch(runtime.GOARCH); err != nil {
		return err
	}
	action := uint32(unix.SECCOMP_RET_ERRNO)
	_, _, errno := syscall.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_GET_ACTION_AVAIL, 0, uintptr(unsafe.Pointer(&action)))
	if errno != 0 {
		return fmt.Errorf("query seccomp errno action support: %w", errno)
	}
	return nil
}

func networkSockFilter() ([]unix.SockFilter, error) {
	arch, err := seccompArch(runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	encoded := socketFilter(arch, denyAllSockets)
	insns := make([]unix.SockFilter, len(encoded)/unix.SizeofSockFilter)
	if _, err := binary.Decode(encoded, binary.LittleEndian, insns); err != nil {
		return nil, fmt.Errorf("decode seccomp socket filter: %w", err)
	}
	return insns, nil
}

// applyNetworkSeccomp is only for a disposable helper: lock the OS thread first, then exec on that thread or exit on error, never unlock it.
func applyNetworkSeccomp() error {
	// This blocks socket creation, not use of existing descriptors. Pass no network or Unix socket descriptors to the command, even as stdio.
	insns, err := networkSockFilter()
	if err != nil {
		return err
	}
	prog := unix.SockFprog{Len: uint16(len(insns)), Filter: &insns[0]}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("set no_new_privs for seccomp: %w", err)
	}
	_, _, errno := syscall.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&prog)))
	if errno != 0 {
		return fmt.Errorf("install seccomp socket filter: %w", errno)
	}
	return nil
}
