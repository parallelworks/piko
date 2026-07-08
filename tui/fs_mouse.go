package tui

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/internal/env"
	"github.com/parallelworks/core/cmd/cli/lib"
)

// setClipboard is a package var so tests can capture the copied text.
var setClipboard = tea.SetClipboard

// cell is a coordinate into the transcript content: row is the content line
// index, col is the display column within that line.
type cell struct {
	row int
	col int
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
// drag-selection receives motion events while the button is held; a modal
// overlay disables it so its own keys and native selection aren't fought over.
func (m FSModel) mouseMode() tea.MouseMode {
	if !m.mouseOn {
		return tea.MouseModeNone
	}
	switch m.state {
	case stateReady, stateStreaming, stateToolExec, stateShellExec:
		return tea.MouseModeAllMotion
	case stateAskUser, stateConfirm,
		stateSettings, stateModelSelect, stateAllocationSelect, stateSessionSelect, stateMCPSelect:
		// Overlays report the wheel so it scrolls the transcript behind them, but no
		// drag motion, so their own keys and native select aren't fought over.
		return tea.MouseModeCellMotion
	default:
		return tea.MouseModeNone
	}
}

func (m FSModel) handleMouse(msg tea.Msg) (tea.Model, tea.Cmd) {
	if !m.mouseOn {
		return m, nil
	}
	// The wheel scrolls the transcript even under an overlay, so handle it before
	// the selection gate below (which is live-states-only).
	if e, ok := msg.(tea.MouseWheelMsg); ok {
		switch e.Mouse().Button {
		case tea.MouseWheelUp:
			m.vp.ScrollUp(3)
			m.follow = false
		case tea.MouseWheelDown:
			m.vp.ScrollDown(3)
			m.follow = m.vp.AtBottom()
		}
		return m, nil
	}
	// Selection only runs where drag motion is reported (AllMotion); under a
	// wheel-only overlay clicks stay inert.
	if m.mouseMode() != tea.MouseModeAllMotion {
		return m, nil
	}
	switch e := msg.(type) {
	case tea.MouseClickMsg:
		if e.Mouse().Button == tea.MouseLeft && m.scrolledUp() && e.Mouse().Y == m.vp.Height() {
			pad := m.jumpPillPad()
			if x := e.Mouse().X; x >= pad && x < pad+lipgloss.Width(jumpPillLabel) {
				m.follow = true
				m.vp.GotoBottom()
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
		m.selShown = false
		m.selAnchor = m.screenToCell(e.Mouse().X, e.Mouse().Y)
		m.selCursor = m.selAnchor
		m.applyOverlays()
		return m, nil

	case tea.MouseMotionMsg:
		if m.selecting {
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
		if anchor == cursor {
			// A click without a drag: follow a hyperlink under it, else expand or
			// collapse a tool block it lands on.
			m.selShown = false
			m.applyOverlays()
			if url := m.linkAt(cursor); url != "" {
				_ = lib.OpenBrowser(url)
				return m, nil
			}
			if t := m.toolAt(cursor.row); t != nil && t.collapsible(m.contentWidth()) {
				t.collapsed = !t.collapsed
				m.rebuild()
			}
			return m, nil
		}
		m.selShown = true
		text := m.selectionText(anchor, cursor)
		m.selText = text
		m.applyOverlays()
		if strings.TrimSpace(text) == "" {
			return m, nil
		}
		// OSC 52 targets the user's own terminal, so copy survives SSH where a
		// pbcopy/xclip shell-out would hit the remote host or fail outright. It
		// gives no success signal, so the note is optimistic.
		m.copyNote = fmt.Sprintf("copied %d chars", len([]rune(text)))
		return m, setClipboard(text)
	}
	return m, nil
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

// selectionText returns the plain text between two cells (inclusive of the
// content they span), ordered so a bottom-up drag reads the same as top-down.
func (m FSModel) selectionText(a, b cell) string {
	if len(m.plainLines) == 0 {
		return ""
	}
	if a.row > b.row || (a.row == b.row && a.col > b.col) {
		a, b = b, a
	}
	if a.row == b.row {
		return sliceCols(m.lineAt(a.row), a.col, b.col)
	}
	var sb strings.Builder
	sb.WriteString(sliceCols(m.lineAt(a.row), a.col, -1))
	for r := a.row + 1; r < b.row; r++ {
		sb.WriteString("\n")
		sb.WriteString(m.lineAt(r))
	}
	sb.WriteString("\n")
	sb.WriteString(sliceCols(m.lineAt(b.row), 0, b.col))
	return sb.String()
}

func (m FSModel) lineAt(row int) string {
	// plainFull holds the untruncated text so copying a line wider than the
	// terminal yields the real content, not the visible "…"-truncated prefix.
	if row < 0 || row >= len(m.plainFull) {
		return ""
	}
	return m.plainFull[row]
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

// toolAt returns the tool block owning a content row, if that row belongs to one.
func (m FSModel) toolAt(row int) *toolItem {
	if row < 0 || row >= len(m.lineOwner) {
		return nil
	}
	idx := m.lineOwner[row]
	if idx < 0 || idx >= len(m.items) {
		return nil
	}
	if t, ok := m.items[idx].(*toolItem); ok {
		return t
	}
	return nil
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
