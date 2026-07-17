package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// pickerRow is one display line in a scrollable list: a non-selectable header
// (header non-empty) or a selectable item at itemIdx into the caller's filtered
// item slice.
type pickerRow struct {
	header  string
	itemIdx int
}

// picker holds shared state for a scrollable, optionally-grouped list: the
// selection cursor (an index into the caller's filtered items), a stable scroll
// window, the type-ahead filter text, and the derived display rows. The caller
// owns the item data and per-row rendering.
type picker struct {
	rows   []pickerRow
	cursor int
	scroll int
	filter string
	count  int
}

// setRows rebuilds display rows for count items. headerAt returns item i's group
// header, or "" for none, so a flat list (headerAt always "") gets one row per
// item and no headers.
func (p *picker) setRows(count int, headerAt func(i int) string) {
	rows := make([]pickerRow, 0, count)
	last := ""
	for i := range count {
		if h := headerAt(i); h != last {
			if h != "" {
				rows = append(rows, pickerRow{header: h})
			}
			last = h
		}
		rows = append(rows, pickerRow{itemIdx: i})
	}
	p.rows = rows
	p.count = count
	if p.cursor >= count || p.cursor < 0 {
		p.cursor = 0
	}
}

func (p *picker) moveUp() {
	if p.cursor > 0 {
		p.cursor--
	}
}

func (p *picker) moveDown() {
	if p.cursor < p.count-1 {
		p.cursor++
	}
}

// page moves the cursor by one screenful on pgup/pgdn, clamps it into range,
// and keeps it visible, reporting whether the key was a page key. maxVisible is
// the list's visible row budget.
func (p *picker) page(key string, maxVisible int) bool {
	switch key {
	case "pgup":
		p.cursor -= maxVisible
	case "pgdown":
		p.cursor += maxVisible
	default:
		return false
	}
	if p.cursor > p.count-1 {
		p.cursor = p.count - 1
	}
	if p.cursor < 0 {
		p.cursor = 0
	}
	p.followCursor(maxVisible)
	return true
}

// setFilter stores the type-ahead text and resets to the top of the narrowed
// list so the best matches are immediately in view. The caller re-runs its own
// filter predicate and setRows afterward.
func (p *picker) setFilter(s string) {
	p.filter = s
	p.cursor = 0
	p.scroll = 0
}

// layout is the visible window over the rows plus the count of items scrolled
// off the top, shared by render and click-mapping so they agree.
func (p picker) layout(maxVisible int) (start, end, moreAbove int) {
	n := len(p.rows)
	start = p.scroll
	if maxTop := max(0, n-maxVisible); start > maxTop {
		start = maxTop
	}
	if start < 0 {
		start = 0
	}
	end = min(start+maxVisible, n)
	return start, end, itemsBefore(p.rows, start)
}

// followCursor nudges scroll the minimum needed to keep the selected row on
// screen, keeping a header directly above the top row visible.
func (p *picker) followCursor(maxVisible int) {
	n := len(p.rows)
	row := cursorDisplayRow(p.rows, p.cursor)
	if row < p.scroll {
		p.scroll = row
		if p.scroll > 0 && p.rows[p.scroll-1].header != "" {
			p.scroll--
		}
	} else if row >= p.scroll+maxVisible {
		p.scroll = row - maxVisible + 1
	}
	if maxTop := max(0, n-maxVisible); p.scroll > maxTop {
		p.scroll = maxTop
	}
	if p.scroll < 0 {
		p.scroll = 0
	}
}

// clampCursorToWindow moves the cursor to the nearest visible item after the
// view scrolled away from it, so Enter/click always act on a visible row.
func (p *picker) clampCursorToWindow(maxVisible int) {
	start, end, _ := p.layout(maxVisible)
	row := cursorDisplayRow(p.rows, p.cursor)
	if row >= start && row < end {
		return
	}
	if row < start {
		for i := start; i < end; i++ {
			if p.rows[i].header == "" {
				p.cursor = p.rows[i].itemIdx
				break
			}
		}
		return
	}
	for i := end - 1; i >= start; i-- {
		if p.rows[i].header == "" {
			p.cursor = p.rows[i].itemIdx
			break
		}
	}
}

// drawnRows are the rows actually painted: rows[start:end] with the current
// group's header pinned to the top when the window opens mid-group.
func (p picker) drawnRows(start, end int) []pickerRow {
	rows := p.rows[start:end]
	if start > 0 && len(rows) > 0 && rows[0].header == "" {
		if h := groupHeaderAt(p.rows, start); h != "" {
			return append([]pickerRow{{header: h}}, rows...)
		}
	}
	return rows
}

// rowAtY maps a screen row to the item drawn there. firstRowY is the screen row
// where content starts (the "more above" hint line if present, else the first
// row); a click on a header or outside the window returns ok=false.
func (p picker) rowAtY(y, firstRowY, maxVisible int) (int, bool) {
	start, end, moreAbove := p.layout(maxVisible)
	if moreAbove > 0 {
		firstRowY++
	}
	return rowAtClick(y, firstRowY, p.drawnRows(start, end))
}

// writeRows renders the visible window: the "more above" hint, each header (via
// renderHeader) and item (via renderItem, told whether it is the cursor row),
// then the "more below" hint. The caller handles the empty-list message.
func (p picker) writeRows(b *strings.Builder, maxVisible, width int, renderItem func(itemIdx int, selected bool) string, renderHeader func(h string) string) {
	start, end, moreAbove := p.layout(maxVisible)
	if moreAbove > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("  ↑ %d more", moreAbove)) + "\n")
	}
	for _, r := range p.drawnRows(start, end) {
		if r.header != "" {
			b.WriteString(oneLine(renderHeader(r.header), width) + "\n")
			continue
		}
		b.WriteString(oneLine(renderItem(r.itemIdx, r.itemIdx == p.cursor), width) + "\n")
	}
	if moreBelow := itemsAfter(p.rows, end); moreBelow > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("  ↓ %d more", moreBelow)) + "\n")
	}
}

// oneLine collapses any newlines in a rendered row to spaces and truncates it to
// width, so a row is always exactly one screen line. A multi-line value (a
// session preview built from a multi-line message) would otherwise wrap and
// throw off the click/hover row mapping, which counts one screen row per item.
func oneLine(s string, width int) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", " "), "\n", " ")
		s = strings.ReplaceAll(s, "\r", " ")
	}
	if width > 0 {
		s = ansi.Truncate(s, width, "…")
	}
	return s
}

// groupHeaderAt returns the header governing rows[i], scanning backward from i
// to the nearest header row.
func groupHeaderAt(rows []pickerRow, i int) string {
	for j := i; j >= 0 && j < len(rows); j-- {
		if rows[j].header != "" {
			return rows[j].header
		}
	}
	return ""
}

// cursorDisplayRow returns the index in rows of the item row whose itemIdx is
// cursor, or 0 if none.
func cursorDisplayRow(rows []pickerRow, cursor int) int {
	for i, r := range rows {
		if r.header == "" && r.itemIdx == cursor {
			return i
		}
	}
	return 0
}

func countProviders(rows []pickerRow) int {
	n := 0
	for _, r := range rows {
		if r.header != "" {
			n++
		}
	}
	return n
}

func itemsBefore(rows []pickerRow, start int) int {
	n := 0
	for i := 0; i < start && i < len(rows); i++ {
		if rows[i].header == "" {
			n++
		}
	}
	return n
}

func itemsAfter(rows []pickerRow, end int) int {
	n := 0
	for i := end; i < len(rows); i++ {
		if rows[i].header == "" {
			n++
		}
	}
	return n
}

// rowAtClick maps a screen row to a selectable picker row. y is the click's row,
// firstRowY the screen row of visible[0], and visible the rows currently drawn.
// A click on a header row or outside the drawn range returns ok=false.
func rowAtClick(y, firstRowY int, visible []pickerRow) (itemIdx int, ok bool) {
	offset := y - firstRowY
	if offset < 0 || offset >= len(visible) {
		return 0, false
	}
	r := visible[offset]
	if r.header != "" {
		return 0, false
	}
	return r.itemIdx, true
}
