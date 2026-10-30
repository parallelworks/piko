package tui

import (
	"bytes"
	"fmt"
	"image"
	"io"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/charmbracelet/x/ansi/sixel"
	"github.com/parallelworks/core/internal/env"
	"golang.org/x/image/draw"
)

type graphicsProtocol uint8

const (
	graphicsNone graphicsProtocol = iota
	graphicsKitty
	graphicsSixel
)

type imagePlacement struct {
	item             *imageItem
	x, y             int
	skip, rows       int
	pixels           image.Point
	cols, cellHeight int
}

// ImageOutput draws bitmaps after Bubble Tea's text frame, under the same output lock.
type ImageOutput struct {
	file     *os.File
	writer   io.Writer
	protocol graphicsProtocol
	cell     image.Point
	screen   image.Point
	mu       sync.Mutex
	frame    []imagePlacement
	previous []imagePlacement
	encoded  map[imagePlacement]string
	active   bool
	blocked  bool
}

func NewImageOutput(file *os.File) *ImageOutput {
	protocol := graphicsNone
	terminal := strings.ToLower(env.TermProgram() + " " + env.Term() + " " + env.LCTerminal())
	if env.Tmux() == "" && env.Zellij() == "" {
		switch {
		case strings.Contains(terminal, "kitty"), strings.Contains(terminal, "ghostty"), strings.Contains(terminal, "wezterm"):
			protocol = graphicsKitty
		case strings.Contains(terminal, "sixel"):
			protocol = graphicsSixel
		}
	}
	return &ImageOutput{file: file, writer: file, protocol: protocol, cell: image.Pt(8, 16), blocked: env.Tmux() != "" || env.Zellij() != ""}
}

func (out *ImageOutput) Fd() uintptr                { return out.file.Fd() }
func (out *ImageOutput) Read(p []byte) (int, error) { return out.file.Read(p) }
func (out *ImageOutput) Close() error               { return nil }

func (out *ImageOutput) geometry() (graphicsProtocol, image.Point) {
	out.mu.Lock()
	defer out.mu.Unlock()
	return out.protocol, out.cell
}

func (out *ImageOutput) setFrame(frame []imagePlacement, width, height int) bool {
	out.mu.Lock()
	defer out.mu.Unlock()
	screen := image.Pt(width, height)
	if slices.Equal(out.frame, frame) && out.screen == screen {
		return false
	}
	out.frame, out.screen = frame, screen
	return true
}

func (out *ImageOutput) Write(p []byte) (int, error) {
	out.mu.Lock()
	defer out.mu.Unlock()
	var b bytes.Buffer
	if len(out.previous) > 0 {
		b.WriteString("\x1b7\x1b[0m")
		for _, place := range out.previous {
			switch out.protocol {
			case graphicsKitty:
				deleteMode := "d=i"
				if !slices.Contains(out.frame, place) || bytes.Contains(p, []byte(ansi.ResetModeAltScreenSaveCursor)) {
					deleteMode = "d=I"
				}
				b.WriteString(ansi.KittyGraphics(nil, "a=d", deleteMode, fmt.Sprintf("i=%d", place.item.id), "q=2"))
			case graphicsSixel:
				cols := min(place.cols, out.screen.X-place.x)
				if cols > 0 {
					for row := range max(0, min(place.rows, out.screen.Y-place.y)) {
						fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[%dX", place.y+row+1, place.x+1, cols)
					}
				}
			}
		}
		b.WriteString("\x1b8")
	}
	if bytes.Contains(p, []byte(ansi.SetModeAltScreenSaveCursor)) {
		out.active = true
	}
	if bytes.Contains(p, []byte(ansi.ResetModeAltScreenSaveCursor)) {
		out.active = false
	}
	b.Write(p)
	out.previous = nil
	if out.active && out.protocol != graphicsNone && len(out.frame) > 0 {
		b.WriteString("\x1b7")
		cache := make(map[imagePlacement]string, len(out.frame))
		for _, place := range out.frame {
			encoded, ok := out.encoded[place]
			if !ok {
				encoded = out.encode(place)
			}
			cache[place] = encoded
			fmt.Fprintf(&b, "\x1b[%d;%dH", place.y+1, place.x+1)
			if out.protocol != graphicsKitty || !ok {
				b.WriteString(encoded)
			}
			if out.protocol == graphicsKitty {
				b.WriteString(ansi.KittyGraphics(nil, "a=p", fmt.Sprintf("i=%d", place.item.id), fmt.Sprintf("c=%d", place.cols), fmt.Sprintf("r=%d", place.rows), "C=1", "q=2"))
			}
		}
		b.WriteString("\x1b8")
		out.encoded = cache
		out.previous = out.frame
	} else {
		out.encoded = nil
	}
	n, err := out.writer.Write(b.Bytes())
	if err != nil {
		return 0, err
	}
	if n != b.Len() {
		return 0, io.ErrShortWrite
	}
	return len(p), nil
}

func (out *ImageOutput) encode(place imagePlacement) string {
	scaled := image.NewNRGBA(image.Rectangle{Max: place.pixels})
	draw.ApproxBiLinear.Scale(scaled, scaled.Bounds(), place.item.bitmap, place.item.bitmap.Bounds(), draw.Src, nil)
	top := min(place.skip*place.cellHeight, scaled.Bounds().Dy())
	bottom := min((place.skip+place.rows)*place.cellHeight, scaled.Bounds().Dy())
	if bottom <= top {
		return ""
	}
	cropped := scaled.SubImage(image.Rect(0, top, scaled.Bounds().Dx(), bottom))
	var payload bytes.Buffer
	switch out.protocol {
	case graphicsKitty:
		_ = kitty.EncodeGraphics(&payload, cropped, &kitty.Options{
			Action: kitty.Transmit, Transmission: kitty.Direct, Format: kitty.PNG,
			ID: int(place.item.id), Columns: place.cols, Rows: place.rows,
			Quiet: 2, Chunk: true, DoNotMoveCursor: true,
		})
	case graphicsSixel:
		if err := (&sixel.Encoder{}).Encode(&payload, cropped); err != nil {
			return ""
		}
		return ansi.SixelGraphics(0, 1, 0, payload.Bytes())
	}
	return payload.String()
}
