package tui

import (
	"image"
	"os"
)

func ttyCell(*os.File) (image.Point, bool) { return image.Point{}, false }
