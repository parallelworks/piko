//go:build unix

package piko

import "golang.org/x/sys/unix"

// A path swapped for a FIFO must not block before its descriptor can be checked.
const videoReadFlags = unix.O_NONBLOCK
