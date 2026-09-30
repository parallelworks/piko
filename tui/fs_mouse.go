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

const wheelStep = 3

// cell's col is a display column, not a byte or rune offset.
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

// mouseDisabled is the kill-switch: mouse tracking takes over the terminal's native drag-select.
func mouseDisabled() bool {
	if v := env.CodeMouse(); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return !b
		}
	}
	return false
}

// mouseMode's AllMotion reports buttonless motion, for hover; unlisted states report nothing.
func (m FSModel) mouseMode() tea.MouseMode {
	if !m.mouseOn {
		return tea.MouseModeNone
	}
	// A clickable surface hovers rows; behind any other the wheel only scrolls the transcript.
	if s := m.host.owner(); s != nil {
		if _, ok := s.(clickable); ok && m.mouseClicks {
			return tea.MouseModeAllMotion
		}
		return tea.MouseModeCellMotion
	}
	mode := tea.MouseModeNone
	switch m.state {
	case stateReady, stateStreaming, stateToolExec, stateShellExec:
		mode = tea.MouseModeAllMotion
	case stateModelSelect, stateAllocationSelect, stateSettings, stateAskUser:
		mode = tea.MouseModeAllMotion
	case stateConfirm, stateEffortSelect, statePlanApprove:
		// Wheel only: a permission is approved by keystroke, never hover or click, and with no
		// mouse mode the terminal turns the plan pane's wheel into arrow keys that move its cursor.
		mode = tea.MouseModeCellMotion
	}
	// With clicks off nothing hovers; cell motion still reports the wheel and drags.
	if mode == tea.MouseModeAllMotion && !m.mouseClicks {
		mode = tea.MouseModeCellMotion
	}
	return mode
}

// isPickerState states give the mouse to an overlay picker, not the transcript's drag-select.
func isPickerState(state agentState) bool {
	switch state {
	case stateModelSelect, stateAllocationSelect, stateSettings, stateAskUser, stateConfirm, statePlanApprove:
		return true
	default:
		return false
	}
}

// overlayPickerBinding's rowAt maps a screen row to an item index; confirm is what a click runs.
func (m *FSModel) overlayPickerBinding() (p *picker, maxVisible int, rowAt func(y int) (int, bool), confirm func() (tea.Model, tea.Cmd), ok bool) {
	// Closures, not method values, which would bind a copy before the click moves the cursor.
	switch m.state {
	case stateModelSelect:
		mv := m.fsPickerRows()
		return &m.modelPicker, mv, func(y int) (int, bool) { return m.modelPicker.rowAtY(y, m.pickerFirstRowY(), mv) },
			func() (tea.Model, tea.Cmd) { return m.confirmModelSelectionFS() }, true
	case stateAllocationSelect:
		mv := m.fsPickerRows()
		return &m.allocationPicker, mv, func(y int) (int, bool) { return m.allocationPicker.rowAtY(y, m.pickerFirstRowY(), mv) },
			func() (tea.Model, tea.Cmd) { return m.confirmAllocationSelection() }, true
	case stateSettings:
		// The number editor replaces the row list, so a click would activate a hidden setting.
		if m.settingsEditRow != 0 {
			return nil, 0, nil, nil, false
		}
		mv := settingsMaxRows(m.height)
		m.layoutSettingsRows(m.filteredSettings(), m.width)
		fy := m.pickerFirstRowY()
		return &m.settingsPicker, mv, func(y int) (int, bool) { return m.settingsPicker.rowAtY(y, fy, mv) },
			func() (tea.Model, tea.Cmd) { return m.activateSettingsFromClick() }, true
	// stateConfirm has no binding: approval must be a keystroke, and a
	// background child's dialog can appear under the cursor mid-click.
	case stateAskUser:
		if m.askOther {
			return nil, 0, nil, nil, false
		}
		return &m.askPicker, len(m.askPicker.rows), m.askRowAtY, func() (tea.Model, tea.Cmd) { return m.confirmAskSelection() }, true
	case statePlanApprove:
		// A click must not approve the plan while an editor is still changing it.
		if m.plan.editing {
			return nil, 0, nil, nil, false
		}
		return &m.plan.picker, len(m.plan.picker.rows), m.planRowAtY, func() (tea.Model, tea.Cmd) { return m.planSelection() }, true
	}
	return nil, 0, nil, nil, false
}

// mouseOwner offers the surface the wheel, and hover and clicks when those are on.
func (m FSModel) mouseOwner(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	wheel, isWheel := msg.(tea.MouseWheelMsg)
	if !isWheel && !m.mouseClicks {
		return m, nil
	}
	res, cmd, took := m.host.mouse(msg, msg.Mouse().Y-m.vp.Height())
	if isWheel && !took {
		m.wheelTranscript(wheel.Mouse().Button)
	}
	return m.applySurfaceResult(res, cmd)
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

func (m FSModel) activateSettingsFromClick() (tea.Model, tea.Cmd) {
	return m.activateSettingsRow(m.filteredSettings())
}

// pickerFirstRowY skips the panel's accent rule, blank line and title (the 3), then the search box.
func (m FSModel) pickerFirstRowY() int {
	return m.vp.Height() + 3 + searchFieldHeight()
}

// askRowAtY must mirror renderAskPrompt's line layout.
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
		return m.mouseOwner(msg.(tea.MouseMsg))
	}
	// The plan pane covers the screen, so it owns the wheel wherever the cursor is.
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
					// The pane swaps in asynchronously, so a click aimed at what was underneath
					// must not answer an unread plan or move the row Enter takes.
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
	// Ahead of the live-states-only gate: the wheel scrolls the transcript under an overlay too.
	if e, ok := msg.(tea.MouseWheelMsg); ok {
		m.wheelTranscript(e.Mouse().Button)
		return m, nil
	}
	// Select-to-copy ignores mouseClicks: it acts on nothing, and tracking took the native drag.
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
		// inputView paints this selection: footer rows are outside the transcript overlay.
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
		// Only real transcript content: not the footer, nor the padding a short transcript leaves.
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
			// The pinned-header jump is ungated by the mouse-clicks setting, like scroll itself.
			if _, start := m.stickyHeader(); start >= 0 && cursor.row == m.vp.YOffset() {
				m.follow = false
				m.vp.SetYOffset(start)
				return m, nil
			}
			// A WebFetch header row holds a link and a block; the link wins, behind the setting.
			if m.mouseClicks {
				if url := m.linkAt(cursor); url != "" {
					_ = browser.Open(m.ctx, url)
					return m, nil
				}
			}
			// Expanding only changes how much transcript shows, so it is ungated too.
			if b, ref, ok := m.collapsibleAt(cursor.row); ok && b.canCollapse(m.contentWidth()) {
				opening := b.isCollapsed()
				m.cur().collapse.set(ref, !opening)
				if opening {
					// Following would re-pin to the bottom and slide what just opened off screen.
					m.follow = false
				}
				m.rebuild()
			}
			return m, nil
		}
		text := m.selectionText(anchor, cursor)
		if strings.TrimSpace(text) == "" {
			// A drag along blank rows grabs nothing, so drop the highlight.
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

// copySelection uses OSC 52, which reaches the user's terminal over SSH; the note is optimistic.
func (m *FSModel) copySelection(text string) tea.Cmd {
	m.selText = text
	if strings.TrimSpace(text) == "" {
		return nil
	}
	m.copyNote = fmt.Sprintf("copied %d chars", len([]rune(text)))
	return setClipboard(text)
}

// screenToCell relies on the transcript filling the top rows, so only YOffset shifts a row.
func (m FSModel) screenToCell(x, y int) cell {
	row := max(m.vp.YOffset()+y, 0)
	if n := len(m.plainLines); n > 0 && row >= n {
		row = n - 1
	}
	return cell{row: row, col: max(x, 0)}
}

// inputPromptWidth is the width of the input box's "> ", "  " or "! " prefix.
const inputPromptWidth = 2

// screenToInputCell's clamp pins an out-of-range row so a drag can run past the box edge.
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

// moveInputCaretTo walks rows from the top: the textarea has no absolute row seek.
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

// inputContentLines strips the prompt prefix and padding so selection columns hit typed text.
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

// selectionText reads plainFull so a line wider than the terminal copies whole, not truncated.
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
	// The user-message band right-pads every line, which would otherwise ride into the copy.
	sb.WriteString(strings.TrimRight(sliceCols(lineAt(a.row), a.col, -1), " "))
	for r := a.row + 1; r < b.row; r++ {
		sb.WriteString("\n")
		sb.WriteString(strings.TrimRight(lineAt(r), " "))
	}
	sb.WriteString("\n")
	sb.WriteString(sliceCols(lineAt(b.row), 0, b.col))
	return sb.String()
}

// sliceCols slices display columns [start,end), end<0 meaning to the line's end.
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
	// A run draws sub-blocks, so resolve the member under the row.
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
	// A block with nothing behind it, like a notice with no report, lets the click fall through.
	if b, ok := items[idx].(collapsibleBlock); ok && b.canCollapse(m.contentWidth()) {
		return b, blockRef{ordinal: base}, true
	}
	return nil, blockRef{}, false
}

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
