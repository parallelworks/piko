//go:build unix && !linux

package podinit

import "io"

// subreap does nothing off Linux, which alone lets a process other than init take its descendants' orphans.
func subreap(io.Writer) {}
