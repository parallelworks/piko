package tui

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"image"
	"math"
	"slices"
	"strings"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/internal/clipimage"
)

var nextImageID atomic.Uint32

type imageItem struct {
	bitmap image.Image
	id     uint32
	cols   int
	rows   int
	pixels image.Point
	// itermFrom and itermFit cache itermSize; only encode touches them, under the output lock.
	itermFrom, itermFit image.Point
}

func newImageItem(data []byte) *imageItem {
	if len(data) > 25<<20 {
		return nil
	}
	data, err := clipimage.Fit(data, 256<<10, 640)
	if err != nil {
		return nil
	}
	bitmap, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	return &imageItem{bitmap: bitmap, id: nextImageID.Add(1)}
}

func appendImageItems(items []transcriptItem, images []serverapi.ImageContent) []transcriptItem {
	for _, img := range images {
		if item := newImageItem(img.Data); item != nil {
			items = append(items, item)
		}
	}
	return items
}

func appendAttachmentItems(items []transcriptItem, images []ImageAttachment) []transcriptItem {
	previews := make([]serverapi.ImageContent, len(images))
	for i, img := range images {
		previews[i] = serverapi.ImageContent{Mime: img.Mime, Data: img.Data}
	}
	return appendImageItems(items, previews)
}

func imageSize(bitmap image.Image, cell image.Point, maxCols, maxRows int) (pixels image.Point, cols, rows int) {
	if maxCols <= 0 || maxRows <= 0 {
		return image.Point{}, 0, 0
	}
	b := bitmap.Bounds()
	scale := min(1.0, float64(maxCols*cell.X)/float64(b.Dx()), float64(maxRows*cell.Y)/float64(b.Dy()))
	pixels = image.Pt(max(1, int(float64(b.Dx())*scale)), max(1, int(float64(b.Dy())*scale)))
	return pixels, int(math.Ceil(float64(pixels.X) / float64(cell.X))), int(math.Ceil(float64(pixels.Y) / float64(cell.Y)))
}

// attachesUp sits an image under the prompt or tool call that produced it.
func (im *imageItem) attachesUp() bool { return true }

func (im *imageItem) render(width int) []string {
	b := im.bitmap.Bounds()
	label := fmt.Sprintf("  Image · %d × %d", b.Dx(), b.Dy())
	rows := []string{dimStyle.Render(label)}
	pad := min(4, width)
	for row := range im.rows {
		rows = append(rows, strings.Repeat(" ", pad)+imageCells(im, im.pixels, row, min(im.cols, width-pad)))
	}
	return rows
}

// imageCells colors the blanks under one row of a bitmap by that row's identity, so the text renderer repaints, and
// writes a frame for the bitmap layer, whenever a different row comes to occupy them.
func imageCells(im *imageItem, pixels image.Point, row, cols int) string {
	if cols <= 0 {
		return ""
	}
	h := fnv.New32a()
	_, _ = fmt.Fprintf(h, "%d %d %d %d", im.id, row, pixels.X, pixels.Y)
	return lipgloss.NewStyle().Foreground(lipgloss.Color(fmt.Sprintf("#%06x", h.Sum32()&0xffffff))).Render(strings.Repeat(" ", cols))
}

func (m *FSModel) layoutImages(items []transcriptItem) {
	for _, item := range items {
		im, ok := item.(*imageItem)
		if !ok {
			continue
		}
		im.cols, im.rows = 0, 0
		if m.imageOutput == nil || m.width <= 4 {
			continue
		}
		protocol, cell := m.imageOutput.geometry()
		if protocol == graphicsNone {
			continue
		}
		im.pixels, im.cols, im.rows = imageSize(im.bitmap, cell, min(m.width-5, 60), 12)
	}
}

func (m FSModel) imagePlacements() []imagePlacement {
	if m.quitting {
		return nil
	}
	if _, full := m.host.owner().(fullScreener); full {
		return nil
	}
	first := 0
	if sticky, _ := m.transcript.stickyHeader(m.cur().items, m.contentWidth()); sticky != "" {
		first = 1
	}
	var placements []imagePlacement
	for idx, it := range m.cur().items {
		im, ok := it.(*imageItem)
		if !ok || im.rows == 0 {
			continue
		}
		start := slices.Index(m.transcript.lineOwner, idx)
		if start < 0 {
			continue
		}
		top := start + 1 - m.transcript.vp.YOffset()
		visibleTop := max(top, first)
		bottom := min(top+im.rows, m.transcript.vp.Height())
		if bottom > visibleTop {
			placements = append(placements, imagePlacement{item: im, x: 4, y: visibleTop, skip: visibleTop - top, rows: bottom - visibleTop, pixels: im.pixels, cols: im.cols, cellHeight: m.imageOutput.cell.Y})
		}
	}
	if m.host.owner() == nil {
		for _, p := range m.draftImagePlacements {
			p.y += m.transcript.vp.Height()
			placements = append(placements, p)
		}
	}
	return placements
}

func (m *FSModel) syncImages() {
	m.imageFrame = m.imagePlacements()
}

// setImageFrame records the text under each placement: the renderer writes over an image only when that text changes.
func (m FSModel) setImageFrame(lines []string) {
	if m.imageOutput == nil {
		return
	}
	under := make([]uint64, len(m.imageFrame))
	for i, p := range m.imageFrame {
		h := fnv.New64a()
		for _, ln := range lines[min(p.y, len(lines)):min(p.y+p.rows, len(lines))] {
			_, _ = h.Write([]byte(ln))
			_, _ = h.Write([]byte{'\n'})
		}
		under[i] = h.Sum64()
	}
	m.imageOutput.setFrame(m.imageFrame, under, m.width, m.height)
}

func (m *FSModel) updateImageCapabilities(msg tea.Msg) bool {
	if m.imageOutput == nil {
		return false
	}
	m.imageOutput.mu.Lock()
	defer m.imageOutput.mu.Unlock()
	changed := false
	switch msg := msg.(type) {
	case uv.PrimaryDeviceAttributesEvent:
		if !m.imageOutput.blocked && slices.Contains(msg, 4) && m.imageOutput.protocol == graphicsNone {
			m.imageOutput.protocol = graphicsSixel
			changed = true
		}
	case uv.CellSizeEvent:
		// The answer is never asked again, so a winsize that reports pixels, read on every resize, outranks it.
		if measured, sized := ttyCell(m.imageOutput.file); sized && plausibleCell(measured) {
			break
		}
		if cell := image.Pt(msg.Width, msg.Height); plausibleCell(cell) {
			changed = m.imageOutput.cell != cell
			m.imageOutput.cell = cell
		}
	case tea.WindowSizeMsg:
		// A font size change resizes the window in cells, so this sees it too; the resize rebuilds at its new width.
		if cell, ok := ttyCell(m.imageOutput.file); ok && plausibleCell(cell) {
			m.imageOutput.cell = cell
		}
	}
	return changed
}
