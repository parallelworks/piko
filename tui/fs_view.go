package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func (m FSModel) View() tea.View {
	if m.quitting {
		return tea.NewView("")
	}
	content := m.vp.View()
	if sticky, _ := m.stickyHeader(); sticky != "" {
		if nl := strings.IndexByte(content, '\n'); nl >= 0 {
			content = sticky + content[nl:]
		} else {
			content = sticky
		}
	}
	// relayout caches the footer each frame; render it here only for the first paint.
	footer := m.footerCache
	if footer == "" {
		footer, _ = m.footerView()
	}
	if footer != "" {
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
		return s.view(m.width, m.host.budget(m.height)) + "\n" + m.statusLineView(), -1
	}
	var b strings.Builder
	inputTop := -1

	switch m.state {
	case stateLoadingAllocations:
		b.WriteString(m.spinner.View() + " Fetching allocations...\n")
	case stateLoadingModels:
		b.WriteString(m.spinner.View() + " Fetching models...\n")
	case stateLoadingPrompt:
		b.WriteString(m.spinner.View() + " Running MCP prompt...\n")
	case stateLoadingSkills:
		b.WriteString(m.spinner.View() + " Updating skills...\n")
	case stateSwitchingSession:
		b.WriteString(m.spinner.View() + " Switching session...\n")
	case stateModelSelect:
		b.WriteString(m.modelSelectView())
	case stateAllocationSelect:
		b.WriteString(m.allocationSelectView())
	case stateSettings:
		b.WriteString(m.settingsView(m.width, m.height))
	case stateEffortSelect:
		b.WriteString(m.effortView(m.width))
	case stateAskUser:
		b.WriteString(m.fsAskModalView())
	case stateConfirm:
		b.WriteString(m.confirmView(m.width, m.height))
	case statePlanApprove:
		b.WriteString(m.plan.view(m.width, m.height))
	}

	switch m.state {
	case stateReady, stateStreaming, stateToolExec:
		if m.scrolledUp() {
			b.WriteString(m.jumpToBottomView() + "\n")
		}
		if m.searching {
			b.WriteString(m.searchBarView())
		}
		if m.paletteActive() {
			b.WriteString(renderPaletteList(m.filteredCommands(), &m.palettePicker, m.width))
		} else if m.atPickerActive() {
			b.WriteString(renderAtPickerList(m.mentionMatches, m.fileMatches, &m.atPicker, m.width))
		} else if m.emojiPickerActive() {
			b.WriteString(renderEmojiList(m.emojiMatches, &m.emojiPicker, m.width))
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
		inputTop = strings.Count(b.String(), "\n")
		b.WriteString(m.inputView() + "\n")
		if m.switcherVisible() {
			b.WriteString(m.switcherView())
		}
	case stateShellExec:
		if m.scrolledUp() {
			b.WriteString(m.jumpToBottomView() + "\n")
		}
		if b.Len() == 0 {
			b.WriteString("\n")
		}
	}

	if m.state == stateReady && m.showShortcuts {
		b.WriteString("\n" + shortcutsGrid(fullscreenShortcuts, m.width))
		return b.String(), inputTop
	}

	switch {
	case m.state == stateReady && isShellPrefix(m.textarea.Value()):
		b.WriteString(shellHintLine() + "\n")
	case m.state == stateReady || m.state == stateStreaming || m.state == stateToolExec:
		b.WriteString(m.permissionLine() + "\n")
	}
	b.WriteString(m.statusLineView())
	return b.String(), inputTop
}

func (m FSModel) statusLineView() string {
	if m.effortCurtainActive() {
		return m.effortWashedStatusLine()
	}
	return m.statusLine()
}

const jumpPillLabel = " Jump to bottom (ctrl+end) ↓ "

// scrolledUp reports whether the view left the tail, which shows the jump-to-bottom pill.
func (m FSModel) scrolledUp() bool {
	return !m.follow && !m.vp.AtBottom()
}

func (m FSModel) activityVisible() bool {
	return m.state == stateStreaming || m.state == stateToolExec || m.viewedChildWorking()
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

// fsPickerRows caps a footer picker's rows so the transcript above keeps some space.
func (m FSModel) fsPickerRows() int {
	return pickerRowBudget(m.height, 10)
}

// searchPickerChrome is the static text framing a search-box list picker.
type searchPickerChrome struct {
	title       string
	titleSuffix string
	placeholder string
	hint        string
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
	b.WriteString(searchField(p.onSearch(), &p.search, c.placeholder, width) + "\n")
	if p.count == 0 {
		b.WriteString(empty + "\n")
	} else {
		p.writeRows(&b, maxRows, width, renderItem, renderHeader)
	}
	if c.hint != "" {
		b.WriteString(dimStyle.Render("  "+c.hint) + "\n")
	}
	return b.String()
}

// modelHint advertises mouse interactions only while clicks are actually captured.
func modelHint(mouse bool) string {
	if mouse {
		return "type to filter · ↑/↓ or scroll move · click or enter select · ctrl+r refresh · esc close"
	}
	return "type to filter · ↑/↓ move · enter select · ctrl+r refresh · esc close"
}

func (m FSModel) modelSelectView() string {
	empty := dimStyle.Render("  No models available")
	if m.modelPicker.query() != "" {
		empty = dimStyle.Render(fmt.Sprintf("  No models match %q", m.modelPicker.query()))
	}
	chrome := searchPickerChrome{
		title:       "Select a model",
		titleSuffix: fmt.Sprintf("  %d models · %d providers", len(m.modelList), countProviders(m.modelPicker.rows)),
		placeholder: "Search models…",
		hint:        modelHint(m.mouseOn && m.mouseClicks),
	}
	return searchPickerView(m.width, &m.modelPicker, chrome, m.fsPickerRows(), empty, func(itemIdx int, selected bool) string {
		return m.modelRenderItem(itemIdx, selected && !m.modelPicker.onSearch())
	}, func(h string) string {
		return slashCmdStyle.Render("  " + h)
	})
}

const allocationHint = "type to filter · ↑/↓ move · enter select · esc close"

func (m FSModel) allocationSelectView() string {
	empty := dimStyle.Render("  No allocations available")
	if m.allocationPicker.query() != "" {
		empty = dimStyle.Render(fmt.Sprintf("  No allocations match %q", m.allocationPicker.query()))
	}
	chrome := searchPickerChrome{
		title:       "Select an allocation",
		placeholder: "Search allocations…",
		hint:        allocationHint,
	}
	return searchPickerView(m.width, &m.allocationPicker, chrome, m.fsPickerRows(), empty, func(itemIdx int, selected bool) string {
		alloc := m.allocationList[itemIdx]
		usage := ""
		if alloc.Used != nil {
			usage = dimStyle.Render(fmt.Sprintf(" ($%.2f / $%.2f used)", *alloc.Used, alloc.Total))
		}
		if selected && !m.allocationPicker.onSearch() {
			return boldStyle.Render(pickerPointer) + boldStyle.Underline(true).Render(alloc.Name) + usage
		}
		return pickerNoPointer + alloc.Name + usage
	}, nil)
}

const confirmHint = "↑/↓ navigate · enter select · esc deny"

const confirmTitle = "Permission approval required"

// confirmLabelWidth is where Reason and Command values start, so wrapped lines hang under them.
const confirmLabelWidth = 16

// confirmChromeLines: one transcript line, the rule, a blank, title, hint and status line.
const confirmChromeLines = 6

// confirmReasonLines caps a reason a model-authored path can grow, so the command keeps height.
const confirmReasonLines = 4

// confirmView is one footer panel so transcript content cannot wedge between details and options.
func (m FSModel) confirmView(width, height int) string {
	command := m.confirm.command
	if _, target, ok := serverapi.SplitFileConfirm(command, m.confirm.reason); ok {
		command = target
	}
	var head strings.Builder
	head.WriteString(dimStyle.Render("  Tool          ") + confirmToolLabel(m.confirm.command, m.confirm.reason) + "\n")
	if m.confirm.agent != "" {
		head.WriteString(dimStyle.Render("  Agent         ") + sanitizeLabel(m.confirm.agent) + "\n")
	}
	// Show the requesting agent's mode, which a child may clamp tighter than the viewed window's.
	// The request carries it because the child's session row may not exist yet.
	mode := m.confirm.mode
	if mode == "" {
		mode = m.agent.PermissionModeString()
		if s := m.sessionByID[m.confirm.session]; s != nil && s.agent != nil {
			mode = s.agent.PermissionModeString()
		}
	}
	head.WriteString(dimStyle.Render("  Mode          ") + mode + "\n")
	reason := clampLines(wrapPanelText(m.confirm.reason, width, confirmLabelWidth), confirmReasonLines)
	head.WriteString(dimStyle.Render("  Reason        ") + reason + "\n")

	var tail strings.Builder
	if n := len(m.confirmQueue); n > 0 {
		tail.WriteString(dimStyle.Render(fmt.Sprintf("  (%d more request(s) waiting)", n)) + "\n")
	}
	tail.WriteString("\n")
	for i, row := range m.confirmRows() {
		opt := m.confirmRowLabel(row)
		if i == m.confirmPicker.cursor {
			tail.WriteString(boldStyle.Render("> ") + boldStyle.Underline(true).Render(opt) + "\n")
		} else {
			tail.WriteString(dimStyle.Render("  "+opt) + "\n")
		}
	}

	// The command is the only unbounded part, so it gives way before the panel overflows.
	rows := confirmChromeLines + strings.Count(head.String(), "\n") + strings.Count(tail.String(), "\n")
	shown := clampLines(wrapPanelText(sanitizePanelText(command), width, confirmLabelWidth), max(height-rows, 2))

	body := head.String() + dimStyle.Render("  Command       ") + shown + "\n" + tail.String()
	return panelView(confirmTitle, body, confirmHint, width)
}

func (m FSModel) confirmRows() []confirmRow {
	rows := []confirmRow{confirmAllow}
	if serverapi.ConfirmGrantsDir(m.confirm.reason) {
		rows = append(rows, confirmAllowDir)
	}
	return append(rows, confirmDeny, confirmFeedback)
}

func (m FSModel) confirmRowLabel(row confirmRow) string {
	switch row {
	case confirmAllow:
		return "Yes, allow this command"
	case confirmAllowDir:
		_, path, _ := serverapi.SplitFileConfirm(m.confirm.command, m.confirm.reason)
		root, subtree := serverapi.GrantRoot(sanitizeLabel(path))
		if !subtree {
			return "Yes, and allow " + root + " for the session"
		}
		return "Yes, and allow " + root + " and everything under it for the session"
	case confirmDeny:
		return "No, deny this command"
	case confirmFeedback:
		return "No, and provide feedback to the agent"
	}
	return ""
}

func (m FSModel) fsAskModalView() string {
	return renderAskPrompt(m.askHeader, m.askQuestion, m.askOptions, m.askMultiSelect, m.askPicker.cursor, m.askSelected, m.askOther, m.inputView(), m.width)
}

// askFirstRowY tracks renderAskPrompt: a rule, three blanks, and the wrapped header and question.
func (m FSModel) askFirstRowY() int {
	header := m.askHeader
	if header == "" {
		header = "Question"
	}
	hHeader := lipgloss.Height(wrapPanelText(header, m.width, 0))
	hQuestion := lipgloss.Height(wrapPanelText(m.askQuestion, m.width, 0))
	return m.vp.Height() + 4 + hHeader + hQuestion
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

// queuedIndent is all that marks a queued message as waiting; it is styled like the sent one.
const queuedIndent = "  "

// queuedPreviewRows stops a pasted wall of text pushing the turn off screen; ↑ recalls it whole.
const queuedPreviewRows = 6

// activityLineVisible covers both the turn's activity line and a running `!` command's.
func (m FSModel) activityLineVisible() bool {
	return m.activityVisible() || m.state == stateShellExec
}

func (m FSModel) tailVisible() bool {
	return m.activityLineVisible() || len(m.cur().queued) > 0 || m.todosVisible()
}

// tailLines' rows have no owning item, so none can enter history, take an ordinal or pin.
func (m FSModel) tailLines(width, itemRows int) []string {
	if !m.tailVisible() {
		return nil
	}
	var activity string
	switch {
	case m.state == stateShellExec:
		activity = m.shellActivityView()
	case m.activityVisible():
		activity = m.activityView()
	}
	s := m.cur()
	var out []string
	if len(s.items) > 0 {
		out = append(out, "")
	}
	if activity != "" {
		out = append(out, activity)
	}
	// No blank before the plan: its ⎿ hangs off the activity line.
	out = append(out, m.todoPanelLines()...)
	// No trailing blank: the row above the input box belongs to the footer.
	for _, q := range s.queued {
		if len(out) > 0 && out[len(out)-1] != "" {
			out = append(out, "")
		}
		block := messageBandLines(q, width, queuedIndent)
		if hidden := len(block) - queuedPreviewRows; hidden > 0 {
			block = append(block[:queuedPreviewRows:queuedPreviewRows],
				moreLinesNote(queuedIndent, hidden, ""))
		}
		out = append(out, block...)
	}
	// Hang from the viewport's bottom while the items leave room; otherwise follow the last item.
	if gap := m.vp.Height() - itemRows - len(out); gap > 0 {
		out = append(make([]string, gap), out...)
	}
	return out
}

// switcherRow is a session's line, or the summary standing in for the idle rows folded behind it.
type switcherRow struct {
	session int // index into m.sessions; -1 for the summary row
	folded  int // sessions the summary row stands for
}

// switcherCursor indexes switcherRows, not m.sessions, so no key can address an off-screen row.
func (m FSModel) switcherRows() []switcherRow {
	keep := m.idleRowsKept()
	rows := make([]switcherRow, 0, len(m.sessions)+1)
	var folded []int
	for i, s := range m.sessions {
		if s.hidden {
			continue
		}
		if !m.evictable(i) || keep[i] {
			rows = append(rows, switcherRow{session: i})
			continue
		}
		folded = append(folded, i)
	}
	if len(folded) == 0 {
		return rows
	}
	// Folded rows and their summary go last, not in spawn order where they would sit above it,
	// so expanding swaps in place and moves no other row.
	if !m.idleRowsExpanded {
		return append(rows, switcherRow{session: -1, folded: len(folded)})
	}
	for _, i := range folded {
		rows = append(rows, switcherRow{session: i})
	}
	return rows
}

// idleRowsKept keeps the newest finishers, whose Done summary is still worth reading.
func (m FSModel) idleRowsKept() map[int]bool {
	idle := m.idleRowIndexes()
	keep := make(map[int]bool, len(idle))
	if !foldSavesALine(len(idle)) {
		for _, i := range idle {
			keep[i] = true
		}
		return keep
	}
	slices.SortStableFunc(idle, func(a, b int) int {
		return m.sessions[b].doneAt.Compare(m.sessions[a].doneAt)
	})
	for _, i := range idle[:idleRowsShown] {
		keep[i] = true
	}
	return keep
}

func (m FSModel) idleRowIndexes() []int {
	var idle []int
	for i := range m.sessions {
		if m.evictable(i) && !m.sessions[i].hidden {
			idle = append(idle, i)
		}
	}
	return idle
}

// foldSavesALine: folding one row behind a summary trades a line for a line, so it takes two.
func foldSavesALine(idle int) bool { return idle > idleRowsShown+1 }

func (m FSModel) foldable() bool { return foldSavesALine(len(m.idleRowIndexes())) }

// switcherVisible hides a switcher that would show only the root row.
func (m FSModel) switcherVisible() bool { return len(m.switcherRows()) > 1 }

// summaryAnchor stands for the summary row; no session id can collide with it.
const summaryAnchor = "\x00summary"

func (m *FSModel) setSwitcherAnchor(rows []switcherRow) {
	if m.switcherCursor < 0 || m.switcherCursor >= len(rows) {
		m.switcherAnchor = ""
		return
	}
	if r := rows[m.switcherCursor]; r.session >= 0 {
		m.switcherAnchor = m.sessions[r.session].id
	} else {
		m.switcherAnchor = summaryAnchor
	}
}

// reanchorSwitcherCursor keeps the caret on its agent, or on the summary once it folds.
func (m *FSModel) reanchorSwitcherCursor() {
	rows := m.switcherRows()
	if len(rows) == 0 {
		m.switcherCursor = 0
		return
	}
	summary := -1
	for i, r := range rows {
		switch {
		case r.session < 0:
			summary = i
			if m.switcherAnchor == summaryAnchor {
				m.switcherCursor = i
				return
			}
		case m.switcherAnchor != "" && m.sessions[r.session].id == m.switcherAnchor:
			m.switcherCursor = i
			return
		}
	}
	// An evicted agent stays in sessionByID with no row; only a folded one maps to the summary.
	if s := m.sessionByID[m.switcherAnchor]; summary >= 0 && s != nil && !s.hidden {
		m.switcherCursor = summary
		return
	}
	// The agent is gone: re-anchor where the caret lands so a rerun of that id cannot teleport it
	// back. Only while browsing; outside the list the anchor names nothing.
	m.switcherCursor = min(m.switcherCursor, len(rows)-1)
	if m.inAgentList {
		m.setSwitcherAnchor(rows)
	}
}

// rowIndexOf falls back to the root row, never for m.active: the viewed session is never evictable.
func rowIndexOf(entries []switcherRow, session int) int {
	for i, r := range entries {
		if r.session == session {
			return i
		}
	}
	return 0
}

// switcherView: ● marks the viewed agent, and the › browse caret switches only on enter.
func (m FSModel) switcherView() string {
	entries := m.switcherRows()
	rows := make([]string, 0, len(entries))
	for i, r := range entries {
		caret := " "
		if m.inAgentList && i == m.switcherCursor {
			caret = boldStyle.Render("›")
		}
		if r.session < 0 {
			// "…" and a "more" count, not ○, so the summary cannot read as an agent row.
			rows = append(rows, " "+caret+" "+dimStyle.Render("… "+plural(r.folded, "more idle agent")))
			continue
		}
		rows = append(rows, m.switcherSessionRow(r.session, caret))
	}
	// Windowed like the pickers: an unbounded footer would push the status line off screen.
	var b strings.Builder
	maxRows := pickerRowBudget(m.height, 12)
	start := 0
	if len(rows) > maxRows {
		anchor := rowIndexOf(entries, m.active)
		if m.inAgentList {
			anchor = m.switcherCursor
		}
		start = min(max(anchor-maxRows/2, 0), len(rows)-maxRows)
	}
	end := min(start+maxRows, len(rows))
	if start > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("   ↑ %d more", start)) + "\n")
	}
	for _, row := range rows[start:end] {
		b.WriteString(row + "\n")
	}
	if hidden := len(rows) - end; hidden > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("   ↓ %d more", hidden)) + "\n")
	}
	b.WriteString(dimStyle.Render("  "+m.switcherHint(entries)) + "\n")
	return b.String()
}

// switcherHint variants must fit 80 columns with the indent (View truncates); the longest is 80.
func (m FSModel) switcherHint(entries []switcherRow) string {
	if !m.inAgentList {
		return "↓ for agents"
	}
	if m.switcherCursor < len(entries) && entries[m.switcherCursor].session < 0 {
		return "↑/↓ select · enter expand · esc input · ctrl+x stop & clear all"
	}
	if m.idleRowsExpanded && m.foldable() {
		// Drops "↑/↓ select" to fit: a shared label must read the same in every variant.
		return "enter view · esc collapse · x stop/dismiss · ctrl+x stop & clear all"
	}
	return "↑/↓ select · enter view · esc input · x stop/dismiss · ctrl+x stop & clear all"
}

func (m FSModel) switcherSessionRow(i int, caret string) string {
	s := m.sessions[i]
	dot := toolGutterStyle.Render("○")
	if i == m.active {
		dot = toolDotStyle.Render("●")
	} else if s.taskRunning || s.events != nil {
		dot = m.runningDot()
	}
	if st, ok := agentColorStyle(s.color); ok && !s.taskRunning && s.events == nil {
		glyph := "○"
		if i == m.active {
			glyph = "●"
		}
		dot = st.Render(glyph)
	}
	name := s.name
	if i == m.active {
		name = boldStyle.Render(name)
	} else {
		name = toolNameStyle.Render(name)
	}
	row := " " + caret + " " + dot + " " + name
	if s.agentType != "" {
		row += dimStyle.Render(" · " + sanitizeLabel(s.agentType))
	}
	if s.activity != "" {
		activityStyle := dimStyle
		if s.failed {
			activityStyle = errorStyle
		}
		row += activityStyle.Render("  " + clip(sanitizeLabel(s.activity), 60))
	}
	return row
}

// runningDot uses the activity line's static glyph under reduce motion.
func (m FSModel) runningDot() string {
	if m.reduceMotion {
		return staticActivityGlyph
	}
	return m.spinner.View()
}

func (m FSModel) inputView() string {
	if isShellPrefix(m.textarea.Value()) {
		m.textarea.SetPromptFunc(2, shellPromptFunc)
	}
	// Only over the default: the ask modal's prompt is more specific.
	if len(m.cur().queued) > 0 && m.textarea.Placeholder == defaultPlaceholder {
		m.textarea.Placeholder = queuedPlaceholder
	}
	body := m.textarea.View()
	// Empty skips the placeholder, which mentions /help.
	composing := m.state != stateAskUser && m.textarea.Value() != "" && !isShellPrefix(m.textarea.Value())
	if composing {
		body = m.highlightInputCommands(body)
	}
	if m.selInput && m.selShown {
		body = m.highlightInputSelection(body)
	}
	// After the selection, so a drag never paints the hint as selected.
	if hint, ok := m.argumentHint(); ok && composing {
		body = m.appendArgumentHint(body, hint)
	}
	return inputBoxView(m.width, body, m.inputAgent(), m.agent.SessionLabel())
}

func (m FSModel) highlightInputCommands(body string) string {
	known := func(name string) bool {
		_, ok := m.knownCommand(name)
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
	value := m.textarea.Value()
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
	if m.state == stateAskUser {
		if s := m.sessionByID[m.askSession]; s != nil && s.id != rootSessionID {
			return s
		}
		return nil
	}
	if s, _, ok := m.mentionedSession(m.textarea.Value()); ok {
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
