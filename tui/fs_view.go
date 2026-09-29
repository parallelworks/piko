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
	// relayout renders the footer each frame; fall back only on the first paint
	// before any relayout has run.
	footer := m.footerCache
	if footer == "" {
		footer, _ = m.footerView()
	}
	if footer != "" {
		content += "\n" + footer
	}
	// Guard against any single line exceeding the width, which corrupts the grid.
	// A line exactly equal to the width fits the alt-screen grid, so cap at the
	// full width to let the input rules span edge to edge.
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

// windowTitle: a tab is too narrow to carry both, so a label replaces the name.
// ansi.SetWindowTitle concatenates into an OSC string without escaping, so a
// control character in the label would close the sequence early and let the
// rest reach the terminal.
func (m FSModel) windowTitle() string {
	if label := sanitizeLabel(m.agent.SessionLabel()); label != "" {
		return label
	}
	return "pw code"
}

// progressBar drives the terminal's own progress bar (OSC 9;4) while anything
// runs, so the terminal paints the working indicator across the top of its
// window, over the padding and the scrollbar that the character grid a TUI
// draws into can never reach. Terminals without the sequence ignore it.
func (m FSModel) progressBar() *tea.ProgressBar {
	if !m.busy() {
		return tea.NewProgressBar(tea.ProgressBarNone, 0)
	}
	return tea.NewProgressBar(tea.ProgressBarIndeterminate, 0)
}

// footerView renders everything below the transcript viewport: pickers, the
// input box, the permission indicator, and the status line. The returned int is
// the input box's footer-relative line offset (-1 when not drawn), for relayout.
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
	case stateSessionSelect:
		if m.sessionPicker != nil {
			b.WriteString(m.sessionPicker.view(m.width, m.height))
		}
	case stateMCPSelect:
		// Lead with the accent rule so the panel reads like the other footer menus.
		// Clamp the body so a tall view (long tool list/detail) leaves the transcript some room.
		b.WriteString(panelRule(m.width) + "\n\n")
		b.WriteString(clampLines(m.mcp.view(m.lineW()), max(3, m.height-7)) + "\n")
		b.WriteString(dimStyle.Render("  "+m.mcp.hint()) + "\n")
	case stateHooksSelect:
		b.WriteString(panelRule(m.width) + "\n\n")
		// The event list self-windows; the clamp only guards the taller detail views.
		b.WriteString(clampLines(m.hooksMenu.view(m.lineW(), hooksListBudget(m.height)), hooksListBudget(m.height)) + "\n")
		b.WriteString(dimStyle.Render("  "+m.hooksMenu.hint()) + "\n")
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
		// Below the jump pill, which the hit test pins to footer line 0, and above
		// inputTop, which is what keeps the composer's row math right for free.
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

// scrolledUp reports whether the transcript has left the tail, which shows the
// jump-to-bottom pill.
func (m FSModel) scrolledUp() bool {
	return !m.follow && !m.vp.AtBottom()
}

func (m FSModel) activityVisible() bool {
	return m.state == stateStreaming || m.state == stateToolExec || m.viewedChildWorking()
}

// stickyHeader returns the line to pin at the top of the transcript and the
// content-line index where its message begins (for click-to-scroll). The pin is
// the user message anchoring the top of the view; it returns ("", -1) at the top
// of the transcript or while that message is still on screen.
func (m FSModel) stickyHeader() (line string, anchor int) {
	off := m.vp.YOffset()
	owners := m.lineOwner
	if off <= 0 || len(owners) == 0 {
		return "", -1
	}
	items := m.cur().items
	// Pin the anchoring message only once its whole block is above the fold;
	// while any of its rows shows, its identity is on screen and no pin is due.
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

// fsPickerRows caps how many rows a footer picker shows so the transcript above
// keeps some space.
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

// searchPickerView renders the shared chrome for a search-box list picker: the
// accent rule, the title line, the full-width search box, the windowed rows (or
// the pre-rendered empty-state line when the list is empty), and an optional
// hint. renderHeader may be nil for a flat list.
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

// modelHint advertises mouse interactions only when capture is actually on
// (PW_CODE_MOUSE=0 disables it).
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

// confirmLabelWidth is the column Reason/Command values start at, so wrapped
// lines hang under the value.
const confirmLabelWidth = 16

// confirmChromeLines is what the panel costs beyond its rows: a line of
// transcript, the rule, a blank, the title, the hint, and the status line.
const confirmChromeLines = 6

// confirmReasonLines caps the reason, which a model-authored path can grow as
// freely as the command, so that the command keeps a height budget to spend.
const confirmReasonLines = 4

// confirmView keeps the whole prompt in one footer panel so transcript content
// can't wedge between its details and its options.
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
	// The mode shown must be the REQUESTING agent's (a child may be clamped
	// tighter than the viewed window), not the window the dialog happens to
	// cover. The request carries it, since the child's session row may not
	// have materialized yet.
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

	// The command is the last unbounded part, so it is what gives way when the
	// panel would outgrow the terminal and corrupt the frame.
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

// askFirstRowY is the screen row of the first ask option. renderAskPrompt writes
// a full-width rule, a blank, the wrapped header, a blank, the wrapped bold
// question, and a blank before the options — so both the header and the question
// can span several lines and the offset must track their wrapped heights.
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

// A queued message is styled like the sent one it becomes, so the indent is
// the only thing marking it as still waiting.
const queuedIndent = "  "

// The queue renders above the composer while the turn streams above it, so a
// pasted wall of text would push the running turn off screen; ↑ recalls it whole.
const queuedPreviewRows = 6

// activityLineVisible reports whether an activity line heads the tail, whether
// it names the turn or a `!` shell command.
func (m FSModel) activityLineVisible() bool {
	return m.activityVisible() || m.state == stateShellExec
}

func (m FSModel) tailVisible() bool {
	return m.activityLineVisible() || len(m.cur().queued) > 0 || m.todosVisible()
}

// tailLines renders the activity line, the plan, and the queue at the end of
// the transcript. They are content lines owned by no transcriptItem, so none of
// them can enter the conversation, take a tool ordinal, or pin as a header.
// While the itemRows above leave room the tail hangs from the bottom of the
// viewport; once they don't it follows the last item and scrolls away with it.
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
	if gap := m.vp.Height() - itemRows - len(out); gap > 0 {
		out = append(make([]string, gap), out...)
	}
	return out
}

// switcherRow is one rendered line of the agent switcher: a session, or the
// summary standing in for the idle rows folded behind it.
type switcherRow struct {
	session int // index into m.sessions; -1 for the summary row
	folded  int // sessions the summary row stands for
}

// switcherRows: switcherCursor indexes THIS slice, not m.sessions, so no key
// can address an off-screen row.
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
	// Folded rows are the oldest finishers, so in spawn order they would sit
	// above everything they summarize; both the line and its contents go last
	// instead, which also makes expanding an in-place swap that moves no row.
	if !m.idleRowsExpanded {
		return append(rows, switcherRow{session: -1, folded: len(folded)})
	}
	for _, i := range folded {
		rows = append(rows, switcherRow{session: i})
	}
	return rows
}

// idleRowsKept keeps the newest finishers, whose Done summary is the one still
// worth reading.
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

// foldSavesALine is the single fold threshold: collapsing one row behind a
// summary row trades a line for a line, so the surplus has to be at least two.
func foldSavesALine(idle int) bool { return idle > idleRowsShown+1 }

func (m FSModel) foldable() bool { return foldSavesALine(len(m.idleRowIndexes())) }

// switcherVisible goes false once every child is evicted, and the switcher then
// stops drawing rather than leaving a lone root row behind.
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

// reanchorSwitcherCursor points the caret back at its agent after rows change,
// handing it to the summary row when that agent folded away.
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
	// Only a folded agent is behind the summary; an evicted one is still in
	// sessionByID but is not represented by any row.
	if s := m.sessionByID[m.switcherAnchor]; summary >= 0 && s != nil && !s.hidden {
		m.switcherCursor = summary
		return
	}
	// The anchored agent is gone for good. Re-take the anchor from wherever the
	// caret lands, so a later rerun of that id cannot teleport the caret back —
	// but only while browsing, since outside the list the anchor names nothing.
	m.switcherCursor = min(m.switcherCursor, len(rows)-1)
	if m.inAgentList {
		m.setSwitcherAnchor(rows)
	}
}

// rowIndexOf falls back to the root row; the viewed session is never evictable,
// so that is unreachable for m.active.
func rowIndexOf(entries []switcherRow, session int) int {
	for i, r := range entries {
		if r.session == session {
			return i
		}
	}
	return 0
}

// switcherView renders the agent switcher below the input: the root/main agent
// plus every subagent. `●` marks the agent you are currently inside (the active
// window), only ever emphasizing that row. While the list is focused (via ↓), a
// `›` caret marks the browse cursor — moving it does NOT switch windows until
// Enter, so the caret and the ● are distinct.
func (m FSModel) switcherView() string {
	entries := m.switcherRows()
	rows := make([]string, 0, len(entries))
	for i, r := range entries {
		caret := " "
		if m.inAgentList && i == m.switcherCursor {
			caret = boldStyle.Render("›")
		}
		if r.session < 0 {
			// "…" rather than the agents' ○, and counted as "more" against the idle
			// rows still listed above, so it cannot read as another agent row.
			rows = append(rows, " "+caret+" "+dimStyle.Render("… "+plural(r.folded, "more idle agent")))
			continue
		}
		rows = append(rows, m.switcherSessionRow(r.session, caret))
	}
	// Windowed like the pickers: rows accumulate for every child until they fold
	// or are dismissed, and an unbounded footer would push the status line (and
	// the frame bottom) off-screen.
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

// switcherHint variants must fit 80 columns including the indent: View
// truncates at m.width, and the longest is already exactly that wide.
func (m FSModel) switcherHint(entries []switcherRow) string {
	if !m.inAgentList {
		return "↓ for agents"
	}
	if m.switcherCursor < len(entries) && entries[m.switcherCursor].session < 0 {
		return "↑/↓ select · enter expand · esc input · ctrl+x stop & clear all"
	}
	if m.idleRowsExpanded && m.foldable() {
		// Drops "↑/↓ select" rather than shortening a shared label: the same key
		// must not read differently between variants.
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
		name = boldStyle.Render(name) // only the window we're inside is emphasized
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

// runningDot marks a working agent in the switcher; reduce motion swaps the
// animated spinner for the static glyph the activity line uses.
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

// highlightInputSelection paints the active selection onto the rendered textarea
// rows. The selText re-match drops a stale highlight once the input is edited
// (skipped mid-drag, before selText is set) — the transcript's stale-guard.
func (m FSModel) highlightInputSelection(body string) string {
	a, b := orderCells(m.selAnchor, m.selCursor)
	if !m.selecting && selectionTextLines(m.inputContentLines(), a, b) != m.selText {
		return body
	}
	rows := strings.Split(body, "\n")
	paintSelection(rows, a, b, inputPromptWidth, func(row int) int {
		return ansi.StringWidth(ansi.Strip(rows[row]))
	})
	return strings.Join(rows, "\n")
}
