package tui

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/parallelworks/core/cmd/cli/internal/browser"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/atotto/clipboard"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/internal/env"
)

var (
	setClipboard   = tea.SetClipboard
	clipboardWrite = clipboard.WriteAll
)

type clipboardCopyMsg struct {
	text string
	err  error
}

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

func (m FSModel) mouseMode() tea.MouseMode {
	if !m.mouseOn {
		return tea.MouseModeNone
	}
	// A clickable surface hovers rows; behind any other the wheel only scrolls the transcript.
	if s := m.host.owner(); s != nil {
		// A loading surface takes no input.
		if l, ok := s.(loader); ok && l.loading() {
			return tea.MouseModeNone
		}
		if _, ok := s.(clickable); ok && m.mouseClicks {
			return tea.MouseModeAllMotion
		}
		return tea.MouseModeCellMotion
	}
	// With clicks off nothing hovers; cell motion still reports the wheel and drags.
	if !m.mouseClicks {
		return tea.MouseModeCellMotion
	}
	return tea.MouseModeAllMotion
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

func (m FSModel) handleMouse(msg tea.Msg) (tea.Model, tea.Cmd) {
	if !m.mouseOn {
		return m, nil
	}
	if m.host.owner() != nil {
		return m.mouseOwner(msg.(tea.MouseMsg))
	}
	if e, ok := msg.(tea.MouseWheelMsg); ok {
		m.wheelTranscript(e.Mouse().Button)
		return m, nil
	}
	// Select-to-copy ignores mouseClicks: it acts on nothing, and tracking took the native drag.
	switch e := msg.(type) {
	case tea.MouseClickMsg:
		// The logo spins whatever the mouse-clicks setting: the spin acts on nothing, like select-to-copy.
		if e.Mouse().Button == tea.MouseLeft {
			if cmd, hit := m.splashClick(e.Mouse().X, e.Mouse().Y); hit {
				return m, cmd
			}
		}
		if e.Mouse().Button == tea.MouseLeft && m.scrolledUp() && e.Mouse().Y == m.vp.Height() {
			pad := m.jumpPillPad()
			if x := e.Mouse().X; x >= pad && x < pad+lipgloss.Width(jumpPillLabel) {
				m.follow = true
				m.vp.GotoBottom()
				return m, nil
			}
		}
		if e.Mouse().Button == tea.MouseLeft && m.mouseClicks && m.shellsPillAt(e.Mouse().X, e.Mouse().Y) {
			model, cmd, _ := m.openOverlay("tasks", "")
			return model, cmd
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

// shellsPillAt reports whether screen cell x, y falls on the status line's shells count.
func (m FSModel) shellsPillAt(x, y int) bool {
	pill := ansi.Strip(m.shellsPill())
	lines := strings.Split(m.footerCache, "\n")
	row := y - m.vp.Height()
	if pill == "" || row < 0 || row >= len(lines) || lines[row] != m.permissionLine() {
		return false
	}
	before, _, found := strings.Cut(ansi.Strip(lines[row]), pill)
	start := ansi.StringWidth(before)
	return found && x >= start && x < start+ansi.StringWidth(pill)
}

func (m *FSModel) copySelection(text string) tea.Cmd {
	m.selText = text
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if osc52Only() {
		m.copyNote = fmt.Sprintf("copy requested for %d chars", len([]rune(text)))
		return setClipboard(text)
	}
	m.copyNote = "copying…"
	return func() tea.Msg {
		return clipboardCopyMsg{text: text, err: clipboardWrite(text)}
	}
}

// osc52Only reports whether this machine's clipboard is not the person's, so only an OSC 52 request can reach theirs.
func osc52Only() bool { return overSSH() || overWebTerminal() }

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
	if m.inputBoxLines <= 0 || strings.TrimSpace(m.composer.textarea.Value()) == "" {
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
	target := m.composer.textarea.ScrollYOffset() + c.row
	m.composer.textarea.MoveToBegin()
	for range target {
		m.composer.textarea.CursorDown()
	}
	info := m.composer.textarea.LineInfo()
	m.composer.textarea.SetCursorColumn(info.StartColumn + len([]rune(sliceCols(lines[c.row], 0, c.col))))
}

// inputContentLines strips the prompt prefix and padding so selection columns hit typed text.
func (m FSModel) inputContentLines() []string {
	if strings.TrimSpace(m.composer.textarea.Value()) == "" {
		return nil
	}
	raw := strings.Split(m.composer.textarea.View(), "\n")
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
