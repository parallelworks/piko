//go:build !windows

package piko

import (
	"os"
	"syscall"
)

func singlePreviewLink(_ *os.File, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}
