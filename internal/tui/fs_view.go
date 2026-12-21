package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func (m FSModel) View() tea.View {
	if m.quitting {
		m.setImageFrame(nil)
		return tea.NewView("")
	}
	content := m.transcript.vp.View()
	_, fullScreen := m.host.owner().(fullScreener)
	if sticky, _ := m.transcript.stickyHeader(m.cur().items, m.contentWidth()); sticky != "" && !fullScreen {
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
	if m.introShowing() && m.width > 0 {
		m.paintIntro(lines)
	}
	for i, ln := range lines {
		lines[i] = ansi.Truncate(ln, w, "")
	}
	m.setImageFrame(lines)
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	v.MouseMode = m.mouseMode()
	v.ReportFocus = m.recap.enabled || len(m.imageFrame) > 0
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
	return "piko"
}

// progressBar drives the terminal's OSC 9;4 bar while busy; terminals without it ignore it.
func (m FSModel) progressBar() *tea.ProgressBar {
	if !m.busy() {
		return tea.NewProgressBar(tea.ProgressBarNone, 0)
	}
	return tea.NewProgressBar(tea.ProgressBarIndeterminate, 0)
}

// panelMargin is the columns a footer surface's content keeps from each edge.
const panelMargin = 2

// contentInset is the columns framedView leaves before a surface's content.
func contentInset(s surface) int {
	if e, ok := s.(edgeToEdge); ok && e.edgeToEdge() {
		return 0
	}
	return panelMargin
}

// framedView draws a footer surface under the full-width rule, inset on each side by contentInset; the surface gets the rows under the rule.
func framedView(s surface, width, maxHeight int) string {
	inset := contentInset(s)
	pad := strings.Repeat(" ", inset)
	lines := strings.Split(s.view(max(width-2*inset, 1), max(maxHeight-1, 1)), "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = pad + line
		}
	}
	return panelRule(width) + "\n" + strings.Join(lines, "\n")
}

// footerView also returns the input box's footer-relative row, or -1 when it is not drawn.
func (m FSModel) footerView() (string, int) {
	footer := m.layoutFooter()
	return footer.text, footer.inputTop
}

type footerLayout struct {
	text      string
	inputTop  int
	images    []imagePlacement
	nextImage string
}

func (m FSModel) layoutFooter() footerLayout {
	if s := m.host.owner(); s != nil {
		badge := m.waitingBadge()
		if _, ok := s.(fullScreener); ok {
			if badge == "" {
				return footerLayout{text: s.view(m.width, m.height), inputTop: -1}
			}
			return footerLayout{text: s.view(m.width, m.height-1) + "\n" + badge, inputTop: -1}
		}
		footer := framedView(s, m.width, m.host.budget(m.height)) + "\n"
		if badge != "" {
			footer += badge + "\n"
		}
		return footerLayout{text: footer + m.statusLineView(), inputTop: -1}
	}
	var b strings.Builder
	if m.transcript.scrolledUp() {
		b.WriteString(m.jumpToBottomView() + "\n")
	}
	if m.transcript.searching {
		b.WriteString(m.transcript.searchBarView())
	}
	if m.paletteActive() {
		b.WriteString(renderPaletteList(m.composer.filteredCommands(), &m.composer.palettePicker, m.width))
	} else if hint := m.composer.modelCompletionHint(); hint != "" {
		b.WriteString(dimStyle.Render(truncateLine(hint, m.width)) + "\n")
	} else if _, account := claudeAccountQuery(m.composer.value()); account && m.composer.value() != m.composer.paletteDismissedFor && m.composer.claudeCompletion.loading {
		b.WriteString(dimStyle.Render("Loading Claude accounts…") + "\n")
	} else if account && m.composer.value() != m.composer.paletteDismissedFor && m.composer.claudeCompletion.err != nil {
		b.WriteString(dimStyle.Render(wrapPanelText(sanitizePanelText(m.composer.claudeCompletion.err.Error()), m.width, 0)) + "\n")
	} else if name, completed := completedClaudeAccount(m.composer.value()); completed {
		b.WriteString(dimStyle.Render(wrapPanelText(m.composer.claudeUsage.summary(name), m.width, 0)) + "\n")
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
	header := b.String()
	b.Reset()
	input := m.inputView() + "\n"
	list := m.switcherView()
	if m.cur().phase() == phaseIdle && m.composer.showShortcuts {
		b.WriteString(list + "\n" + shortcutsGrid(fullscreenShortcuts, m.width))
		return m.footerWithImages(header, input, b.String())
	}

	switch {
	case m.cur().phase() == phaseIdle && m.composer.shell && !m.switcher.focused:
		b.WriteString(footerRow(shellHintLine(), statusBarStyle.Render(m.statusHint()), m.lineW()) + "\n")
	case m.hintRowAbove():
		b.WriteString(m.permissionLine() + "\n")
	}
	if list != "" {
		b.WriteString(list + "\n")
	}
	b.WriteString(m.statusLineView())
	return m.footerWithImages(header, input, b.String())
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

func (m FSModel) activityVisible() bool {
	// An open typeahead's list sits where the line was, rather than under it.
	if m.typeaheadOpen() {
		return false
	}
	return (m.host.shownPrompt() == nil && m.cur().phase() == phaseTurn) || m.viewedChildWorking()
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

// searchPickerFirstRow is the row of a searchPickerView's list: under the blank, title and search box.
func searchPickerFirstRow() int {
	return 2 + searchFieldHeight()
}

// searchPickerView renders a search-box list picker; renderHeader may be nil for a flat list.
func searchPickerView(width int, p *picker, c searchPickerChrome, maxRows int, empty string, renderItem func(itemIdx int, selected bool) string, renderHeader func(h string) string) string {
	var b strings.Builder
	b.WriteString("\n" + panelTitleStyle.Render(c.title))
	if c.titleSuffix != "" {
		b.WriteString(dimStyle.Render(c.titleSuffix))
	}
	b.WriteString("\n")
	b.WriteString(searchField(p.onSearch(), p.search, c.placeholder, width) + "\n")
	b.WriteString(listView(p, maxRows, width, empty, renderItem, renderHeader))
	if c.hint != "" {
		b.WriteString("\n" + dimStyle.Render(c.hint) + "\n")
	}
	return b.String()
}

func searchListView(width int, p *picker, placeholder string, maxRows int, empty string, renderItem func(itemIdx int, selected bool) string) string {
	return searchField(p.onSearch(), p.search, placeholder, width) + "\n\n" + listView(p, maxRows, width, empty, renderItem, nil)
}

// searchListTop is the rows a searchListView draws above its list.
func searchListTop() int { return searchFieldHeight() + 1 }

func listView(p *picker, maxRows, width int, empty string, renderItem func(itemIdx int, selected bool) string, renderHeader func(h string) string) string {
	if p.count == 0 {
		return empty + "\n"
	}
	var b strings.Builder
	p.writeRows(&b, maxRows, width, renderItem, renderHeader)
	return b.String()
}

// queuedPreviewRows stops a pasted wall of text pushing the turn off screen; ↑ recalls it whole.
const queuedPreviewRows = 6

func (m FSModel) tailVisible() bool {
	return m.activityVisible() || m.cur().pendingCount() > 0 || m.todosVisible()
}

// tailLines' rows have no owning item, so none can enter history, take an ordinal or pin.
func (m *FSModel) tailLines(itemRows int) []string {
	if !m.tailVisible() {
		return nil
	}
	width := m.contentWidth()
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
	if gap := m.transcript.vp.Height() - itemRows - len(out); gap > 0 {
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

// switcherView is the agent list under a blank line, or nothing when it would show only main.
func (m FSModel) switcherView() string {
	if !m.switcher.visible(m.sessions, m.active) {
		return ""
	}
	return "\n" + m.switcher.view(m.sessions, m.active, m.lineW(), m.height, time.Now(), m.sessions[0].agent.SubagentUsage())
}

func (m FSModel) inputView() string {
	if m.cur().pendingCount() > 0 {
		m.composer.textarea.Placeholder = queuedPlaceholder
	}
	if m.archived {
		m.composer.textarea.Placeholder = archivedPlaceholder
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
	if m.composer.sel.shown {
		body = m.composer.highlightSelection(body)
	}
	// After the selection, so a drag never paints the hint as selected.
	if hint, ok := m.composer.argumentHint(); ok && composing {
		body = m.appendArgumentHint(body, hint)
	}
	return inputBoxView(m.width, body, m.inputAgent(), m.agent.SessionLabel(), m.composer.shell)
}

func (m FSModel) highlightInputCommands(body string) string {
	known := func(name string) bool {
		_, ok := m.composer.knownCommand(name)
		return ok
	}
	rows := strings.Split(body, "\n")
	for i, row := range rows {
		if ranges := slashTokenRanges(ansi.Strip(row), known); len(ranges) > 0 {
			rows[i] = strings.ReplaceAll(highlightRanges(row, ranges, slashCmdOn, true), selectionOn+slashCmdOn, selectionOn)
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
