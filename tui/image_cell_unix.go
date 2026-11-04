//go:build !windows

package tui

import (
	"image"
	"os"

	"golang.org/x/sys/unix"
)

// ttyCell derives the cell size from the window's pixel size, which iTerm2 reports there but not to CSI 16 t.
func ttyCell(f *os.File) (image.Point, bool) {
	if f == nil {
		return image.Point{}, false
	}
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 || ws.Row == 0 || ws.Xpixel == 0 || ws.Ypixel == 0 {
		return image.Point{}, false
	}
	return image.Pt(int(ws.Xpixel)/int(ws.Col), int(ws.Ypixel)/int(ws.Row)), true
}
