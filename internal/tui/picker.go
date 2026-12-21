package tui

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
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
	// moved notes a navigation key since the list opened, for a type-ahead whose enter is otherwise the input's.
	moved bool
	// search backs the type-ahead filter; palette/@ pickers leave it nil.
	search *textinput.Model
	count  int

	// Zone/focus navigation. Zones are laid out [search?][controls...][list] and
	// focus is the active zone index. A search box takes zone 0; controlCount is
	// the number of control zones between it and the list. A plain search+list
	// picker has no controls; the resume picker adds two (scope, sort).
	controlCount int
	focus        int

	// rowHeight gives an item's height in screen lines; nil means one line each.
	// An extending picker sets it so comfy/expanded rows can span several lines
	// while the windowing and click hit-testing below stay correct.
	rowHeight func(itemIdx int) int
}

// newPickerWithSearch builds a picker whose first zone is a search box, with
// controlCount control zones between it and the list, opened focused on the list.
func newPickerWithSearch(controlCount int) picker {
	search := newSearchInput()
	p := picker{controlCount: controlCount, search: &search}
	p.focus = p.listZone()
	return p
}

// baseTextInput builds a text field with the composer's readline editing.
func baseTextInput() textinput.Model {
	ti := textinput.New()
	ti.SetVirtualCursor(true)
	styles := textinput.DefaultStyles(mdDark)
	styles.Cursor.Blink = false // match the composer, whose cursor never actually blinks
	styles.Focused.Prompt = lipgloss.NewStyle()
	styles.Blurred.Prompt = lipgloss.NewStyle()
	styles.Focused.Placeholder, styles.Blurred.Placeholder = dimStyle, dimStyle
	styles.Focused.Suggestion, styles.Blurred.Suggestion = dimStyle, dimStyle
	styles.Blurred.Text = dimStyle
	styles.Cursor.Color = nil
	ti.SetStyles(styles)
	ti.Focus()
	return ti
}

// newSearchInput builds the picker search field; the placeholder is set per
// picker at render time by searchField.
func newSearchInput() textinput.Model {
	ti := baseTextInput()
	ti.Prompt = "⌕ "
	return ti
}

// newNumberInput builds the numeric settings field; the key handler enforces digit-only entry.
func newNumberInput(charLimit int) textinput.Model {
	ti := baseTextInput()
	ti.Prompt = ""
	ti.CharLimit = charLimit
	return ti
}

// normalizeRuneKey copies a printable rune into Text so textinput will insert it;
// some terminals and most test key messages set only Code.
func normalizeRuneKey(msg tea.KeyPressMsg) tea.KeyPressMsg {
	if msg.Text == "" && msg.Mod == 0 {
		if r := typedRune(msg); r != "" {
			msg.Text = r
		}
	}
	return msg
}

// typedRune is the one character a key press types, from its Text or a one-rune String.
func typedRune(msg tea.KeyPressMsg) string {
	if msg.Text != "" {
		return msg.Text
	}
	if s := msg.String(); utf8.RuneCountInString(s) == 1 {
		return s
	}
	return ""
}

func (p picker) query() string {
	if p.search == nil {
		return ""
	}
	return p.search.Value()
}

// editSearch applies a key to the search field, resetting to the top and
// returning true when the text changed so the caller can re-filter.
func (p *picker) editSearch(msg tea.KeyPressMsg) bool {
	if p.search == nil {
		return false
	}
	before := p.search.Value()
	*p.search, _ = p.search.Update(normalizeRuneKey(msg))
	if p.search.Value() == before {
		return false
	}
	p.resetTop()
	return true
}

// searchField renders the bordered search box, focused (live field with cursor)
// or blurred (dimmed value, or placeholder when empty).
func searchField(focused bool, ti *textinput.Model, placeholder string, width int) string {
	ti.Placeholder = placeholder
	if focused {
		ti.SetWidth(max(width-lipgloss.Width(ti.Prompt), 1))
		return searchBoxFocusedStyle.Width(width).Render(ti.View())
	}
	content := ti.Prompt
	if v := ti.Value(); v != "" {
		content += dimStyle.Render(v)
	} else {
		content += dimStyle.Render(placeholder)
	}
	return searchBoxStyle.Width(width).Render(content)
}

// searchFieldHeight is the box's height (border + one line), constant regardless of content.
func searchFieldHeight() int {
	return lipgloss.Height(searchBoxStyle.Render(""))
}

func (p picker) firstControlZone() int {
	if p.search != nil {
		return 1
	}
	return 0
}

func (p picker) listZone() int { return p.firstControlZone() + p.controlCount }

func (p picker) zoneCount() int { return p.listZone() + 1 }

func (p picker) onSearch() bool { return p.search != nil && p.focus == 0 }

func (p picker) onList() bool { return p.focus == p.listZone() }

// controlIndex is the focused control's 0-based index, or -1 when a control is
// not focused.
func (p picker) controlIndex() int {
	if p.focus >= p.firstControlZone() && p.focus < p.listZone() {
		return p.focus - p.firstControlZone()
	}
	return -1
}

// focusUp moves focus toward the search box: within the list it steps the cursor
// up, and at the list's top edge (or from a control) it jumps to the search box.
func (p *picker) focusUp(maxVisible int) {
	switch {
	case p.onSearch():
		return
	case p.onList() && p.cursor > 0:
		p.moveUp()
	case p.search != nil:
		p.focus = 0
	}
	p.followCursor(maxVisible)
}

// focusDown moves focus toward the list: from the search box or a control it
// jumps to the list, and within the list it steps the cursor down.
func (p *picker) focusDown(maxVisible int) {
	if p.onList() {
		p.moveDown()
	} else {
		p.focus = p.listZone()
	}
	p.followCursor(maxVisible)
}

// cycleFocus advances the focused zone (Tab), wrapping; back steps in reverse
// (Shift+Tab).
func (p *picker) cycleFocus(back bool) {
	n := p.zoneCount()
	if back {
		p.focus = (p.focus + n - 1) % n
		return
	}
	p.focus = (p.focus + 1) % n
}

// lineSpan is a row's height in screen lines (headers are always one).
func (p picker) lineSpan(r pickerRow) int {
	if r.header != "" || p.rowHeight == nil {
		return 1
	}
	if h := p.rowHeight(r.itemIdx); h > 1 {
		return h
	}
	return 1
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

// positionLabel is a compact "N / M · P%" cursor-position indicator.
func (p picker) positionLabel() string {
	if p.count == 0 {
		return ""
	}
	pct := 0
	if p.count > 1 {
		pct = p.cursor * 100 / (p.count - 1)
	}
	return fmt.Sprintf("%d / %d · %d%%", p.cursor+1, p.count, pct)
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

// pickerNav tunes the shared list keys to one picker.
type pickerNav struct {
	budget   int // visible rows, for focus movement and followCursor
	pageStep int // cursor step for pgup/pgdn; the budget when zero
}

// pickerAction is what navigate leaves to the picker's owner.
type pickerAction int

const (
	pickerNone pickerAction = iota
	pickerRefilter
	pickerToggle // ←/→ on a focused control
	pickerActivate
	pickerDismiss
)

// navigate runs a key through the shared zone navigation and search box.
func (p *picker) navigate(msg tea.KeyPressMsg, nav pickerNav) pickerAction {
	step := nav.pageStep
	if step == 0 {
		step = nav.budget
	}
	switch {
	case key.Matches(msg, pickerKeys.page):
		p.page(msg.String(), step)
		p.focus = p.listZone()
		return pickerNone
	case key.Matches(msg, pickerKeys.dismiss):
		if p.query() == "" {
			return pickerDismiss
		}
		p.setQuery("")
		return pickerRefilter
	case key.Matches(msg, pickerKeys.up):
		p.focusUp(nav.budget)
		return pickerNone
	case key.Matches(msg, pickerKeys.down):
		p.focusDown(nav.budget)
		return pickerNone
	case p.controlIndex() >= 0 && key.Matches(msg, pickerKeys.toggle):
		return pickerToggle
	case key.Matches(msg, pickerKeys.confirm):
		if p.onSearch() {
			p.focusDown(nav.budget)
			return pickerNone
		}
		return pickerActivate
	}
	// The search box owns text editing: full readline motion when it is focused,
	// and type/backspace anywhere else so typing filters without leaving the list.
	if (p.onSearch() || isSearchEditKey(msg)) && p.editSearch(msg) {
		return pickerRefilter
	}
	return pickerNone
}

// isSearchEditKey reports whether a key edits the search box while another zone
// is focused — a printable rune or backspace, keeping type-anywhere-to-filter.
func isSearchEditKey(msg tea.KeyPressMsg) bool {
	return typedRune(msg) != "" || msg.String() == "backspace"
}

// setQuery replaces the search text (cursor to end) and resets to the top; the
// caller re-runs its own filter predicate and setRows afterward.
func (p *picker) setQuery(s string) {
	p.search.SetValue(s)
	p.search.CursorEnd()
	p.resetTop()
}

func (p *picker) resetTop() {
	p.cursor = 0
	p.scroll = 0
	p.moved = false
}

// pickerRowBudget caps how many screen lines a footer picker's list may occupy
// so the transcript above it keeps some room. reserve accounts for the panel
// chrome (header, search box, hints) framing the list.
func pickerRowBudget(height, reserve int) int {
	if height <= 0 {
		return 12
	}
	return max(min(height-reserve, 15), 3)
}

// layout is the visible window over the rows plus the count of items scrolled
// off the top, shared by render and click-mapping so they agree.
func (p picker) layout(maxVisible int) (start, end, moreAbove int) {
	n := len(p.rows)
	if maxVisible < 1 {
		maxVisible = 1
	}
	start = min(max(p.scroll, 0), p.maxScrollRow(maxVisible))
	// Fill the window a row at a time; always show at least the first row.
	end, lines := start, 0
	for end < n {
		h := p.lineSpan(p.rows[end])
		if lines+h > maxVisible && end > start {
			break
		}
		lines += h
		end++
	}
	return start, end, itemsBefore(p.rows, start)
}

// maxScrollRow is the furthest row we may scroll to: the smallest start whose
// rows still fill the window, so the last screen isn't left half-empty.
func (p picker) maxScrollRow(maxVisible int) int {
	used := 0
	for i, r := range slices.Backward(p.rows) {
		if used+p.lineSpan(r) > maxVisible {
			return i + 1
		}
		used += p.lineSpan(r)
	}
	return 0
}

// followCursor nudges scroll the minimum needed to keep the selected row on
// screen, keeping a header directly above the top row visible.
func (p *picker) followCursor(maxVisible int) {
	if maxVisible < 1 {
		maxVisible = 1
	}
	row := cursorDisplayRow(p.rows, p.cursor)
	if row < p.scroll {
		p.scroll = row
		if p.scroll > 0 && p.rows[p.scroll-1].header != "" {
			p.scroll--
		}
	} else {
		// Advance until the cursor row's last line fits within the window.
		for p.scroll < row {
			lines := 0
			for i := p.scroll; i <= row; i++ {
				lines += p.lineSpan(p.rows[i])
			}
			if lines <= maxVisible {
				break
			}
			p.scroll++
		}
	}
	if maxTop := p.maxScrollRow(maxVisible); p.scroll > maxTop {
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
	cur := firstRowY
	for _, r := range p.drawnRows(start, end) {
		h := p.lineSpan(r)
		if y >= cur && y < cur+h {
			if r.header != "" {
				return 0, false
			}
			return r.itemIdx, true
		}
		cur += h
	}
	return 0, false
}

// listMouse wheels the window, hovers and clicks rows at a surface row; a wheel above it isn't taken.
func (p *picker) listMouse(msg tea.MouseMsg, row, firstRow, maxVisible int) (clicked, took bool) {
	switch e := msg.(type) {
	case tea.MouseWheelMsg:
		if row < 0 {
			return false, false
		}
		switch e.Mouse().Button {
		case tea.MouseWheelUp:
			p.scroll = max(p.scroll-1, 0)
		case tea.MouseWheelDown:
			p.scroll = min(p.scroll+1, p.maxScrollRow(maxVisible))
		}
		p.clampCursorToWindow(maxVisible)
	case tea.MouseMotionMsg:
		if idx, hit := p.rowAtY(row, firstRow, maxVisible); hit {
			p.cursor = idx
			p.focus = p.listZone()
		}
	case tea.MouseClickMsg:
		if idx, hit := p.rowAtY(row, firstRow, maxVisible); hit && e.Mouse().Button == tea.MouseLeft {
			p.cursor = idx
			p.focus = p.listZone()
			return true, true
		}
	}
	return false, true
}

// writeRows renders the visible window: the "more above" hint, each header (via
// renderHeader) and item (via renderItem, told whether it is the cursor row),
// then the "more below" hint. The caller handles the empty-list message.
func (p picker) writeRows(b *strings.Builder, maxVisible, width int, renderItem func(itemIdx int, selected bool) string, renderHeader func(h string) string) {
	start, end, moreAbove := p.layout(maxVisible)
	if moreAbove > 0 {
		b.WriteString(moreAboveLine(moreAbove))
	}
	for _, r := range p.drawnRows(start, end) {
		if r.header != "" {
			b.WriteString(oneLine(renderHeader(r.header), width) + "\n")
			continue
		}
		row := renderItem(r.itemIdx, r.itemIdx == p.cursor)
		if p.lineSpan(r) > 1 {
			// Keep a tall row's newlines so it occupies exactly lineSpan lines,
			// which rowAtY relies on.
			b.WriteString(truncateLines(row, width) + "\n")
		} else {
			b.WriteString(oneLine(row, width) + "\n")
		}
	}
	if moreBelow := itemsAfter(p.rows, end); moreBelow > 0 {
		b.WriteString(moreBelowLine(moreBelow))
	}
}

// typeaheadRows is the shared shape of the composer's type-ahead lists (the
// slash palette, the @ file picker, the : emoji picker): a flat, windowed list
// drawn above the input. renderItem draws one row and is told whether it is the
// cursor row; an empty list renders nothing.
func typeaheadRows(count int, p *picker, maxRows, width int, renderItem func(itemIdx int, selected bool) string) string {
	if count == 0 {
		return ""
	}
	p.setRows(count, func(int) string { return "" })
	var b strings.Builder
	p.writeRows(&b, maxRows, width, renderItem, nil)
	return b.String()
}

// typeaheadMarker is a row's cursor marker, or the blank stand-in that keeps
// unselected rows aligned under it.
func typeaheadMarker(selected bool, style lipgloss.Style) string {
	if selected {
		return "  " + style.Render(pickerPointer)
	}
	return "    "
}

// typeaheadStyle is a row's style in the list's accent color (empty for the
// terminal's own foreground), bold on the cursor row.
func typeaheadStyle(selected bool, color string) lipgloss.Style {
	s := lipgloss.NewStyle()
	if color != "" {
		s = s.Foreground(lipgloss.Color(color))
	}
	if selected {
		return s.Bold(true)
	}
	return s
}

// navKey applies a list-navigation key to a type-ahead list holding count items,
// reporting whether it consumed the key. Rows are rebuilt first so the cursor
// stays in range even for the keys it leaves to the caller.
func (p *picker) navKey(key string, count, maxRows int) bool {
	p.setRows(count, func(int) string { return "" })
	switch key {
	case "up", "ctrl+p":
		p.moveUp()
	case "down", "ctrl+n":
		p.moveDown()
	case "pgup":
		p.cursor = max(p.cursor-p.pageItems(-1, maxRows), 0)
	case "pgdown":
		p.cursor = max(min(p.cursor+p.pageItems(1, maxRows), p.count-1), 0)
	default:
		return false
	}
	p.moved = true
	p.followCursor(maxRows)
	return true
}

// pageItems counts the items from the cursor, going in dir, that fill maxVisible lines, so a page of wrapped rows skips none.
func (p picker) pageItems(dir, maxVisible int) int {
	n, lines := 0, 0
	for i := p.cursor; i >= 0 && i < p.count; i += dir {
		if lines += p.lineSpan(pickerRow{itemIdx: i}); lines > maxVisible {
			break
		}
		n++
	}
	return max(n, 1)
}

// moreAboveLine and moreBelowLine sit under a list's row text, past the marker column.
func moreAboveLine(n int) string { return "  " + scrollMarker("↑", n) }

func moreBelowLine(n int) string { return "  " + scrollMarker("↓", n) }

func scrollMarker(arrow string, n int) string {
	return dimStyle.Render(fmt.Sprintf("%s %d more", arrow, n)) + "\n"
}

// visibleWindow keeps the cursor inside budget rows, mirroring picker.followCursor.
func visibleWindow(n, cursor, budget int) (start, end int) {
	if budget < 1 {
		budget = 1
	}
	if n <= budget {
		return 0, n
	}
	start = max(cursor-budget/2, 0)
	end = start + budget
	if end > n {
		end = n
		start = end - budget
	}
	return start, end
}

// lineScroll scrolls text taller than its rows a line at a time, bounded by the last window drawn.
type lineScroll struct {
	offset int
	limit  int
}

func (s *lineScroll) move(delta int) {
	s.offset = min(max(s.offset+delta, 0), s.limit)
	// The ↑ marker takes the row of the one line offset 1 hides, so stopping there would show nothing new.
	if s.offset == 1 {
		s.offset += delta
	}
}

// window draws text's lines from the offset in rows lines, the ↑ and ↓ markers among them.
func (s *lineScroll) window(text string, rows int) string {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	rows = max(rows, 2)
	if len(lines) <= rows {
		s.offset, s.limit = 0, 0
		return text
	}
	// The last window has no ↓ marker, so it holds one line more than the ones above it.
	s.limit = len(lines) - rows + 1
	s.offset = min(s.offset, s.limit)
	start, end := s.offset, s.offset+rows
	var b strings.Builder
	if start > 0 {
		b.WriteString(scrollMarker("↑", start))
		end--
	}
	if end < len(lines) {
		end--
	}
	for _, ln := range lines[start:end] {
		b.WriteString(ln + "\n")
	}
	if end < len(lines) {
		b.WriteString(scrollMarker("↓", len(lines)-end))
	}
	return b.String()
}

// truncateLines truncates each line of a multi-line row, preserving its newlines
// (and thus its line count).
func truncateLines(s string, width int) string {
	if width <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		lines[i] = ansi.Truncate(ln, width, "…")
	}
	return strings.Join(lines, "\n")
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

// listFetch is the spinner line shown until work lands: a picker's list, or a spinner surface's result.
type listFetch struct {
	spinner spinner.Model
	label   string
	pending bool
}

func newListFetch(label string) listFetch {
	return listFetch{spinner: newSpinner(), label: label}
}

func (f *listFetch) start(fetch tea.Cmd) tea.Cmd {
	f.pending = true
	return tea.Batch(f.spinner.Tick, fetch)
}

// tick ends the spinner's chain once the list has landed.
func (f *listFetch) tick(msg spinner.TickMsg) tea.Cmd {
	if !f.pending {
		return nil
	}
	var cmd tea.Cmd
	f.spinner, cmd = f.spinner.Update(msg)
	return cmd
}

func (f listFetch) loading() bool { return f.pending }

func (f listFetch) view() string {
	return f.spinner.View() + " " + f.label
}
