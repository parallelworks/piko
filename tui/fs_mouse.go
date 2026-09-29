package tui

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/parallelworks/core/cmd/cli/internal/browser"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/internal/env"
)

// setClipboard is a package var so tests can capture the copied text.
var setClipboard = tea.SetClipboard

// wheelStep is how many lines one wheel notch scrolls.
const wheelStep = 3

// cell is a coordinate into selectable content: row is the line index, col is the
// display column within that line.
type cell struct {
	row int
	col int
}

// orderCells sorts two cells top-left first, so a bottom-up drag reads like top-down.
func orderCells(a, b cell) (cell, cell) {
	if a.row > b.row || (a.row == b.row && a.col > b.col) {
		return b, a
	}
	return a, b
}

// linkSpan marks the display-column range of an OSC 8 hyperlink on one line.
type linkSpan struct {
	start int
	end   int
	url   string
}

// mouseDisabled turns off mouse capture entirely (kill-switch). Selection and
// wheel scrolling both go through mouse tracking, and enabling tracking takes
// over the terminal's native drag-select — so a way to opt out matters.
func mouseDisabled() bool {
	if v := env.CodeMouse(); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return !b
		}
	}
	return false
}

// mouseMode reports the mouse mode for the current frame. AllMotion is needed so
// drag-selection and picker hover receive motion events without a button held;
// the loading spinners and other non-interactive states disable it.
func (m FSModel) mouseMode() tea.MouseMode {
	if !m.mouseOn {
		return tea.MouseModeNone
	}
	// The wheel scrolls the transcript behind a surface; motion has nothing to drive.
	if m.host.owner() != nil {
		return tea.MouseModeCellMotion
	}
	mode := tea.MouseModeNone
	switch m.state {
	case stateReady, stateStreaming, stateToolExec, stateShellExec:
		mode = tea.MouseModeAllMotion
	case stateModelSelect, stateAllocationSelect, stateSessionSelect,
		stateSettings, stateAskUser:
		// Pickers report motion so hover highlights the row under the cursor and a
		// wheel over the list scrolls its window.
		mode = tea.MouseModeAllMotion
	case stateMCPSelect, stateHooksSelect, stateConfirm, stateEffortSelect, statePlanApprove:
		// Overlays report the wheel so it scrolls the transcript behind them, but no
		// drag motion, so their own keys and native select aren't fought over.
		// The permission dialog is deliberately in this group: approving is a
		// keystroke, never a hover or click. Leaving the plan pane out reports
		// MouseModeNone, and the terminal then turns wheel notches into arrow keys,
		// which move the option cursor instead of scrolling the plan.
		mode = tea.MouseModeCellMotion
	}
	// With clicks off the wheel still needs button-event reporting, but motion
	// tracking (hover, drag-select) has nothing to drive.
	if mode == tea.MouseModeAllMotion && !m.mouseClicks {
		mode = tea.MouseModeCellMotion
	}
	return mode
}

// isPickerState reports whether state shows an overlay picker that owns the mouse
// for hover/click/wheel (as opposed to the transcript's own drag-select).
func isPickerState(state agentState) bool {
	switch state {
	case stateModelSelect, stateAllocationSelect, stateSessionSelect,
		stateSettings, stateAskUser, stateConfirm, statePlanApprove:
		return true
	default:
		return false
	}
}

// overlayPickerBinding returns the picker owning the mouse in the current state,
// its click geometry, and the confirm closure a click runs, or ok=false when no
// overlay picker is open. rowAt maps a screen row to a selectable item index.
func (m *FSModel) overlayPickerBinding() (p *picker, maxVisible int, rowAt func(y int) (int, bool), confirm func() (tea.Model, tea.Cmd), ok bool) {
	// The confirm closures re-read the model at call time (not method values,
	// which would bind a copy before the click updates the cursor).
	switch m.state {
	case stateModelSelect:
		mv := m.fsPickerRows()
		return &m.modelPicker, mv, func(y int) (int, bool) { return m.modelPicker.rowAtY(y, m.pickerFirstRowY(), mv) },
			func() (tea.Model, tea.Cmd) { return m.confirmModelSelectionFS() }, true
	case stateAllocationSelect:
		mv := m.fsPickerRows()
		return &m.allocationPicker, mv, func(y int) (int, bool) { return m.allocationPicker.rowAtY(y, m.pickerFirstRowY(), mv) },
			func() (tea.Model, tea.Cmd) { return m.confirmAllocationSelection() }, true
	case stateSessionSelect:
		// The inline rename editor replaces the row's title with a text field;
		// a click that resumed or reselected mid-edit would discard the edit.
		if m.sessionPicker == nil || m.sessionPicker.renaming {
			return nil, 0, nil, nil, false
		}
		mv := m.sessionPicker.rowBudget(m.height)
		return &m.sessionPicker.picker, mv, func(y int) (int, bool) {
				return m.sessionPicker.rowAtY(y, m.sessionPickerFirstRowY(), mv)
			},
			func() (tea.Model, tea.Cmd) {
				if sel, ok := m.sessionPicker.selected(); ok {
					return m.resumeSelected(sel)
				}
				return m, nil
			}, true
	case stateSettings:
		// The number editor replaces the whole panel: the row list is not on
		// screen, so mapping clicks onto it would activate hidden settings.
		if m.settingsEditRow != 0 {
			return nil, 0, nil, nil, false
		}
		mv := settingsMaxRows(m.height)
		m.layoutSettingsRows(m.filteredSettings(), m.width)
		fy := m.pickerFirstRowY()
		return &m.settingsPicker, mv, func(y int) (int, bool) { return m.settingsPicker.rowAtY(y, fy, mv) },
			func() (tea.Model, tea.Cmd) { return m.activateSettingsFromClick() }, true
	// stateConfirm deliberately has no binding: a permission approval must be
	// a deliberate keystroke, and a dialog can appear under the cursor
	// mid-click (background children prompt asynchronously).
	case stateAskUser:
		if m.askOther {
			return nil, 0, nil, nil, false
		}
		return &m.askPicker, len(m.askPicker.rows), m.askRowAtY, func() (tea.Model, tea.Cmd) { return m.confirmAskSelection() }, true
	case statePlanApprove:
		// An editor open on the plan file owns the answer: a click must not
		// approve the plan as it stood before the edits still being typed.
		if m.plan.editing {
			return nil, 0, nil, nil, false
		}
		return &m.plan.picker, len(m.plan.picker.rows), m.planRowAtY, func() (tea.Model, tea.Cmd) { return m.planSelection() }, true
	}
	return nil, 0, nil, nil, false
}

func (m *FSModel) wheelTranscript(button tea.MouseButton) {
	switch button {
	case tea.MouseWheelUp:
		m.vp.ScrollUp(wheelStep)
		m.follow = false
	case tea.MouseWheelDown:
		m.vp.ScrollDown(wheelStep)
		m.follow = m.vp.AtBottom()
	}
}

// activateSettingsFromClick is the confirm closure for a settings row click: it
// applies the row under the cursor.
func (m FSModel) activateSettingsFromClick() (tea.Model, tea.Cmd) {
	return m.activateSettingsRow(m.filteredSettings())
}

// pickerFirstRowY is the absolute screen row of the first drawn window row for a
// search-box picker whose panel is the accent rule (1) + blank (1) + a 1-line
// title (model, allocation, settings), then the bordered search box: the footer
// starts just below the viewport, then those rows.
func (m FSModel) pickerFirstRowY() int {
	return m.vp.Height() + 3 + searchFieldHeight()
}

// sessionPickerFirstRowY measures the header height, which can wrap on a narrow terminal.
func (m FSModel) sessionPickerFirstRowY() int {
	h := lipgloss.Height(m.sessionPicker.headerRow(min(m.width, sessionPickerWidth)))
	return m.vp.Height() + 3 + h + 1
}

// askRowAtY maps a screen row to an ask option index, mirroring the line layout
// renderAskPrompt produces: each option spans its wrapped label plus description
// lines, then the "write my own" row, the rule, and the "chat about this" row. A
// click on the rule or outside the rows returns false.
func (m FSModel) askRowAtY(y int) (int, bool) {
	line := m.askFirstRowY()
	hit := func(h int) bool { return y >= line && y < line+h }
	for i, opt := range m.askOptions {
		h := askOptionHeight(opt.Label, opt.Description, m.width, askIndent(i, m.askMultiSelect))
		if hit(h) {
			return i, true
		}
		line += h
	}
	otherIdx := len(m.askOptions)
	hOther := askOptionHeight("Write my own answer…", "", m.width, askIndent(otherIdx, false))
	if hit(hOther) {
		return otherIdx, true
	}
	line += hOther
	line++ // the rule before "Chat about this"
	if hit(askOptionHeight("Chat about this", "", m.width, askIndent(otherIdx+1, false))) {
		return otherIdx + 1, true
	}
	return 0, false
}

func (m FSModel) handleMouse(msg tea.Msg) (tea.Model, tea.Cmd) {
	if !m.mouseOn {
		return m, nil
	}
	if m.host.owner() != nil {
		if e, ok := msg.(tea.MouseWheelMsg); ok {
			m.wheelTranscript(e.Mouse().Button)
		}
		return m, nil
	}
	// The preview peek owns the wheel while open: it scrolls the panel, not the
	// list binding or the transcript behind it. Other mouse events are inert.
	if p := m.sessionPicker; m.state == stateSessionSelect && p != nil && p.previewing {
		if e, ok := msg.(tea.MouseWheelMsg); ok {
			switch e.Mouse().Button {
			case tea.MouseWheelUp:
				p.previewScroll -= wheelStep
			case tea.MouseWheelDown:
				p.previewScroll += wheelStep
			}
			p.clampPreviewScroll(p.previewRowBudget(m.height))
		}
		return m, nil
	}
	// The plan pane owns the wheel wherever the cursor is: it covers the screen,
	// so scrolling the sliver of transcript behind it, or the four-row option
	// window, is never what the user meant.
	if m.state == statePlanApprove {
		if e, ok := msg.(tea.MouseWheelMsg); ok {
			switch e.Mouse().Button {
			case tea.MouseWheelUp:
				m.scrollPlan(-wheelStep)
			case tea.MouseWheelDown:
				m.scrollPlan(wheelStep)
			}
			return m, nil
		}
	}
	if isPickerState(m.state) {
		if p, mv, rowAt, confirm, ok := m.overlayPickerBinding(); ok {
			switch e := msg.(type) {
			case tea.MouseWheelMsg:
				if e.Mouse().Y < m.vp.Height() {
					m.wheelTranscript(e.Mouse().Button)
					return m, nil
				}
				maxTop := p.maxScrollRow(mv)
				switch e.Mouse().Button {
				case tea.MouseWheelUp:
					p.scroll = max(p.scroll-1, 0)
				case tea.MouseWheelDown:
					p.scroll = min(p.scroll+1, maxTop)
				}
				p.clampCursorToWindow(mv)
				return m, nil
			case tea.MouseMotionMsg:
				if !m.mouseClicks {
					return m, nil
				}
				if idx, hit := rowAt(e.Mouse().Y); hit {
					p.cursor = idx
					p.focus = p.listZone()
				}
				return m, nil
			case tea.MouseClickMsg:
				if !m.mouseClicks || e.Mouse().Button != tea.MouseLeft {
					return m, nil
				}
				if idx, hit := rowAt(e.Mouse().Y); hit {
					// The plan pane swaps in asynchronously over the transcript, so a
					// click aimed at what was underneath must not answer a plan the
					// user has not read, nor move the row that Enter would take. It
					// waits out the same grace the pane's answer keys do.
					if m.state == statePlanApprove && m.plan.inGrace() {
						return m, nil
					}
					p.cursor = idx
					p.focus = p.listZone()
					return confirm()
				}
			}
			return m, nil
		}
	}
	// The wheel scrolls the transcript even under an overlay, so handle it before
	// the selection gate below (which is live-states-only).
	if e, ok := msg.(tea.MouseWheelMsg); ok {
		m.wheelTranscript(e.Mouse().Button)
		return m, nil
	}
	// Selection runs only over the live transcript states; under modal
	// overlays clicks stay inert. It deliberately does NOT require the
	// mouse-clicks setting: like the wheel, select-to-copy acts on nothing,
	// so it always works (tracking captures the terminal's native drag).
	switch m.state {
	case stateReady, stateStreaming, stateToolExec, stateShellExec:
	default:
		return m, nil
	}
	switch e := msg.(type) {
	case tea.MouseClickMsg:
		if m.mouseClicks && e.Mouse().Button == tea.MouseLeft && m.scrolledUp() && e.Mouse().Y == m.vp.Height() {
			pad := m.jumpPillPad()
			if x := e.Mouse().X; x >= pad && x < pad+lipgloss.Width(jumpPillLabel) {
				m.follow = true
				m.vp.GotoBottom()
				return m, nil
			}
		}
		// A drag in the input box selects typed text; inputView paints it, since these
		// footer rows aren't part of the transcript overlay.
		if e.Mouse().Button == tea.MouseLeft {
			if c, ok := m.screenToInputCell(e.Mouse().X, e.Mouse().Y, false); ok {
				m.selecting = true
				m.selInput = true
				m.selShown = false
				m.selAnchor = c
				m.selCursor = c
				return m, nil
			}
		}
		// Only clicks on real transcript content act: not the footer (input box /
		// status line, at or below vp height) and not the blank padding a short
		// transcript leaves above it.
		if e.Mouse().Button != tea.MouseLeft || e.Mouse().Y >= m.vp.Height() ||
			m.vp.YOffset()+e.Mouse().Y >= len(m.plainLines) {
			return m, nil
		}
		m.selecting = true
		m.selInput = false
		m.selShown = false
		m.selAnchor = m.screenToCell(e.Mouse().X, e.Mouse().Y)
		m.selCursor = m.selAnchor
		m.applyOverlays()
		return m, nil

	case tea.MouseMotionMsg:
		if m.selecting && m.selInput {
			c, _ := m.screenToInputCell(e.Mouse().X, e.Mouse().Y, true)
			m.selCursor = c
			m.selShown = m.selAnchor != m.selCursor
		} else if m.selecting {
			m.selCursor = m.screenToCell(e.Mouse().X, e.Mouse().Y)
			m.selShown = m.selAnchor != m.selCursor
			m.applyOverlays()
		}
		return m, nil

	case tea.MouseReleaseMsg:
		if !m.selecting {
			return m, nil
		}
		m.selecting = false
		anchor, cursor := m.selAnchor, m.selCursor
		if m.selInput {
			// A bare click places the caret; only a drag copies.
			if anchor == cursor {
				m.selShown = false
				m.moveInputCaretTo(cursor)
				return m, nil
			}
			m.selShown = true
			return m, m.copySelection(selectionTextLines(m.inputContentLines(), anchor, cursor))
		}
		if anchor == cursor {
			m.selShown = false
			m.applyOverlays()
			// A bare click on the pinned header jumps back to its message, ungated
			// by the mouse-clicks setting like scroll itself.
			if _, start := m.stickyHeader(); start >= 0 && cursor.row == m.vp.YOffset() {
				m.follow = false
				m.vp.SetYOffset(start)
				return m, nil
			}
			// A row can carry both a link and a block (a WebFetch header's url
			// arg); leaving the app wins, and stays behind the setting.
			if m.mouseClicks {
				if url := m.linkAt(cursor); url != "" {
					_ = browser.Open(m.ctx, url)
					return m, nil
				}
			}
			// Expanding only changes how much transcript is on screen, so it is
			// ungated like the wheel and the pinned header.
			if b, ref, ok := m.collapsibleAt(cursor.row); ok && b.canCollapse(m.contentWidth()) {
				opening := b.isCollapsed()
				m.cur().collapse.set(ref, !opening)
				if opening {
					// Left following, this rebuild and every later one re-pins to
					// the bottom, sliding what was just opened off the screen.
					// Closing one shows less, so the tail can keep the view.
					m.follow = false
				}
				m.rebuild()
			}
			return m, nil
		}
		text := m.selectionText(anchor, cursor)
		if strings.TrimSpace(text) == "" {
			// A drag along blank rows grabs nothing: drop the highlight
			// instead of pretending a selection exists.
			m.selShown = false
			m.applyOverlays()
			return m, nil
		}
		m.selShown = true
		cmd := m.copySelection(text)
		m.applyOverlays()
		return m, cmd
	}
	return m, nil
}

// copySelection copies the selection via OSC 52, which targets the user's own
// terminal so it survives SSH where a pbcopy/xclip shell-out would hit the remote
// host. No success signal comes back, so the "copied" note is optimistic.
func (m *FSModel) copySelection(text string) tea.Cmd {
	m.selText = text
	if strings.TrimSpace(text) == "" {
		return nil
	}
	m.copyNote = fmt.Sprintf("copied %d chars", len([]rune(text)))
	return setClipboard(text)
}

// screenToCell maps a screen coordinate to a transcript content cell, accounting
// for the viewport's scroll offset. The transcript occupies the top rows of the
// screen, so a screen row maps directly to a content row via YOffset.
func (m FSModel) screenToCell(x, y int) cell {
	row := max(m.vp.YOffset()+y, 0)
	if n := len(m.plainLines); n > 0 && row >= n {
		row = n - 1
	}
	return cell{row: row, col: max(x, 0)}
}

// inputPromptWidth is the display width of the input box's prompt prefix
// ("> " / "  " / "! "), so a screen column maps past it onto the typed content.
const inputPromptWidth = 2

// screenToInputCell maps a screen point to an input-box cell (row = textarea row,
// col = column past the prompt prefix). Reports false when nothing's selectable;
// clamp pins an out-of-range row so a drag can run past the box edge.
func (m FSModel) screenToInputCell(x, y int, clamp bool) (cell, bool) {
	if m.inputBoxLines <= 0 || strings.TrimSpace(m.textarea.Value()) == "" {
		return cell{}, false
	}
	top := m.inputBoxTop + 1 // first textarea row sits below the top rule
	row := y - top
	if row < 0 || row >= m.inputBoxLines {
		if !clamp {
			return cell{}, false
		}
		row = min(max(row, 0), m.inputBoxLines-1)
	}
	return cell{row: row, col: max(x-inputPromptWidth, 0)}, true
}

// moveInputCaretTo puts the textarea caret on the clicked input cell. The
// textarea exposes no absolute row seek, so the row is walked from the top;
// the column is the rune offset that the clicked display column falls on.
func (m *FSModel) moveInputCaretTo(c cell) {
	lines := m.inputContentLines()
	if c.row < 0 || c.row >= len(lines) {
		return
	}
	target := m.textarea.ScrollYOffset() + c.row
	m.textarea.MoveToBegin()
	for range target {
		m.textarea.CursorDown()
	}
	info := m.textarea.LineInfo()
	m.textarea.SetCursorColumn(info.StartColumn + len([]rune(sliceCols(lines[c.row], 0, c.col))))
}

// inputContentLines returns the visible input rows as plain text, prompt prefix
// and trailing padding stripped so selection columns map onto the typed content.
func (m FSModel) inputContentLines() []string {
	if strings.TrimSpace(m.textarea.Value()) == "" {
		return nil
	}
	raw := strings.Split(m.textarea.View(), "\n")
	out := make([]string, len(raw))
	for i, ln := range raw {
		out[i] = strings.TrimRight(sliceCols(ansi.Strip(ln), inputPromptWidth, -1), " ")
	}
	return out
}

// selectionText returns the transcript text between two cells. plainFull holds
// the untruncated lines so copying a line wider than the terminal yields the real
// content, not the visible "…"-truncated prefix.
func (m FSModel) selectionText(a, b cell) string {
	return selectionTextLines(m.plainFull, a, b)
}

func selectionTextLines(lines []string, a, b cell) string {
	if len(lines) == 0 {
		return ""
	}
	a, b = orderCells(a, b)
	lineAt := func(row int) string {
		if row < 0 || row >= len(lines) {
			return ""
		}
		return lines[row]
	}
	if a.row == b.row {
		return sliceCols(lineAt(a.row), a.col, b.col)
	}
	var sb strings.Builder
	// Trim trailing padding on the full rows: the user-message band right-pads
	// every line to the content width, which would otherwise ride into the copy.
	sb.WriteString(strings.TrimRight(sliceCols(lineAt(a.row), a.col, -1), " "))
	for r := a.row + 1; r < b.row; r++ {
		sb.WriteString("\n")
		sb.WriteString(strings.TrimRight(lineAt(r), " "))
	}
	sb.WriteString("\n")
	sb.WriteString(sliceCols(lineAt(b.row), 0, b.col))
	return sb.String()
}

// sliceCols returns the substring of s spanning display columns [start,end);
// end<0 means to the end of the line. Columns are display widths (what the
// on-screen highlight uses), so wide/multibyte runes map correctly.
func sliceCols(s string, start, end int) string {
	if start < 0 {
		start = 0
	}
	var b strings.Builder
	col := 0
	for _, r := range s {
		w := max(ansi.StringWidth(string(r)), 0)
		if col >= start && (end < 0 || col < end) {
			b.WriteRune(r)
		}
		col += w
		if end >= 0 && col >= end {
			break
		}
	}
	return b.String()
}

// collapsibleAt returns the expandable block owning a content row, if that row
// belongs to one (a tool block or a subagent Task block).
func (m FSModel) collapsibleAt(row int) (collapsibleBlock, blockRef, bool) {
	if row < 0 || row >= len(m.lineOwner) {
		return nil, blockRef{}, false
	}
	idx := m.lineOwner[row]
	if idx < 0 || idx >= len(m.cur().items) {
		return nil, blockRef{}, false
	}
	items := m.cur().items
	base := callsBefore(items, idx)
	// A run draws sub-blocks, so the click resolves to the member under the row
	// rather than to the whole item.
	if g, ok := items[idx].(*toolGroupItem); ok {
		start := row
		for start > 0 && m.lineOwner[start-1] == idx {
			start--
		}
		if k := g.memberAt(row - start); k >= 0 {
			return g.tools[k], blockRef{ordinal: base + k}, true
		}
		return g, blockRef{ordinal: base, run: true}, true
	}
	// A block with nothing behind it (a notice without a report) is not a
	// target, so a click on it falls through to what the row is for.
	if b, ok := items[idx].(collapsibleBlock); ok && b.canCollapse(m.contentWidth()) {
		return b, blockRef{ordinal: base}, true
	}
	return nil, blockRef{}, false
}

// linkAt returns the hyperlink URL under a cell, if any.
func (m FSModel) linkAt(c cell) string {
	if c.row < 0 || c.row >= len(m.lineLinks) {
		return ""
	}
	for _, sp := range m.lineLinks[c.row] {
		if c.col >= sp.start && c.col < sp.end {
			return sp.url
		}
	}
	return ""
}

// osc8Re matches an OSC 8 hyperlink: ESC ] 8 ; params ; URI (BEL|ST) TEXT ESC ] 8 ; ; (BEL|ST).
var osc8Re = regexp.MustCompile(`\x1b\]8;[^;]*;([^\x07\x1b]*)(?:\x07|\x1b\\)(.*?)\x1b\]8;;(?:\x07|\x1b\\)`)

// extractLinkSpans finds the display-column ranges of OSC 8 hyperlinks in a
// styled line, so a click can be mapped back to its URL.
func extractLinkSpans(styled string) []linkSpan {
	if !strings.Contains(styled, "\x1b]8;") {
		return nil
	}
	var spans []linkSpan
	for _, mtch := range osc8Re.FindAllStringSubmatchIndex(styled, -1) {
		url := styled[mtch[2]:mtch[3]]
		inner := styled[mtch[4]:mtch[5]]
		start := ansi.StringWidth(ansi.Strip(styled[:mtch[0]]))
		width := ansi.StringWidth(ansi.Strip(inner))
		if url == "" || width == 0 {
			continue
		}
		spans = append(spans, linkSpan{start: start, end: start + width, url: url})
	}
	return spans
}
