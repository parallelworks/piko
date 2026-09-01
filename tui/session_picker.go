package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/parallelworks/core/cmd/cli/internal/format"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type sessionScope int

const (
	scopeCwd sessionScope = iota
	scopeAll
)

type sessionSort int

const (
	sortUpdated sessionSort = iota
	sortCreated
)

// The resume picker's zone indices into the shared picker's focus, in Tab order:
// the search box, the Scope and Sort controls, then the list. ←/→ act on the
// focused control, and ↑ at the list's top edge steps into the search box.
const (
	focusSearch = iota
	focusFilter
	focusSort
	focusList
)

type sessionDensity int

const (
	densityCompact sessionDensity = iota
	densityComfy
)

// sessionPicker extends the shared picker with a search box, focus zones,
// scope/sort controls, density, and an expandable selected row.
type sessionPicker struct {
	picker
	all       []SessionInfo
	filtered  []SessionInfo
	scope     sessionScope
	sortBy    sessionSort
	density   sessionDensity
	expanded  bool
	workspace string    // current cwd, for the Cwd scope
	now       time.Time // reference for relative ages, frozen at open

	// Inline rename of the highlighted row: renameID pins the target against a
	// re-sort so the edit follows the session, not the cursor position.
	renaming    bool
	renameInput textinput.Model
	renameID    string
	// notice surfaces a refused rename inside the picker itself; notices added
	// to the transcript render behind it and would read as a silent no-op.
	notice string

	// ctrl+t preview: a read-only peek that renders like a resume, minus the prompt box.
	previewing      bool
	previewTitle    string
	previewItems    []HistoryItem // raw history; rebuilt into previewLines when invalidated
	previewErr      bool          // the session failed to load
	previewBanner   string
	previewModel    string
	previewLines    []string
	previewWidth    int // 0 until previewLines has been rendered; reset to invalidate
	previewScroll   int
	previewAtBottom bool // pending: land at the tail once previewLines exists (like a resume)
	previewExpanded bool // tool blocks expanded via ctrl+o
}

func newSessionPicker(all []SessionInfo, workspace string) *sessionPicker {
	return newSessionPickerScoped(all, workspace, scopeCwd)
}

// newSessionPickerScoped opens the picker in a chosen scope: `pw code -r`
// scopes to the launch workspace, `pw agents` browses the whole machine.
func newSessionPickerScoped(all []SessionInfo, workspace string, scope sessionScope) *sessionPicker {
	p := &sessionPicker{
		picker:    newPickerWithSearch(2),
		all:       all,
		workspace: workspace,
		scope:     scope,
		sortBy:    sortUpdated,
		density:   densityCompact,
		now:       time.Now(),
	}
	p.rowHeight = p.itemHeight
	p.recompute()
	return p
}

// recompute re-derives the filtered+sorted view and rebuilds the picker rows.
func (p *sessionPicker) recompute() {
	q := strings.ToLower(strings.TrimSpace(p.query()))
	filtered := make([]SessionInfo, 0, len(p.all))
	for _, s := range p.all {
		if p.scope == scopeCwd && p.workspace != "" && s.Workspace != p.workspace {
			continue
		}
		if q != "" && !sessionMatches(s, q) {
			continue
		}
		filtered = append(filtered, s)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		if p.sortBy == sortCreated {
			return filtered[i].CreatedAt.After(filtered[j].CreatedAt)
		}
		return filtered[i].UpdatedAt.After(filtered[j].UpdatedAt)
	})
	p.filtered = filtered
	p.setRows(len(filtered), func(int) string { return "" })
	// Scope/sort toggles rebuild the list without editSearch, so reset to the top here too.
	p.resetTop()
}

func sessionMatches(s SessionInfo, lowerQuery string) bool {
	return strings.Contains(strings.ToLower(s.Title()), lowerQuery) ||
		strings.Contains(strings.ToLower(s.Preview), lowerQuery) ||
		strings.Contains(strings.ToLower(s.Workspace), lowerQuery)
}

func (p *sessionPicker) selected() (SessionInfo, bool) {
	if p.cursor < 0 || p.cursor >= len(p.filtered) {
		return SessionInfo{}, false
	}
	return p.filtered[p.cursor], true
}

// changeOption cycles the focused control's value; ←/→ dispatch here. The two
// controls are indexed in Tab order: 0 is Scope, 1 is Sort.
func (p *sessionPicker) changeOption() {
	switch p.controlIndex() {
	case 0:
		p.scope = sessionScope((int(p.scope) + 1) % 2)
		p.recompute()
	case 1:
		p.sortBy = sessionSort((int(p.sortBy) + 1) % 2)
		p.recompute()
	}
}

func (p *sessionPicker) toggleDensity() {
	if p.density == densityCompact {
		p.density = densityComfy
	} else {
		p.density = densityCompact
	}
}

func (p *sessionPicker) editQuery(text string) {
	p.setQuery(p.query() + text)
	p.recompute()
}

// beginRename opens the inline editor on the highlighted row, seeded with the
// session's current label. It reports false when there is no row to rename.
func (p *sessionPicker) beginRename() bool {
	sel, ok := p.selected()
	if !ok {
		return false
	}
	p.renaming = true
	p.notice = ""
	p.renameID = sel.Id
	p.renameInput = newRenameInput()
	p.renameInput.SetValue(sel.Name)
	p.renameInput.CursorEnd()
	return true
}

func (p *sessionPicker) editRename(msg tea.KeyPressMsg) {
	p.renameInput, _ = p.renameInput.Update(normalizeRuneKey(msg))
}

func (p *sessionPicker) cancelRename() {
	p.renaming = false
	p.renameInput = textinput.Model{}
	p.renameID = ""
}

// applyRename reflects a committed name onto the in-memory rows in place, so the
// cursor and scroll position survive the edit (recompute would reset them).
func (p *sessionPicker) applyRename(id, name string) {
	for i := range p.all {
		if p.all[i].Id == id {
			p.all[i].Name = name
		}
	}
	for i := range p.filtered {
		if p.filtered[i].Id == id {
			p.filtered[i].Name = name
		}
	}
}

// itemHeight is the picker's rowHeight hook; its count must match rowLines.
func (p *sessionPicker) itemHeight(i int) int {
	h := 1
	if p.density == densityComfy {
		h++
	}
	if p.expanded && i == p.cursor && i >= 0 && i < len(p.filtered) {
		h += len(p.expandedLines(p.filtered[i]))
	}
	if h > 1 {
		h++ // trailing blank separator, matching rowLines
	}
	return h
}

// rowBudget sizes the list to the terminal: the picker owns the screen, so the
// list takes everything the chrome leaves. The reserve is larger than the
// plain pickers' since the header row carries the scope/sort controls and a
// trailing blank alongside the search box, plus the two-line hint legend below
// the list.
func (p *sessionPicker) rowBudget(height int) int {
	if height <= 0 {
		return 12
	}
	return max(height-13, 3)
}

// sessionPickerWidth caps the content column so it stays readable on wide terminals.
const sessionPickerWidth = 100

func (p *sessionPicker) view(width, height int) string {
	if p.previewing {
		return p.previewView(width, height)
	}
	const title = "Resume a previous session"
	contentW := min(width, sessionPickerWidth)
	var body strings.Builder
	body.WriteString(p.headerRow(contentW) + "\n\n")
	if p.notice != "" {
		body.WriteString(errorStyle.Render("  "+p.notice) + "\n\n")
	}

	if len(p.all) == 0 {
		body.WriteString(dimStyle.Render("  No saved sessions. Press esc to start a new session.") + "\n")
		return panelView(title, body.String(), p.hint(), width)
	}
	if len(p.filtered) == 0 {
		body.WriteString(dimStyle.Render(fmt.Sprintf("  No sessions match %q", strings.TrimSpace(p.query()))) + "\n")
		return panelView(title, body.String(), p.hint(), width)
	}

	p.writeRows(&body, p.rowBudget(height), contentW, func(itemIdx int, selected bool) string {
		return strings.Join(p.rowLines(p.filtered[itemIdx], selected, contentW), "\n")
	}, nil)
	body.WriteString(p.positionLine(contentW) + "\n")
	return panelView(title, body.String(), p.hint(), width)
}

// headerRow puts the search box and scope/sort controls on one row, stacking
// them only when the column is too narrow to fit both.
func (p *sessionPicker) headerRow(width int) string {
	controls := p.controlsLine()
	boxW := width - lipgloss.Width(controls) - 4
	if boxW < 24 {
		return searchField(p.focus == focusSearch, &p.search, "Type to search…", width) + "\n" + controls
	}
	search := searchField(p.focus == focusSearch, &p.search, "Type to search…", boxW)
	return lipgloss.JoinHorizontal(lipgloss.Center, search, "  ", controls)
}

func (p *sessionPicker) controlsLine() string {
	scope := optionControl("Scope", []string{"Cwd", "All"}, int(p.scope), p.focus == focusFilter)
	order := optionControl("Sort", []string{"Updated", "Created"}, int(p.sortBy), p.focus == focusSort)
	return scope + "    " + order
}

// optionControl renders a labeled toggle like "Scope: Cwd All", underlining the
// active value and bolding the whole control when focused.
func optionControl(label string, values []string, active int, focused bool) string {
	base := dimStyle
	if focused {
		base = boldStyle
	}
	rendered := make([]string, len(values))
	for i, v := range values {
		style := base
		if i == active {
			style = style.Underline(true)
		}
		rendered[i] = style.Render(v)
	}
	return base.Render(label+":") + " " + strings.Join(rendered, " ")
}

func (p *sessionPicker) age(s SessionInfo) string {
	ts := s.UpdatedAt
	if p.sortBy == sortCreated {
		ts = s.CreatedAt
	}
	return format.CompactAgeSince(ts, p.now)
}

// sessionDetailIndent aligns the comfy/expanded detail lines under the row
// title, which sits past the pointer (2) + age column (8) + gap (2).
const sessionDetailIndent = "            "

// rowLines builds a session's screen lines; the count must match itemHeight.
func (p *sessionPicker) rowLines(s SessionInfo, selected bool, width int) []string {
	age := dimStyle.Render(fmt.Sprintf("%-8s", p.age(s)))
	dot := statusDot(s) + " "
	var head string
	switch {
	case selected && p.renaming && s.Id == p.renameID:
		head = boldStyle.Render(pickerPointer) + age + dot + p.renameField(width)
	case selected:
		head = boldStyle.Render(pickerPointer) + age + dot + boldStyle.Underline(true).Render(s.Title())
	default:
		head = pickerNoPointer + age + dot + s.Title()
	}
	lines := []string{head}
	if p.density == densityComfy {
		lines = append(lines, sessionDetailIndent+dimStyle.Render(p.metaLine(s)))
	}
	if selected && p.expanded {
		lines = append(lines, p.expandedLines(s)...)
	}
	// A multi-line row (comfy or expanded) gets a trailing blank so rows have
	// room to read between them.
	if len(lines) > 1 {
		lines = append(lines, "")
	}
	return lines
}

// newRenameInput builds the inline rename field: no prompt and bold text so the
// edited name reads like the row title it replaces.
func newRenameInput() textinput.Model {
	ti := baseTextInput()
	ti.Prompt = ""
	ti.Placeholder = "type a name…"
	styles := ti.Styles()
	styles.Focused.Text = styles.Focused.Text.Bold(true)
	ti.SetStyles(styles)
	return ti
}

// renameField renders the inline rename editor shown in place of the row title,
// sized to the space left after the pointer and age columns.
func (p *sessionPicker) renameField(width int) string {
	p.renameInput.SetWidth(max(width-lipgloss.Width(sessionDetailIndent), 1))
	return p.renameInput.View()
}

// statusDot marks live sessions: green running, yellow awaiting approval,
// blue live on another host; idle rows keep the column blank so the dots read
// as signal, not decoration.
func statusDot(s SessionInfo) string {
	switch s.Status {
	case "running":
		return successStyle.Render("●")
	case "awaiting_approval":
		return warnStyle.Render("●")
	case "live_elsewhere":
		return toolDotStyle.Render("●")
	}
	return " "
}

// statusLabel is the meta-line spelling of the status dot.
func statusLabel(s SessionInfo) string {
	switch s.Status {
	case "running":
		return successStyle.Render("running")
	case "awaiting_approval":
		return warnStyle.Render("needs approval")
	case "live_elsewhere":
		host := s.LiveHost
		if host == "" {
			host = "another host"
		}
		return toolDotStyle.Render("live on " + host)
	}
	return ""
}

func (p *sessionPicker) metaLine(s SessionInfo) string {
	parts := make([]string, 0, 4)
	if label := statusLabel(s); label != "" {
		parts = append(parts, label)
	}
	if s.Model != "" {
		parts = append(parts, s.Model)
	}
	parts = append(parts, fmt.Sprintf("%d msgs", s.Messages))
	if s.Workspace != "" {
		parts = append(parts, filepath.Base(s.Workspace))
	}
	return strings.Join(parts, " · ")
}

func (p *sessionPicker) expandedLines(s SessionInfo) []string {
	var lines []string
	add := func(label, val string) {
		if val != "" {
			lines = append(lines, sessionDetailIndent+dimStyle.Render(label+": "+val))
		}
	}
	add("status", statusLabel(s))
	add("workspace", s.Workspace)
	add("model", s.Model)
	add("created", s.CreatedAt.Format("2006-01-02 15:04"))
	add("updated", s.UpdatedAt.Format("2006-01-02 15:04"))
	add("messages", strconv.Itoa(s.Messages))
	return lines
}

func (p *sessionPicker) positionLine(width int) string {
	label := p.positionLabel()
	pad := max(width-len(label), 0)
	return strings.Repeat(" ", pad) + dimStyle.Render(label)
}

// hint is a two-line key legend: line one is navigation for the focused zone
// plus the primary resume/back actions, line two the ctrl-key tools. Splitting
// keeps the legend from overflowing 80 columns on one line.
func (p *sessionPicker) hint() string {
	if p.renaming {
		return "type a name · enter save · esc cancel"
	}
	density := "ctrl+o comfy"
	if p.density == densityComfy {
		density = "ctrl+o compact"
	}
	exp := "ctrl+g expand"
	if p.expanded {
		exp = "ctrl+g collapse"
	}
	var nav string
	switch p.focus {
	case focusSearch:
		nav = "type to filter · ↓ list · tab → scope"
	case focusFilter:
		nav = "←/→ toggle scope · tab → sort · ↑ search · ↓ list"
	case focusSort:
		nav = "←/→ toggle sort · tab → list · ↑ search · ↓ list"
	default: // focusList
		nav = "↑/↓ browse · type to filter · tab → search"
	}
	tools := density + " · " + exp + " · F2 rename · ctrl+t preview"
	return nav + " · enter resume · esc back\n" + tools
}

func (p *sessionPicker) previewHint() string {
	return "↑/↓ scroll · ctrl+home/end top/bottom · ctrl+t/esc back · enter resume"
}

// previewRowBudget caps visible preview lines so the transcript keeps some room.
func (p *sessionPicker) previewRowBudget(height int) int {
	if height <= 0 {
		return 15
	}
	return max(height-9, 3)
}

func (p *sessionPicker) clampPreviewScroll(visible int) {
	maxScroll := max(len(p.previewLines)-visible, 0)
	if p.previewScroll > maxScroll {
		p.previewScroll = maxScroll
	}
	if p.previewScroll < 0 {
		p.previewScroll = 0
	}
}

func (p *sessionPicker) previewView(width, height int) string {
	if p.previewErr {
		return panelView(p.previewTitle, dimStyle.Render("  (failed to load session)")+"\n", p.previewHint(), width)
	}
	if len(p.previewItems) == 0 {
		return panelView(p.previewTitle, dimStyle.Render("  (no message content)")+"\n", p.previewHint(), width)
	}
	// Rebuild only when invalidated; resizes re-render via the reflow debounce
	// so a drag doesn't re-run glamour on every intermediate width.
	if p.previewWidth == 0 {
		w := max(width-2, 20)
		p.previewLines = renderPreviewLines(p.previewItems, p.previewBanner, p.previewModel, w, p.previewExpanded)
		p.previewWidth = w
	}
	budget := p.previewRowBudget(height)
	if p.previewAtBottom {
		// Land at the tail — where the conversation left off — once the lines
		// exist, so opening a preview doesn't dump the user at the banner.
		p.previewScroll = len(p.previewLines)
		p.previewAtBottom = false
	}
	p.clampPreviewScroll(budget)
	start := p.previewScroll
	end := min(start+budget, len(p.previewLines))
	var body strings.Builder
	if start > 0 {
		body.WriteString(moreAboveLine(start))
	}
	for i := start; i < end; i++ {
		body.WriteString(p.previewLines[i] + "\n")
	}
	if end < len(p.previewLines) {
		body.WriteString(moreBelowLine(len(p.previewLines) - end))
	}
	return panelView(p.previewTitle, body.String(), p.previewHint(), width)
}

// renderPreviewLines renders a session's history the way a resume would show it.
func renderPreviewLines(history []HistoryItem, banner, model string, width int, expanded bool) []string {
	var items []transcriptItem
	if banner != "" {
		items = append(items, &bannerItem{text: banner})
	}
	items = append(items, buildTranscriptItems(history, model, "", width, "", nil)...)
	collapseChoices{}.applyTo(items, !expanded)
	lines, _ := renderItemLines(items, width)
	return lines
}
