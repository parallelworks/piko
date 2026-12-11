package tui

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/browser"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/atotto/clipboard"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
)

var (
	setClipboard   = tea.SetClipboard
	clipboardWrite = clipboard.WriteAll
	openLink       = browser.Open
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

// multiClickWindow is how soon a press on the same cell counts as a double or triple click.
const multiClickWindow = 500 * time.Millisecond

var clickClock = time.Now

// selection is a drag across display cells, kept painted after the release until the next click.
type selection struct {
	dragging  bool
	shown     bool
	anchor    cell
	cursor    cell
	text      string // captured at the release; a mismatch later means the rows shifted
	clicks    int
	lastPress time.Time
	pressedAt cell
}

func (s *selection) press(c cell) {
	now := clickClock()
	if s.clicks > 0 && s.clicks < 3 && c == s.pressedAt && now.Sub(s.lastPress) <= multiClickWindow {
		s.clicks++
	} else {
		s.clicks = 1
	}
	s.lastPress, s.pressedAt = now, c
	s.dragging = true
	s.shown = false
	s.anchor = c
	s.cursor = c
}

// expandClick widens a bare double click to the word under it and a triple click to its line.
func (s *selection) expandClick(lines []string) bool {
	if s.anchor != s.cursor {
		// A drag ends the run of clicks, so a quick click after it starts over.
		s.clicks = 0
		return false
	}
	if s.clicks < 2 || s.anchor.row < 0 || s.anchor.row >= len(lines) {
		return false
	}
	line := strings.TrimRight(lines[s.anchor.row], " ")
	start, end := 0, ansi.StringWidth(line)
	if s.clicks == 2 {
		start, end = clickWordSpan(line, s.anchor.col)
	}
	if start >= end {
		return false
	}
	s.anchor = cell{row: s.anchor.row, col: start}
	s.cursor = cell{row: s.anchor.row, col: end}
	return true
}

// The textarea maps columns rune-by-rune, wider than a flag or ZWJ emoji is displayed.
func runeCols(s string) int {
	n := 0
	for _, r := range s {
		n += ansi.StringWidth(string(r))
	}
	return n
}

type runeClass int

const (
	classSpace runeClass = iota
	classWord
	classOther
)

func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

func classify(r rune) runeClass {
	switch {
	case unicode.IsSpace(r):
		return classSpace
	case isWordRune(r):
		return classWord
	}
	return classOther
}

// clickWordSpan returns the display columns [start,end) of the run of like characters at col.
func clickWordSpan(line string, col int) (int, int) {
	start, at, class, hit := 0, 0, runeClass(-1), false
	for len(line) > 0 {
		segment, width, size, _ := ansi.DecodeSequence(line, ansi.NormalState, nil)
		r, _ := utf8.DecodeRuneInString(segment)
		if c := classify(r); c != class || c == classOther {
			if hit {
				break
			}
			start, class = at, c
		}
		at += width
		hit = hit || col < at
		line = line[size:]
	}
	if !hit || class == classSpace {
		return 0, 0
	}
	return start, at
}

func (s *selection) drag(c cell) {
	s.cursor = c
	s.shown = s.anchor != s.cursor
}

func (s *selection) release(lines []string, keepWhitespace bool) (clicked bool, text string) {
	s.dragging = false
	if !s.expandClick(lines) && s.anchor == s.cursor {
		s.shown = false
		return true, ""
	}
	text = selectionTextLines(lines, s.anchor, s.cursor)
	if !keepWhitespace && strings.TrimSpace(text) == "" {
		text = ""
	}
	s.text = text
	s.shown = keepWhitespace || text != ""
	return false, text
}

func (s *selection) clear() {
	s.dragging = false
	s.shown = false
	s.clicks = 0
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
	row := msg.Mouse().Y - m.transcript.vp.Height()
	s := m.host.owner()
	if _, full := s.(fullScreener); !full {
		// framedView draws the rule on the footer's first row and insets the surface after it.
		msg, row = insetMouse(msg, contentInset(s)), row-1
	}
	if selector, ok := s.(mouseSelector); ok && !m.host.inGrace() {
		var text string
		msg, text = selector.selectMouse(msg, row)
		if msg == nil {
			return m, m.copySelection(text)
		}
	}
	if !isWheel && !m.mouseClicks {
		return m, nil
	}
	res, cmd, took := m.host.mouse(msg, row)
	if isWheel && !took {
		m.transcript.wheel(wheel.Mouse().Button)
	}
	return m.applySurfaceResult(res, cmd)
}

// insetMouse counts a footer event's column from the surface's content, past the margin framedView draws.
func insetMouse(msg tea.MouseMsg, dx int) tea.MouseMsg {
	switch e := msg.(type) {
	case tea.MouseClickMsg:
		e.X -= dx
		return e
	case tea.MouseReleaseMsg:
		e.X -= dx
		return e
	case tea.MouseMotionMsg:
		e.X -= dx
		return e
	case tea.MouseWheelMsg:
		e.X -= dx
		return e
	}
	return msg
}

func (m FSModel) handleMouse(msg tea.Msg) (tea.Model, tea.Cmd) {
	if !m.mouseOn {
		return m, nil
	}
	if m.introShowing() {
		if _, click := msg.(tea.MouseClickMsg); click {
			return m.advanceIntro()
		}
		return m, nil
	}
	if m.host.owner() != nil {
		return m.mouseOwner(msg.(tea.MouseMsg))
	}
	if e, ok := msg.(tea.MouseWheelMsg); ok {
		m.transcript.wheel(e.Mouse().Button)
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
		if e.Mouse().Button == tea.MouseLeft && m.transcript.scrolledUp() && e.Mouse().Y == m.transcript.vp.Height() {
			pad := m.jumpPillPad()
			if x := e.Mouse().X; x >= pad && x < pad+lipgloss.Width(jumpPillLabel) {
				m.transcript.jumpToBottom()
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
				m.transcript.clearSelection()
				m.composer.pressSelection(c)
				return m, nil
			}
		}
		if e.Mouse().Button == tea.MouseLeft && m.transcript.press(e.Mouse().X, e.Mouse().Y) {
			m.composer.clearSelection()
		}
		return m, nil

	case tea.MouseMotionMsg:
		if m.composer.sel.dragging {
			c, _ := m.screenToInputCell(e.Mouse().X, e.Mouse().Y, true)
			m.composer.dragSelection(c)
		} else if m.transcript.sel.dragging {
			return m, m.transcript.drag(e.Mouse().X, e.Mouse().Y)
		} else if m.mouseClicks {
			m.hoverTranscript(e.Mouse().Y)
		}
		return m, nil

	case tea.MouseReleaseMsg:
		if m.composer.sel.dragging {
			return m, m.copySelection(m.composer.releaseSelection())
		}
		if !m.transcript.sel.dragging {
			return m, nil
		}
		click, clicked, text := m.transcript.release()
		if !clicked {
			return m, m.copySelection(text)
		}
		// Once the rows move, the next click is on other text, so it starts no double click.
		if m.actOnTranscriptClick(click) {
			m.transcript.sel.clicks = 0
		}
		return m, nil
	}
	return m, nil
}

func (m *FSModel) hoverTranscript(y int) {
	for _, it := range m.transcript.hover(y, m.cur().items) {
		if !m.repaintItem(it) {
			m.rebuild()
			return
		}
	}
}

// actOnTranscriptClick reports whether a bare click moved the rows: a pinned-header jump or a toggled block.
func (m *FSModel) actOnTranscriptClick(click cell) bool {
	// The pinned-header jump is ungated by the mouse-clicks setting, like scroll itself.
	if _, start := m.transcript.stickyHeader(m.cur().items, m.contentWidth()); start >= 0 && click.row == m.transcript.vp.YOffset() {
		m.transcript.scrollTo(start)
		return true
	}
	// A WebFetch header row holds a link and a block; the link wins, behind the setting.
	if m.mouseClicks {
		if url := m.transcript.linkAt(click); url != "" {
			// The rows stay put, so a second click still selects the link instead of opening it again.
			_ = openLink(m.ctx, url)
			return false
		}
	}
	// Expanding only changes how much transcript shows, so it is ungated too.
	b, ref, ok := m.transcript.collapsibleAt(click.row, m.cur().items, m.contentWidth())
	if !ok || !b.canCollapse(m.contentWidth()) {
		return false
	}
	opening := b.isCollapsed()
	m.cur().collapse.set(ref, !opening)
	if opening {
		// Following would re-pin to the bottom and slide what just opened off screen.
		m.transcript.setFollow(false)
	}
	m.rebuild()
	return true
}

// shellsPillAt reports whether screen cell x, y falls on the mode row's shells count.
func (m FSModel) shellsPillAt(x, y int) bool {
	pill := ansi.Strip(m.shellsPill())
	lines := strings.Split(m.footerCache, "\n")
	row := y - m.transcript.vp.Height()
	if pill == "" || row < 0 || row >= len(lines) || lines[row] != m.permissionLine() {
		return false
	}
	before, _, found := strings.Cut(ansi.Strip(lines[row]), pill)
	start := ansi.StringWidth(before)
	return found && x >= start && x < start+ansi.StringWidth(pill)
}

func (m *FSModel) copySelection(text string) tea.Cmd {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if osc52Only() {
		m.keyNote = fmt.Sprintf("copy requested for %d chars", len([]rune(text)))
		return setClipboard(text)
	}
	m.keyNote = "copying…"
	return func() tea.Msg {
		return clipboardCopyMsg{text: text, err: clipboardWrite(text)}
	}
}

// osc52Only reports whether this machine's clipboard is not the person's, so only an OSC 52 request can reach theirs.
func osc52Only() bool { return overSSH() || overWebTerminal() }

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
	for len(s) > 0 {
		segment, width, size, _ := ansi.DecodeSequence(s, ansi.NormalState, nil)
		if col >= start && (end < 0 || col < end) {
			b.WriteString(segment)
		}
		col += width
		s = s[size:]
		if end >= 0 && col >= end {
			break
		}
	}
	return b.String()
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
