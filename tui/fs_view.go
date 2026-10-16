package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func (m FSModel) View() tea.View {
	if m.quitting {
		return tea.NewView("")
	}
	content := m.vp.View()
	_, fullScreen := m.host.owner().(fullScreener)
	if sticky, _ := m.stickyHeader(); sticky != "" && !fullScreen {
		if nl := strings.IndexByte(content, '\n'); nl >= 0 {
			content = sticky + content[nl:]
		} else {
			content = sticky
		}
	}
	if st, ok := m.splashStage(); ok && !fullScreen {
		content = m.splash.paint(content, st)
	}
	// relayout caches the footer each frame; render it here only for the first paint.
	footer := m.footerCache
	if footer == "" {
		footer, _ = m.footerView()
	}
	switch {
	case fullScreen:
		content = footer
	case footer != "":
		content += "\n" + footer
	}
	// A line wider than the grid corrupts it; one exactly as wide fits, for edge-to-edge rules.
	w := max(m.width, 1)
	lines := strings.Split(content, "\n")
	for i, ln := range lines {
		lines[i] = ansi.Truncate(ln, w, "")
	}
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	v.MouseMode = m.mouseMode()
	v.WindowTitle = m.windowTitle()
	v.ProgressBar = m.progressBar()
	return v
}

// windowTitle: a tab is too narrow for both, so a session label replaces the name.
func (m FSModel) windowTitle() string {
	// The resume picker and snapshots the agents list stacks over itself still belong to it.
	if m.host.opened("agents") {
		return "pw agents"
	}
	// SetWindowTitle does not escape, so a control byte would end the OSC early and leak the rest.
	if label := sanitizeLabel(m.agent.SessionLabel()); label != "" {
		return label
	}
	return "pw code"
}

// progressBar drives the terminal's OSC 9;4 bar while busy; terminals without it ignore it.
func (m FSModel) progressBar() *tea.ProgressBar {
	if !m.busy() {
		return tea.NewProgressBar(tea.ProgressBarNone, 0)
	}
	return tea.NewProgressBar(tea.ProgressBarIndeterminate, 0)
}

// footerView also returns the input box's footer-relative row, or -1 when it is not drawn.
func (m FSModel) footerView() (string, int) {
	if s := m.host.owner(); s != nil {
		badge := m.waitingBadge()
		if _, ok := s.(fullScreener); ok {
			if badge == "" {
				return s.view(m.width, m.height), -1
			}
			return s.view(m.width, m.height-1) + "\n" + badge, -1
		}
		footer := s.view(m.width, m.host.budget(m.height)) + "\n"
		if badge != "" {
			footer += badge + "\n"
		}
		return footer + m.statusLineView(), -1
	}
	var b strings.Builder
	if m.scrolledUp() {
		b.WriteString(m.jumpToBottomView() + "\n")
	}
	if m.searching {
		b.WriteString(m.searchBarView())
	}
	if m.paletteActive() {
		b.WriteString(renderPaletteList(m.composer.filteredCommands(m.agent), &m.composer.palettePicker, m.width))
	} else if m.atPickerActive() {
		b.WriteString(renderAtPickerList(m.composer.mentionMatches, m.composer.fileMatches, &m.composer.atPicker, m.width))
	} else if m.emojiPickerActive() {
		b.WriteString(renderEmojiList(m.composer.emojiMatches, &m.composer.emojiPicker, m.width))
	}
	if m.clearArmed {
		b.WriteString(escAgainHintView(m.width) + "\n")
	}
	// After the jump pill, which hit tests pin to footer line 0; before inputTop, for row math.
	if row := m.goalIndicatorRow(m.width); row != "" {
		b.WriteString(row + "\n")
	}
	// Only pad when nothing above ended in a blank of its own.
	if b.Len() == 0 {
		b.WriteString("\n")
	}
	inputTop := strings.Count(b.String(), "\n")
	b.WriteString(m.inputView() + "\n")
	if m.switcher.visible(m.sessions, m.active) {
		b.WriteString(m.switcherView())
	}

	if m.cur().phase() == phaseIdle && m.composer.showShortcuts {
		b.WriteString("\n" + shortcutsGrid(fullscreenShortcuts, m.width))
		return b.String(), inputTop
	}

	switch {
	case m.cur().phase() == phaseIdle && m.composer.shell:
		b.WriteString(footerRow(shellHintLine(), statusBarStyle.Render(m.statusHint()), m.lineW()) + "\n")
	case m.hintRowAbove():
		b.WriteString(m.permissionLine() + "\n")
	}
	b.WriteString(m.statusLineView())
	return b.String(), inputTop
}

func (m FSModel) waitingBadge() string {
	n := m.host.waitingBehind()
	if n == 0 {
		return ""
	}
	return dimStyle.Render(ansi.Truncate("  "+plural(n, "request")+" waiting while this panel is open", max(m.width, 1), "…"))
}

func (m FSModel) statusLineView() string {
	if p, ok := m.host.owner().(statusPainter); ok {
		return p.paintStatus(m.statusLine(), m.width)
	}
	return m.statusLine()
}

const jumpPillLabel = " Jump to bottom (ctrl+end) ↓ "

// scrolledUp reports whether the view left the tail, which shows the jump-to-bottom pill.
func (m FSModel) scrolledUp() bool {
	return !m.follow && !m.vp.AtBottom()
}

func (m FSModel) activityVisible() bool {
	// An open typeahead's list sits where the line was, rather than under it.
	if m.typeaheadOpen() {
		return false
	}
	return (m.host.shownPrompt() == nil && m.cur().phase() == phaseTurn) || m.viewedChildWorking()
}

// stickyHeader returns the user message to pin over the view and the content line it starts on.
func (m FSModel) stickyHeader() (line string, anchor int) {
	off := m.vp.YOffset()
	owners := m.lineOwner
	if off <= 0 || len(owners) == 0 {
		return "", -1
	}
	items := m.cur().items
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
		return sh.stickyLine(m.contentWidth()), first
	}
	return "", -1
}

func (m FSModel) jumpToBottomView() string {
	return strings.Repeat(" ", m.jumpPillPad()) + jumpPillStyle.Render(jumpPillLabel)
}

// jumpPillPad centers the pill; the mouse handler reuses it to hit-test clicks.
func (m FSModel) jumpPillPad() int {
	return max((m.lineW()-lipgloss.Width(jumpPillLabel))/2, 0)
}

type searchPickerChrome struct {
	title       string
	titleSuffix string
	placeholder string
	hint        string
}

// searchPickerFirstRow is the footer row of a searchPickerView's list: under the rule, blank, title and search box.
func searchPickerFirstRow() int {
	return 3 + searchFieldHeight()
}

// searchPickerView renders a search-box list picker; renderHeader may be nil for a flat list.
func searchPickerView(width int, p *picker, c searchPickerChrome, maxRows int, empty string, renderItem func(itemIdx int, selected bool) string, renderHeader func(h string) string) string {
	var b strings.Builder
	b.WriteString(panelRule(width) + "\n\n")
	b.WriteString(boldStyle.Render(c.title))
	if c.titleSuffix != "" {
		b.WriteString(dimStyle.Render(c.titleSuffix))
	}
	b.WriteString("\n")
	b.WriteString(searchField(p.onSearch(), p.search, c.placeholder, width) + "\n")
	if p.count == 0 {
		b.WriteString(empty + "\n")
	} else {
		p.writeRows(&b, maxRows, width, renderItem, renderHeader)
	}
	if c.hint != "" {
		b.WriteString("\n" + dimStyle.Render("  "+c.hint) + "\n")
	}
	return b.String()
}

func (m FSModel) searchBarView() string {
	pos := ""
	if len(m.searchMatches) > 0 {
		pos = fmt.Sprintf(" (%d/%d)", m.searchIdx+1, len(m.searchMatches))
	} else if m.searchQuery != "" {
		pos = " (no matches)"
	}
	return slashCmdStyle.Render("search: ") + m.searchQuery + dimStyle.Render(pos+"  ↑/↓ next · esc close") + "\n"
}

// queuedPreviewRows stops a pasted wall of text pushing the turn off screen; ↑ recalls it whole.
const queuedPreviewRows = 6

func (m FSModel) tailVisible() bool {
	return m.activityVisible() || m.cur().pendingCount() > 0 || m.todosVisible()
}

// tailLines' rows have no owning item, so none can enter history, take an ordinal or pin.
func (m FSModel) tailLines(width, itemRows int) []string {
	if !m.tailVisible() {
		return nil
	}
	var activity string
	if m.activityVisible() {
		activity = m.activityView()
	}
	s := m.cur()
	var out []string
	if len(s.items) > 0 {
		out = append(out, "")
	}
	for _, text := range s.pendingTexts() {
		if len(out) > 0 && out[len(out)-1] != "" {
			out = append(out, "")
		}
		block := pendingBandLines(text, width)
		if hidden := len(block) - queuedPreviewRows; hidden > 0 {
			block = append(block[:queuedPreviewRows:queuedPreviewRows], moreLinesNote("", hidden, ""))
		}
		out = append(out, block...)
	}
	if line := m.sendNowLine(); line != "" {
		out = append(out, line)
	}
	if activity != "" {
		if len(out) > 0 && out[len(out)-1] != "" {
			out = append(out, "")
		}
		out = append(out, activity)
	}
	// No blank before the plan: its ⎿ hangs off the activity line. No trailing blank: the row
	// above the input box belongs to the footer.
	out = append(out, m.todoPanelLines()...)
	// Hang from the viewport's bottom while the items leave room; otherwise follow the last item.
	if gap := m.vp.Height() - itemRows - len(out); gap > 0 {
		out = append(make([]string, gap), out...)
	}
	return out
}

// sendNowLine names the key that hands the viewed session's steered messages to the model while its turn runs.
func (m FSModel) sendNowLine() string {
	// Not while the agent list has the keys: there ctrl+x stops every session.
	if !m.cur().canSendNow() || !m.composerFocused() {
		return ""
	}
	keys := "ctrl+x ctrl+s"
	if m.ctrlEnterDistinct {
		keys = "ctrl+enter"
	}
	return dimStyle.Render("  " + keys + " to send now")
}

func (m FSModel) shellsPillShown() bool { return m.sessions[0].agent.RunningShells() > 0 }

func (m FSModel) switcherView() string {
	return m.switcher.view(m.sessions, m.active, m.height, m.runningDot())
}

// runningDot uses the activity line's static glyph under reduce motion.
func (m FSModel) runningDot() string {
	if m.reduceMotion {
		return staticActivityGlyph
	}
	return m.spinner.View()
}

func (m FSModel) inputView() string {
	if m.cur().pendingCount() > 0 {
		m.composer.textarea.Placeholder = queuedPlaceholder
	}
	if m.composer.shell {
		m.composer.textarea.SetPromptFunc(2, shellPromptFunc)
		m.composer.textarea.Placeholder = ""
	}
	body := m.composer.textarea.View()
	// Empty skips the placeholder, which mentions /help.
	composing := m.composer.textarea.Value() != "" && !m.composer.shell
	if composing {
		body = m.highlightInputCommands(body)
	}
	if m.selInput && m.selShown {
		body = m.highlightInputSelection(body)
	}
	// After the selection, so a drag never paints the hint as selected.
	if hint, ok := m.composer.argumentHint(m.agent); ok && composing {
		body = m.appendArgumentHint(body, hint)
	}
	return inputBoxView(m.width, body, m.inputAgent(), m.agent.SessionLabel(), m.composer.shell)
}

func (m FSModel) highlightInputCommands(body string) string {
	known := func(name string) bool {
		_, ok := m.composer.knownCommand(m.agent, name)
		return ok
	}
	rows := strings.Split(body, "\n")
	for i, row := range rows {
		if ranges := slashTokenRanges(ansi.Strip(row), known); len(ranges) > 0 {
			rows[i] = highlightRanges(row, ranges, slashCmdOn, true)
		}
	}
	return strings.Join(rows, "\n")
}

func (m FSModel) appendArgumentHint(body, hint string) string {
	value := m.composer.textarea.Value()
	col := inputPromptWidth + ansi.StringWidth(value) + 1 // past the caret cell
	sep := " "
	if strings.HasSuffix(value, " ") {
		sep = ""
	}
	rows := strings.Split(body, "\n")
	rows[0] = ansi.Truncate(ansi.Truncate(rows[0], col, "")+sgrReset+sep+dimStyle.Render(hint), m.width, "")
	return strings.Join(rows, "\n")
}

func (m FSModel) inputAgent() *agentSession {
	if s, _, ok := m.mentionedSession(m.composer.value()); ok {
		return s
	}
	if cur := m.cur(); cur.id != rootSessionID {
		return cur
	}
	return nil
}

// highlightInputSelection paints the selection onto the rendered textarea rows.
func (m FSModel) highlightInputSelection(body string) string {
	a, b := orderCells(m.selAnchor, m.selCursor)
	// An edit since selecting makes the highlight stale; mid-drag selText is not set yet.
	if !m.selecting && selectionTextLines(m.inputContentLines(), a, b) != m.selText {
		return body
	}
	rows := strings.Split(body, "\n")
	paintSelection(rows, a, b, inputPromptWidth, func(row int) int {
		return ansi.StringWidth(ansi.Strip(rows[row]))
	})
	return strings.Join(rows, "\n")
}
