package tui

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/charmbracelet/x/ansi/sixel"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
	"golang.org/x/image/draw"
)

type graphicsProtocol uint8

const (
	graphicsNone graphicsProtocol = iota
	graphicsKitty
	graphicsSixel
	graphicsITerm
)

var (
	// A scroll region set with DECSTBM scrolls with a plain newline, as the renderer's hard scroll does.
	lineShift   = regexp.MustCompile(`\x1b\[\d*[LMST]|\x1bM|\x1b\[\d*;\d*r`)
	screenErase = regexp.MustCompile(`\x1b\[[0-3]?J`)
	screenClear = regexp.MustCompile(`\x1b\[[23]J`)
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
	under    []uint64 // per frame placement, a hash of the text rows it covers
	previous []imagePlacement
	encoded  map[imagePlacement]string
	// unsettled counts the writes a placement is still drawn on since the text under it changed.
	unsettled map[imagePlacement]int
	// sent is the size each kitty image was last sent at, for the images the terminal still holds.
	sent        map[uint32]image.Point
	cells       *cellScreen
	active      bool
	blocked     bool
	invalidated bool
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
	cell := image.Pt(8, 16)
	if measured, ok := ttyCell(file); ok && plausibleCell(measured) {
		cell = measured
	}
	return &ImageOutput{file: file, writer: file, protocol: protocol, cell: cell, blocked: env.Tmux() != "" || env.Zellij() != ""}
}

func plausibleCell(cell image.Point) bool {
	return cell.X > 0 && cell.Y > 0 && cell.X <= 256 && cell.Y <= 512
}

func (out *ImageOutput) Fd() uintptr                { return out.file.Fd() }
func (out *ImageOutput) Read(p []byte) (int, error) { return out.file.Read(p) }
func (out *ImageOutput) Close() error               { return nil }

func (out *ImageOutput) geometry() (graphicsProtocol, image.Point) {
	out.mu.Lock()
	defer out.mu.Unlock()
	return out.protocol, out.cell
}

func (out *ImageOutput) invalidate() bool {
	out.mu.Lock()
	defer out.mu.Unlock()
	if !out.active || out.protocol == graphicsNone || len(out.frame) == 0 {
		return false
	}
	out.invalidated = true
	return true
}

// setFrame runs from View, not Update: the renderer flushes on its own ticker, so a frame set in Update can pair with the previous view's text.
func (out *ImageOutput) setFrame(frame []imagePlacement, under []uint64, width, height int) {
	out.mu.Lock()
	defer out.mu.Unlock()
	hashes := make([]uint64, len(frame))
	copy(hashes, under)
	unsettled := make(map[imagePlacement]int, len(frame))
	for i, place := range frame {
		// A flush between View and the renderer taking its text writes the previous view's, so a change draws on two writes.
		if j := slices.Index(out.frame, place); j < 0 || out.under[j] != hashes[i] {
			unsettled[place] = 2
		} else if n := out.unsettled[place]; n > 0 {
			unsettled[place] = n
		}
	}
	out.frame, out.under, out.unsettled, out.screen = frame, hashes, unsettled, image.Pt(width, height)
}

func (out *ImageOutput) Write(p []byte) (int, error) {
	out.mu.Lock()
	defer out.mu.Unlock()
	inputLen := len(p)
	var b bytes.Buffer
	entering := bytes.Contains(p, []byte(ansi.SetModeAltScreenSaveCursor))
	leaving := bytes.Contains(p, []byte(ansi.ResetModeAltScreenSaveCursor))
	// Sixel and iTerm images are cell content, so the renderer's line scrolls carry them away from where they are redrawn.
	shifting := out.protocol != graphicsKitty && lineShift.Match(p)
	// The renderer's synchronized update ends with its text, so the terminal would paint an erased image before its redraw arrives.
	synced := !entering && !leaving && (len(out.previous) > 0 || (out.active && out.protocol != graphicsNone && len(out.frame) > 0))
	if synced {
		b.WriteString(ansi.SetModeSynchronizedOutput)
	}
	if len(out.previous) > 0 && (out.protocol != graphicsITerm || leaving) {
		b.WriteString("\x1b7\x1b[0m")
		for _, place := range out.previous {
			if out.protocol == graphicsKitty {
				// Placing an image again moves it in one step; deleting it first shows the cells under it until it is sent again.
				if leaving || !slices.ContainsFunc(out.frame, func(p imagePlacement) bool { return p.item == place.item }) {
					b.WriteString(ansi.KittyGraphics(nil, "a=d", "d=I", fmt.Sprintf("i=%d", place.item.id), "q=2"))
					delete(out.sent, place.item.id)
				}
				continue
			}
			// Erasing a placement that is redrawn in place flickers, and its cells hold nothing else to clear.
			if !leaving && !shifting && slices.Contains(out.frame, place) {
				continue
			}
			cols := min(place.cols, out.screen.X-place.x)
			if cols > 0 {
				for row := range max(0, min(place.rows, out.screen.Y-place.y)) {
					fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[%dX", place.y+row+1, place.x+1, cols)
				}
			}
		}
		b.WriteString("\x1b8")
	}
	if leaving || out.sent == nil || out.invalidated || screenClear.Match(p) {
		out.sent = map[uint32]image.Point{}
	}
	if entering {
		out.active = true
	}
	if leaving {
		out.active = false
	}
	// Reset stale margins in the repaint write; Bubble Tea flushes raw commands separately.
	const repaint = ansi.CursorHomePosition + ansi.EraseEntireScreen
	if out.active && bytes.Contains(p, []byte(repaint)) {
		p = bytes.ReplaceAll(p, []byte(repaint), []byte("\x1b[r"+repaint))
	}
	if before, after, found := bytes.CutLast(p, []byte(ansi.ResetModeSynchronizedOutput)); synced && found {
		b.Write(before)
		b.Write(after)
	} else {
		b.Write(p)
	}
	out.previous = nil
	if out.protocol == graphicsITerm {
		if out.cells == nil {
			out.cells = newCellScreen()
		}
		out.cells.resize(out.screen.X, out.screen.Y)
		out.cells.feed(p)
		out.encoded = nil
		if out.active {
			out.drawCells(&b)
			out.previous = out.frame
		}
	} else if out.active && out.protocol != graphicsNone && len(out.frame) > 0 {
		// A cell image is sent again only once the frame may have written over it: each is a whole bitmap, and
		// one per frame floods a slow link, such as the web terminal's, until it drops bytes mid-sequence.
		wiped := entering || shifting || out.invalidated || screenErase.Match(p)
		b.WriteString("\x1b7")
		cache := make(map[imagePlacement]string, len(out.frame))
		for _, place := range out.frame {
			if out.protocol == graphicsKitty {
				out.placeKitty(&b, place)
				continue
			}
			encoded, ok := out.encoded[place]
			if ok && out.unsettled[place] == 0 && !wiped {
				cache[place] = encoded
				continue
			}
			if out.unsettled[place] > 0 {
				out.unsettled[place]--
			}
			if !ok {
				encoded = out.encode(place)
			}
			cache[place] = encoded
			fmt.Fprintf(&b, "\x1b[%d;%dH", place.y+1, place.x+1)
			b.WriteString(encoded)
		}
		b.WriteString("\x1b8")
		out.encoded = cache
		out.previous = out.frame
	} else {
		out.encoded = nil
	}
	if synced {
		b.WriteString(ansi.ResetModeSynchronizedOutput)
	}
	n, err := out.writer.Write(b.Bytes())
	if err != nil {
		return 0, err
	}
	if n != b.Len() {
		return 0, io.ErrShortWrite
	}
	out.invalidated = false
	return inputLen, nil
}

// placeKitty sends an image's whole bitmap once and shows the rows in view as a crop of it, so scrolling sends no image data.
func (out *ImageOutput) placeKitty(b *bytes.Buffer, place imagePlacement) {
	if sent, ok := out.sent[place.item.id]; !ok || sent != place.pixels {
		_ = kitty.EncodeGraphics(b, place.item.scaledTo(place.pixels), &kitty.Options{
			Action: kitty.Transmit, Transmission: kitty.Direct, Format: kitty.PNG,
			ID: int(place.item.id), Quiet: 2, Chunk: true,
		})
		out.sent[place.item.id] = place.pixels
	}
	top := min(place.skip*place.cellHeight, place.pixels.Y)
	height := min((place.skip+place.rows)*place.cellHeight, place.pixels.Y) - top
	if height <= 0 {
		return
	}
	fmt.Fprintf(b, "\x1b[%d;%dH", place.y+1, place.x+1)
	b.WriteString(ansi.KittyGraphics(nil, (&kitty.Options{
		Action: kitty.Put, ID: int(place.item.id), PlacementID: 1,
		Y: top, Width: place.pixels.X, Height: height, Columns: place.cols, Rows: place.rows,
		Quiet: 2, DoNotMoveCursor: true,
	}).Options()...))
}

// drawCells draws each row of the frame's images that doesn't already show its part of the image. It draws over the
// cells rather than erasing them first, since iTerm2 paints an erased image before it has read the redraw. A row
// with text in it is skipped until the text moves away, as when a flush writes the view before the frame's view, and
// an image no row wants any more is erased.
func (out *ImageOutput) drawCells(b *bytes.Buffer) {
	scr := out.cells
	type strip struct {
		place          imagePlacement
		cols, from, to int
	}
	var strips []strip
	want := map[image.Point]bool{}
	for _, place := range out.frame {
		cols := min(place.cols, scr.width-place.x)
		if cols <= 0 || place.x < 0 {
			continue
		}
		from := -1
		for i := 0; i <= place.rows; i++ {
			y := place.y + i
			needed := false
			if i < place.rows && y >= 0 && y < scr.height {
				for c := range cols {
					want[image.Pt(place.x+c, y)] = true
				}
				tile := cellTile{item: place.item, pixels: place.pixels, row: place.skip + i}
				needed = (out.invalidated || !scr.shows(y, place.x, cols, tile)) && !scr.inked(y, place.x, cols)
			}
			if needed && from < 0 {
				from = i
			} else if !needed && from >= 0 {
				strips = append(strips, strip{place, cols, from, i})
				from = -1
			}
		}
	}
	var stale bytes.Buffer
	for y, row := range scr.cells {
		for x := 0; x < len(row); x++ {
			if row[x].tile.item == nil || want[image.Pt(x, y)] {
				continue
			}
			end := x
			for end < len(row) && row[end].tile.item != nil && !want[image.Pt(end, y)] {
				row[end] = termCell{}
				end++
			}
			fmt.Fprintf(&stale, "\x1b[%d;%dH\x1b[%dX", y+1, x+1, end-x)
			x = end
		}
	}
	if stale.Len() == 0 && len(strips) == 0 {
		return
	}
	b.WriteString("\x1b7\x1b[0m")
	b.Write(stale.Bytes())
	for _, s := range strips {
		part := s.place
		part.skip, part.rows = part.skip+s.from, s.to-s.from
		fmt.Fprintf(b, "\x1b[%d;%dH", part.y+s.from+1, part.x+1)
		b.WriteString(out.encode(part))
		for i := s.from; i < s.to; i++ {
			scr.place(s.place.y+i, s.place.x, s.cols, cellTile{item: part.item, pixels: part.pixels, row: s.place.skip + i})
		}
	}
	b.WriteString("\x1b8")
}

func (out *ImageOutput) encode(place imagePlacement) string {
	pixels := place.pixels
	if out.protocol == graphicsITerm {
		pixels = place.item.itermSize(place.pixels)
	}
	scaled := place.item.scaledTo(pixels)
	rowHeight := float64(place.cellHeight) * float64(pixels.Y) / float64(place.pixels.Y)
	top, bottom := int(math.Round(float64(place.skip)*rowHeight)), int(math.Round(float64(place.skip+place.rows)*rowHeight))
	if top >= pixels.Y || bottom <= top {
		return ""
	}
	crop := image.Rect(0, top, pixels.X, min(bottom, pixels.Y))
	var payload bytes.Buffer
	switch out.protocol {
	case graphicsSixel:
		if err := (&sixel.Encoder{}).Encode(&payload, scaled.SubImage(crop)); err != nil {
			return ""
		}
		return ansi.SixelGraphics(0, 1, 0, payload.Bytes())
	case graphicsITerm:
		// Padding past the image's edges is transparent, so a row is one cell tall whichever strip draws it.
		width := max(pixels.X, int(math.Round(float64(place.cols*out.cell.X)*float64(pixels.X)/float64(place.pixels.X))))
		padded := image.NewNRGBA(image.Rect(0, 0, width, bottom-top))
		draw.Copy(padded, image.Point{}, scaled, crop, draw.Src, nil)
		if err := png.Encode(&payload, padded); err != nil {
			return ""
		}
		return fmt.Sprintf("\x1b]1337;File=inline=1;name=%s;size=%d;preserveAspectRatio=0;width=%d;height=%d:%s\a",
			base64.StdEncoding.EncodeToString([]byte("image.png")), payload.Len(), place.cols, place.rows,
			base64.StdEncoding.EncodeToString(payload.Bytes()))
	}
	return payload.String()
}

func scaleBitmap(bitmap image.Image, size image.Point) *image.NRGBA {
	scaled := image.NewNRGBA(image.Rectangle{Max: size})
	draw.ApproxBiLinear.Scale(scaled, scaled.Bounds(), bitmap, bitmap.Bounds(), draw.Src, nil)
	return scaled
}

func (im *imageItem) scaledTo(size image.Point) *image.NRGBA {
	if im.scaled == nil || im.scaled.Bounds().Size() != size {
		im.scaled = scaleBitmap(im.bitmap, size)
	}
	return im.scaled
}

// iTerm2 cuts an OSC at 1MiB of unparsed data and prints the rest as text; base64 of this stays well under it.
const itermMaxPNGBytes = 512 * 1024

// itermSize is the largest size up to pixels whose whole PNG fits itermMaxPNGBytes, so every crop keeps one sharpness.
func (im *imageItem) itermSize(pixels image.Point) image.Point {
	if im.itermFrom == pixels {
		return im.itermFit
	}
	fit := pixels
	for fit.X > 1 || fit.Y > 1 {
		var payload bytes.Buffer
		if err := png.Encode(&payload, scaleBitmap(im.bitmap, fit)); err != nil || payload.Len() <= itermMaxPNGBytes {
			break
		}
		scale := 0.9 * math.Sqrt(float64(itermMaxPNGBytes)/float64(payload.Len()))
		fit = image.Pt(max(1, int(float64(fit.X)*scale)), max(1, int(float64(fit.Y)*scale)))
	}
	im.itermFrom, im.itermFit = pixels, fit
	return fit
}
