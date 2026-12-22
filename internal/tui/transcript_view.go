package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/serverapi"
)

// transcriptView is the viewed session's transcript on screen; it takes the session's items as arguments and never stores them.
type transcriptView struct {
	vp                viewport.Model
	follow            bool
	verbose           bool // ctrl+o: every tool block and rollup renders expanded
	mdDirty           bool
	mdCost            time.Duration // how long the last streaming repaint took, which paces the next tick
	tickArmed         bool
	repaintedThisTurn bool // whether this turn already forced a stray-write repaint

	searching     bool
	searchQuery   string
	searchMatches []int      // content line indices containing the query (for jump nav)
	searchRanges  [][][2]int // per-line display-column match ranges (for highlighting)
	searchIdx     int

	sel          selection
	dragX, dragY int // the pointer's last screen cell during a drag, which can lie past the view
	edgeArmed    bool

	baseLines    []string     // rendered transcript lines before search/selection overlays
	plainLines   []string     // ANSI-stripped visible (truncated) lines, for search/link mapping
	plainFull    []string     // ANSI-stripped untruncated lines, for selection copy
	lineLinks    [][]linkSpan // per-line OSC 8 hyperlink column spans
	lineOwner    []int        // per content line → items index (-1 for blank separators)
	tailStart    int          // first content line of the live tail, which follows the items
	tailRendered []string     // its last render, to skip the repaint when nothing changed
}

const (
	mdTickFloor   = 30 * time.Millisecond
	mdTickCeiling = 250 * time.Millisecond

	edgeScrollInterval = 40 * time.Millisecond
)

func (t *transcriptView) markDirty() { t.mdDirty = true }

func (t *transcriptView) armTick() tea.Cmd {
	if t.tickArmed {
		return nil
	}
	t.tickArmed = true
	return tea.Tick(t.mdTickInterval(), func(time.Time) tea.Msg { return fsBatchTickMsg{} })
}

// mdTickInterval backs off when glamour can't re-render within a tick, or renders would pile up.
func (t transcriptView) mdTickInterval() time.Duration {
	return min(max(mdTickFloor, 3*t.mdCost), mdTickCeiling)
}

func (t *transcriptView) tickDue() bool {
	t.tickArmed = false
	due := t.mdDirty
	t.mdDirty = false
	return due
}

func (t *transcriptView) renderTook(d time.Duration) { t.mdCost = d }

func (t *transcriptView) turnStarted() { t.repaintedThisTurn = false }

func (t *transcriptView) repaintStrayWrites() tea.Cmd {
	if t.repaintedThisTurn {
		return nil
	}
	t.repaintedThisTurn = true
	return clearStrayWrites()
}

func (t *transcriptView) setVerbose(v bool) { t.verbose = v }

// setFollow leaves the bottom pin to the next repaint or layout.
func (t *transcriptView) setFollow(on bool) { t.follow = on }

func (t *transcriptView) jumpToBottom() {
	t.follow = true
	t.vp.GotoBottom()
}

// jumpToTop reports false at the top, where the textarea keeps the key.
func (t *transcriptView) jumpToTop() bool {
	if t.vp.AtTop() {
		return false
	}
	t.follow = false
	t.vp.GotoTop()
	return true
}

func (t *transcriptView) scrollTo(row int) {
	t.follow = false
	t.vp.SetYOffset(row)
}

func (t *transcriptView) wheel(button tea.MouseButton) {
	switch button {
	case tea.MouseWheelUp:
		t.vp.ScrollUp(wheelStep)
		t.follow = false
	case tea.MouseWheelDown:
		t.vp.ScrollDown(wheelStep)
		t.follow = t.vp.AtBottom()
	}
	if t.sel.dragging {
		t.sel.drag(t.dragCell(), t.plainFull)
		t.applyOverlays()
	}
}

// page keeps the chat scrollable behind an overlay, whose arrows drive its own list.
func (t *transcriptView) page(key string) bool {
	switch key {
	case "pgup":
		t.vp.ScrollUp(max(t.vp.Height()/2, 1))
		t.follow = false
	case "pgdown":
		t.vp.ScrollDown(max(t.vp.Height()/2, 1))
		t.follow = t.vp.AtBottom()
	default:
		return false
	}
	return true
}

// scrolledUp reports whether the view left the tail, which shows the jump-to-bottom pill.
func (t transcriptView) scrolledUp() bool {
	return !t.follow && !t.vp.AtBottom()
}

func (t *transcriptView) resize(width, height int) {
	t.vp.SetWidth(width)
	t.vp.SetHeight(height)
}

func (t *transcriptView) settle(frozen bool, off int) {
	switch {
	case frozen:
		// applyOverlays pins the bottom itself; restore the offset so a tick can't unfreeze it.
		t.vp.SetYOffset(off)
	case t.follow:
		t.vp.GotoBottom()
	}
}

func (t *transcriptView) clearSelection() {
	shown := t.sel.shown
	t.sel.clear()
	if shown {
		t.applyOverlays()
	}
}

// press starts a drag on real transcript content: not the footer, nor the padding a short transcript leaves.
func (t *transcriptView) press(x, y int) bool {
	if y >= t.vp.Height() || t.vp.YOffset()+y >= len(t.plainLines) {
		return false
	}
	t.dragX, t.dragY = x, y
	t.sel.press(t.screenToCell(x, y), t.plainFull)
	t.applyOverlays()
	return true
}

// drag returns a tick that keeps scrolling while the pointer holds past the view's top or bottom.
func (t *transcriptView) drag(x, y int) tea.Cmd {
	t.dragX, t.dragY = x, y
	t.sel.drag(t.dragCell(), t.plainFull)
	t.applyOverlays()
	return t.armEdgeScroll()
}

// edgeDir is -1 with the pointer on or above the top row, 1 below the last, while there is more to scroll to.
func (t transcriptView) edgeDir() int {
	switch {
	case t.dragY <= 0 && !t.vp.AtTop():
		return -1
	case t.dragY >= t.vp.Height() && !t.vp.AtBottom():
		return 1
	}
	return 0
}

func (t *transcriptView) armEdgeScroll() tea.Cmd {
	if t.edgeArmed || !t.sel.dragging || t.edgeDir() == 0 {
		return nil
	}
	t.edgeArmed = true
	return tea.Tick(edgeScrollInterval, func(time.Time) tea.Msg { return edgeScrollMsg{} })
}

// edgeScroll moves the view a line toward the held edge and stretches the selection to follow.
func (t *transcriptView) edgeScroll() tea.Cmd {
	t.edgeArmed = false
	if !t.sel.dragging {
		return nil
	}
	switch t.edgeDir() {
	case -1:
		t.vp.ScrollUp(1)
		t.follow = false
	case 1:
		t.vp.ScrollDown(1)
		t.follow = t.vp.AtBottom()
	default:
		return nil
	}
	t.sel.drag(t.dragCell(), t.plainFull)
	t.applyOverlays()
	return t.armEdgeScroll()
}

// dragCell pins a pointer past the view to its edge row: the top row's start, or the bottom row's end.
func (t transcriptView) dragCell() cell {
	switch {
	case t.dragY < 0:
		return t.screenToCell(0, 0)
	case t.dragY >= t.vp.Height():
		c := t.screenToCell(0, t.vp.Height()-1)
		if c.row < len(t.plainFull) {
			c.col = ansi.StringWidth(t.plainFull[c.row])
		}
		return c
	}
	return t.screenToCell(t.dragX, t.dragY)
}

// release ends a drag: a bare click returns its cell, and a drag returns the text it copies.
func (t *transcriptView) release() (click cell, clicked bool, text string) {
	clicked, text = t.sel.release(t.plainFull, false)
	t.applyOverlays()
	if clicked {
		return t.sel.cursor, true, ""
	}
	return cell{}, false, text
}

// rebuild renders every item; tail draws the live tail under the items' rows.
func (t *transcriptView) rebuild(items []transcriptItem, width, lineW int, tail func(itemRows int) []string) {
	lines, owners := renderItemLines(items, width)
	t.tailStart = len(lines)
	t.tailRendered = tail(t.tailStart)
	for range t.tailRendered {
		owners = append(owners, -1)
	}
	lines = append(lines, t.tailRendered...)
	t.lineOwner = owners
	t.baseLines = make([]string, len(lines))
	t.plainLines = make([]string, len(lines))
	t.plainFull = make([]string, len(lines))
	t.lineLinks = make([][]linkSpan, len(lines))
	t.writeContentLines(0, lines, lineW)
	t.refreshSearch()
	t.applyOverlays()
}

// itemRows finds the rows target drew; false while search is up, as its highlights would need a rescan.
func (t transcriptView) itemRows(items []transcriptItem, target transcriptItem) (idx, start, end int, ok bool) {
	if t.searching {
		return 0, 0, 0, false
	}
	idx = slices.Index(items, target)
	if idx < 0 {
		return 0, 0, 0, false
	}
	start = slices.Index(t.lineOwner, idx)
	if start < 0 {
		return 0, 0, 0, false
	}
	end = start
	for end < len(t.lineOwner) && t.lineOwner[end] == idx {
		end++
	}
	return idx, start, end, true
}

// repaintItem re-renders an item in place; false (rebuild) if its height changed or search is up.
func (t *transcriptView) repaintItem(items []transcriptItem, target transcriptItem, width, lineW int) bool {
	_, start, end, ok := t.itemRows(items, target)
	if !ok {
		return false
	}
	rendered := target.render(width)
	if len(rendered) != end-start {
		return false
	}
	t.writeContentLines(start, rendered, lineW)
	t.applyOverlays()
	return true
}

// repaintResizedItem also takes a height change, shifting the rows below it.
func (t *transcriptView) repaintResizedItem(items []transcriptItem, target transcriptItem, width, lineW int) bool {
	idx, start, end, ok := t.itemRows(items, target)
	if !ok {
		return false
	}
	rendered := target.render(width)
	if n := len(rendered); n != end-start {
		t.sel.clear()
		t.baseLines = slices.Replace(t.baseLines, start, end, make([]string, n)...)
		t.plainLines = slices.Replace(t.plainLines, start, end, make([]string, n)...)
		t.plainFull = slices.Replace(t.plainFull, start, end, make([]string, n)...)
		t.lineLinks = slices.Replace(t.lineLinks, start, end, make([][]linkSpan, n)...)
		t.lineOwner = slices.Replace(t.lineOwner, start, end, slices.Repeat([]int{idx}, n)...)
		t.tailStart += n - (end - start)
	}
	t.writeContentLines(start, rendered, lineW)
	t.applyOverlays()
	return true
}

func (t *transcriptView) writeContentLines(start int, rendered []string, lineW int) {
	for i, ln := range rendered {
		t.plainFull[start+i] = ansi.Strip(ln)
		ln = ansi.Truncate(ln, lineW, "…")
		t.baseLines[start+i] = ln
		t.plainLines[start+i] = ansi.Strip(ln)
		t.lineLinks[start+i] = extractLinkSpans(ln)
	}
}

// repaintTail re-renders the live tail in place; false (caller rebuilds) when its height changed.
func (t *transcriptView) repaintTail(lineW int, tail func(itemRows int) []string) bool {
	rows := tail(t.tailStart)
	if len(rows) != len(t.tailRendered) || t.tailStart+len(rows) > len(t.baseLines) {
		return false
	}
	// Under an open search a stale tail is cheaper than a rebuild.
	if len(rows) == 0 || t.searching || slices.Equal(rows, t.tailRendered) {
		return true
	}
	t.tailRendered = rows
	t.writeContentLines(t.tailStart, rows, lineW)
	t.applyOverlays()
	return true
}

// topItem is the item at the top of a scrolled-up view, or -1 while following.
func (t transcriptView) topItem() int {
	for r := t.vp.YOffset(); !t.follow && r < len(t.lineOwner); r++ {
		if t.lineOwner[r] >= 0 {
			return t.lineOwner[r]
		}
	}
	return -1
}

func (t *transcriptView) scrollToItem(idx int) {
	if idx < 0 {
		return
	}
	if row := slices.Index(t.lineOwner, idx); row >= 0 {
		t.vp.SetYOffset(row)
	}
}

// applyOverlays paints search and selection over baseLines, cheap enough for every drag motion.
func (t *transcriptView) applyOverlays() {
	out := make([]string, len(t.baseLines))
	copy(out, t.baseLines)

	if t.searching && t.searchQuery != "" {
		curLine := -1
		if len(t.searchMatches) > 0 {
			curLine = t.searchMatches[t.searchIdx]
		}
		for i := range out {
			if i < len(t.searchRanges) && len(t.searchRanges[i]) > 0 {
				on := underlineOn
				if i == curLine {
					on = reverseOn
				}
				out[i] = highlightRanges(out[i], t.searchRanges[i], on, false)
			}
		}
	}

	// A finished selection whose text no longer matches its rows was rewrapped, so drop it; mid-drag its text is unset.
	if t.sel.shown && !t.sel.dragging && t.selectionText(t.sel.anchor, t.sel.cursor) != t.sel.text {
		t.sel.shown = false
	}

	if t.sel.shown {
		paintSelection(out, t.sel.anchor, t.sel.cursor, 0, reverseOn, func(row int) int {
			return ansi.StringWidth(t.plainLines[row])
		})
	}

	t.vp.SetContent(strings.Join(out, "\n"))
	if t.follow {
		t.vp.GotoBottom()
	}
}

// stickyHeader returns the user message to pin over the view and the content line it starts on.
func (t transcriptView) stickyHeader(items []transcriptItem, width int) (line string, anchor int) {
	off := t.vp.YOffset()
	owners := t.lineOwner
	if off <= 0 || len(owners) == 0 {
		return "", -1
	}
	// No pin while any row of the anchoring message is still on screen.
	for i := min(off, len(owners)-1); i >= 0; i-- {
		owner := owners[i]
		if owner < 0 || owner >= len(items) {
			continue
		}
		sh, ok := items[owner].(stickyHeaderer)
		if !ok {
			continue
		}
		last := i
		for last+1 < len(owners) && owners[last+1] == owner {
			last++
		}
		if last >= off {
			return "", -1
		}
		first := i
		for first > 0 && owners[first-1] == owner {
			first--
		}
		return sh.stickyLine(width), first
	}
	return "", -1
}

func (t transcriptView) itemAt(row int, items []transcriptItem) (idx, offset int, ok bool) {
	if row < 0 || row >= len(t.lineOwner) {
		return 0, 0, false
	}
	idx = t.lineOwner[row]
	if idx < 0 || idx >= len(items) {
		return 0, 0, false
	}
	start := row
	for start > 0 && t.lineOwner[start-1] == idx {
		start--
	}
	return idx, row - start, true
}

func (t transcriptView) collapsibleAt(row int, items []transcriptItem, width int) (collapsibleBlock, blockRef, bool) {
	idx, offset, ok := t.itemAt(row, items)
	if !ok {
		return nil, blockRef{}, false
	}
	base := callsBefore(items, idx)
	// A run draws sub-blocks, so resolve the member under the row; a closed run's gutter belongs to its line.
	if g, ok := items[idx].(*toolGroupItem); ok {
		if k := g.memberAt(offset); k >= 0 && !g.collapsed {
			if !onToggle(g.tools[k], offset-g.memberStart(offset), width) {
				return nil, blockRef{}, false
			}
			return g.tools[k], blockRef{ordinal: base + k}, true
		}
		return g, blockRef{ordinal: base, run: true}, true
	}
	// A block with nothing behind it, like a notice with no report, lets the click fall through.
	if b, ok := items[idx].(collapsibleBlock); ok && b.canCollapse(width) && onToggle(b, offset, width) {
		return b, blockRef{ordinal: base}, true
	}
	return nil, blockRef{}, false
}

// hover lifts the running call under screen row y in a closed run's gutter, returning the runs to repaint.
func (t transcriptView) hover(y int, items []transcriptItem) []transcriptItem {
	var run *toolGroupItem
	var call *toolItem
	if idx, offset, ok := t.itemAt(t.vp.YOffset()+y, items); ok && y >= 0 && y < t.vp.Height() {
		if g, isRun := items[idx].(*toolGroupItem); isRun && g.collapsed {
			if k := g.memberAt(offset); k >= 0 {
				run, call = g, g.tools[k]
			}
		}
	}
	var changed []transcriptItem
	for _, it := range items {
		if g, ok := it.(*toolGroupItem); ok && g.lifted != nil && g != run {
			g.lifted = nil
			changed = append(changed, g)
		}
	}
	if run != nil && run.lifted != call {
		run.lifted = call
		changed = append(changed, run)
	}
	return changed
}

// headerRower reports how many rows a block's header wraps over; a block without it has one.
type headerRower interface{ headerRows(width int) int }

// onToggle keeps an open block's body selectable: anywhere opens a closed block, only the header closes it.
func onToggle(b collapsibleBlock, offset, width int) bool {
	if b.isCollapsed() {
		return true
	}
	rows := 1
	if h, ok := b.(headerRower); ok {
		rows = h.headerRows(width)
	}
	return offset < rows
}

func (t transcriptView) linkAt(c cell) string {
	if c.row < 0 || c.row >= len(t.lineLinks) {
		return ""
	}
	for _, sp := range t.lineLinks[c.row] {
		if c.col >= sp.start && c.col < sp.end {
			return sp.url
		}
	}
	return ""
}

// screenToCell relies on the transcript filling the top rows, so only YOffset shifts a row.
func (t transcriptView) screenToCell(x, y int) cell {
	row := max(t.vp.YOffset()+y, 0)
	if n := len(t.plainLines); n > 0 && row >= n {
		row = n - 1
	}
	return cell{row: row, col: max(x, 0)}
}

// selectionText reads plainFull so a line wider than the terminal copies whole, not truncated.
func (t transcriptView) selectionText(a, b cell) string {
	return selectionTextLines(t.plainFull, a, b)
}

func (t *transcriptView) openSearch() {
	t.searching = true
	t.searchQuery = ""
	t.searchMatches = nil
	t.searchIdx = 0
}

func (t *transcriptView) closeSearch() {
	t.searching = false
	t.searchQuery = ""
	t.searchMatches = nil
	t.searchIdx = 0
	t.applyOverlays()
}

func (t *transcriptView) handleSearchKey(msg tea.KeyPressMsg) {
	switch {
	case key.Matches(msg, searchKeys.close):
		t.closeSearch()
		return
	case key.Matches(msg, searchKeys.next):
		if len(t.searchMatches) > 0 {
			t.searchIdx = (t.searchIdx + 1) % len(t.searchMatches)
			t.applyOverlays()
			t.gotoSearchMatch()
		}
		return
	case key.Matches(msg, searchKeys.prev):
		if len(t.searchMatches) > 0 {
			t.searchIdx = (t.searchIdx - 1 + len(t.searchMatches)) % len(t.searchMatches)
			t.applyOverlays()
			t.gotoSearchMatch()
		}
		return
	case key.Matches(msg, searchKeys.back):
		if t.searchQuery != "" {
			// Delete a whole rune, not a byte, so a multibyte query stays valid UTF-8.
			_, size := utf8.DecodeLastRuneInString(t.searchQuery)
			t.searchQuery = t.searchQuery[:len(t.searchQuery)-size]
			t.refreshSearch()
			t.applyOverlays()
			t.gotoSearchMatch()
		}
		return
	}
	// Synthetic key events leave Text empty, so fall back to a single-rune key string.
	typed := msg.Text
	if typed == "" {
		if s := msg.String(); utf8.RuneCountInString(s) == 1 {
			typed = s
		}
	}
	t.typeSearch(typed)
}

// pasteSearch takes a paste's first line, since a match never spans two, made safe to draw in the footer.
func (t *transcriptView) pasteSearch(text string) {
	line, _, _ := strings.Cut(strings.Trim(serverapi.NormalizeNewlines(text), "\n"), "\n")
	t.typeSearch(sanitizeLabel(line))
}

func (t *transcriptView) typeSearch(text string) {
	if text == "" {
		return
	}
	t.searchQuery += text
	t.refreshSearch()
	t.applyOverlays()
	t.gotoSearchMatch()
}

// refreshSearch collects match lines and highlight ranges in one pass so the two never diverge.
func (t *transcriptView) refreshSearch() {
	if !t.searching || t.searchQuery == "" {
		t.searchMatches = nil
		t.searchRanges = nil
		t.searchIdx = 0
		return
	}
	lq := strings.ToLower(t.searchQuery)
	matches := t.searchMatches[:0]
	ranges := make([][][2]int, len(t.plainLines))
	for i, ln := range t.plainLines {
		if r := matchRanges(ln, lq); len(r) > 0 {
			ranges[i] = r
			matches = append(matches, i)
		}
	}
	t.searchMatches = matches
	t.searchRanges = ranges
	if t.searchIdx >= len(t.searchMatches) {
		t.searchIdx = 0
	}
}

func (t *transcriptView) gotoSearchMatch() {
	if len(t.searchMatches) == 0 {
		return
	}
	t.follow = false
	t.vp.SetYOffset(t.searchMatches[t.searchIdx])
}

func (t transcriptView) searchBarView() string {
	pos := ""
	if len(t.searchMatches) > 0 {
		pos = fmt.Sprintf(" (%d/%d)", t.searchIdx+1, len(t.searchMatches))
	} else if t.searchQuery != "" {
		pos = " (no matches)"
	}
	return slashCmdStyle.Render("search: ") + t.searchQuery + dimStyle.Render(pos+"  ↑/↓ next · esc close") + "\n"
}
