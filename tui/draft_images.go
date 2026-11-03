package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func (m FSModel) footerWithImages(header, input, tail string) footerLayout {
	footer := footerLayout{text: header + input + tail, inputTop: strings.Count(header, "\n")}
	atts := m.composer.referencedImages(m.composer.value())
	budget := m.height - lipgloss.Height(footer.text) - 3
	if len(atts) == 0 || budget < 1 || m.width < 8 {
		return footer
	}
	const gap = 2
	tileWidth := min(24, m.width-4)
	capacity := max(m.width/(tileWidth+gap), 1)
	focused := 0
	for i, att := range atts {
		if att.Placeholder == m.composer.imageFocus {
			focused = i
			break
		}
	}
	first := focused / capacity * capacity
	last := min(first+capacity, len(atts))
	navigation := ""
	if len(atts) > capacity {
		footer.nextImage = atts[last%len(atts)].Placeholder
		if budget > 1 {
			navigation = dimStyle.Render(ansi.Truncate(fmt.Sprintf("  %d–%d of %d · alt+i for more", first+1, last, len(atts)), m.width, "…")) + "\n"
			budget--
		}
	}
	var strip strings.Builder
	rows, col, x := 0, 0, 2
	for _, att := range atts[first:last] {
		label := ansi.Truncate(att.Placeholder, tileWidth, "…")
		width, left := ansi.StringWidth(label), x
		strip.WriteString(strings.Repeat(" ", left-col) + dimStyle.Render(label))
		col, x = left+width, left+width+gap
		if m.imageOutput == nil || att.preview == nil {
			continue
		}
		protocol, cell := m.imageOutput.geometry()
		if protocol == graphicsNone {
			continue
		}
		pixels, cols, height := imageSize(att.preview.bitmap, cell, tileWidth, min(5, budget-1))
		if height > 0 {
			footer.images = append(footer.images, imagePlacement{
				item: att.preview, x: left, y: footer.inputTop + 1,
				rows: height, pixels: pixels, cols: cols, cellHeight: cell.Y,
			})
			rows = max(rows, height)
			x = left + max(width, cols) + gap
		}
	}
	strip.WriteString("\n")
	for row := range rows {
		col := 0
		for _, p := range footer.images {
			if row < p.rows && p.x >= col {
				strip.WriteString(strings.Repeat(" ", p.x-col) + imageCells(p.item, p.pixels, row, min(p.cols, m.width-p.x)))
				col = min(p.x+p.cols, m.width)
			}
		}
		strip.WriteString(strings.Repeat(" ", max(0, m.width-col)) + "\n")
	}
	strip.WriteString(navigation)
	footer.text = header + strip.String() + input + tail
	footer.inputTop += strings.Count(strip.String(), "\n")
	return footer
}
