package tui

import (
	"bytes"
	"fmt"
	"image"
	"math"
	"slices"
	"strings"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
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
}

func appendImageItems(items []transcriptItem, images []serverapi.ImageContent) []transcriptItem {
	for _, img := range images {
		if len(img.Data) > 25<<20 {
			continue
		}
		data, err := clipimage.Fit(img.Data, 256<<10, 640)
		if err != nil {
			continue
		}
		bitmap, _, err := image.Decode(bytes.NewReader(data))
		if err == nil {
			items = append(items, &imageItem{bitmap: bitmap, id: nextImageID.Add(1)})
		}
	}
	return items
}

func (im *imageItem) render(width int) []string {
	b := im.bitmap.Bounds()
	label := fmt.Sprintf("  Image · %d × %d", b.Dx(), b.Dy())
	rows := []string{dimStyle.Render(label)}
	return append(rows, slices.Repeat([]string{strings.Repeat(" ", min(im.cols+4, width))}, im.rows)...)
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
		b := im.bitmap.Bounds()
		maxW := min(max(m.width-5, 1), 60) * cell.X
		maxH := 12 * cell.Y
		scale := min(1.0, float64(maxW)/float64(b.Dx()), float64(maxH)/float64(b.Dy()))
		im.pixels = image.Pt(max(1, int(float64(b.Dx())*scale)), max(1, int(float64(b.Dy())*scale)))
		im.cols = int(math.Ceil(float64(im.pixels.X) / float64(cell.X)))
		im.rows = int(math.Ceil(float64(im.pixels.Y) / float64(cell.Y)))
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
	return placements
}

func (m FSModel) syncImages() tea.Cmd {
	if m.imageOutput == nil || !m.imageOutput.setFrame(m.imagePlacements(), m.width, m.height) {
		return nil
	}
	// A different bitmap can occupy identical blank cells, which the text renderer does not repaint.
	return tea.Raw("\x1b7\x1b8")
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
		if msg.Width > 0 && msg.Height > 0 && msg.Width <= 256 && msg.Height <= 512 {
			cell := image.Pt(msg.Width, msg.Height)
			changed = m.imageOutput.cell != cell
			m.imageOutput.cell = cell
		}
	}
	return changed
}
