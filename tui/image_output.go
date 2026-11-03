package tui

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"regexp"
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
	graphicsITerm
)

var lineShift = regexp.MustCompile(`\x1b\[\d*[LMST]|\x1bM`)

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
		// iTerm2 draws sixel at device-pixel scale and saves it without an extension, so cmd-click can't open it.
		case strings.Contains(terminal, "iterm"):
			protocol = graphicsITerm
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

// setFrame runs from View, not Update: the renderer flushes on its own ticker, so a frame set in Update can pair with the previous view's text.
func (out *ImageOutput) setFrame(frame []imagePlacement, width, height int) {
	out.mu.Lock()
	defer out.mu.Unlock()
	out.frame, out.screen = frame, image.Pt(width, height)
}

func (out *ImageOutput) Write(p []byte) (int, error) {
	out.mu.Lock()
	defer out.mu.Unlock()
	var b bytes.Buffer
	if len(out.previous) > 0 {
		b.WriteString("\x1b7\x1b[0m")
		leaving := bytes.Contains(p, []byte(ansi.ResetModeAltScreenSaveCursor))
		// Sixel and iTerm images are cell content, so the renderer's line scrolls carry them away from where they are redrawn.
		shifting := out.protocol != graphicsKitty && lineShift.Match(p)
		for _, place := range out.previous {
			// Erasing a placement that is redrawn in place flickers, and its cells hold nothing else to clear.
			if !leaving && !shifting && slices.Contains(out.frame, place) {
				continue
			}
			switch out.protocol {
			case graphicsKitty:
				b.WriteString(ansi.KittyGraphics(nil, "a=d", "d=I", fmt.Sprintf("i=%d", place.item.id), "q=2"))
			case graphicsSixel, graphicsITerm:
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
				b.WriteString(ansi.KittyGraphics(nil, "a=p", fmt.Sprintf("i=%d", place.item.id), "p=1", fmt.Sprintf("c=%d", place.cols), fmt.Sprintf("r=%d", place.rows), "C=1", "q=2"))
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
	case graphicsITerm:
		if err := png.Encode(&payload, cropped); err != nil {
			return ""
		}
		return fmt.Sprintf("\x1b]1337;File=inline=1;name=%s;size=%d;width=%d;height=%d:%s\a",
			base64.StdEncoding.EncodeToString([]byte("image.png")), payload.Len(), place.cols, place.rows,
			base64.StdEncoding.EncodeToString(payload.Bytes()))
	}
	return payload.String()
}
