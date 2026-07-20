package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/parallelworks/core/cmd/cli/lib"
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

// sessionFocus is the zone Tab cycles through; ←/→ act on the focused control,
// and ↑ at the list's top edge steps into the search box.
type sessionFocus int

const (
	focusSearch sessionFocus = iota
	focusFilter
	focusSort
	focusList
	focusCount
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
	focus     sessionFocus
	density   sessionDensity
	expanded  bool
	workspace string    // current cwd, for the Cwd scope
	now       time.Time // reference for relative ages, frozen at open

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
	p := &sessionPicker{
		all:       all,
		workspace: workspace,
		scope:     scopeCwd,
		sortBy:    sortUpdated,
		focus:     focusList,
		density:   densityCompact,
		now:       time.Now(),
	}
	p.rowHeight = p.itemHeight
	p.recompute()
	return p
}

// recompute re-derives the filtered+sorted view and rebuilds the picker rows.
func (p *sessionPicker) recompute() {
	q := strings.ToLower(strings.TrimSpace(p.filter))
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
	// Scope/sort toggles rebuild the list without setFilter, so reset to the top here too.
	p.cursor = 0
	p.scroll = 0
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

// focusUp browses up, stepping into the search box at the list's top edge.
func (p *sessionPicker) focusUp() {
	switch p.focus {
	case focusList:
		if p.cursor == 0 {
			p.focus = focusSearch
		} else {
			p.moveUp()
		}
	case focusFilter, focusSort:
		p.focus = focusSearch
	}
}

func (p *sessionPicker) focusDown() {
	switch p.focus {
	case focusSearch, focusFilter, focusSort:
		p.focus = focusList
	case focusList:
		p.moveDown()
	}
}

func (p *sessionPicker) cycleFocus(back bool) {
	if back {
		p.focus = sessionFocus((int(p.focus) + int(focusCount) - 1) % int(focusCount))
		return
	}
	p.focus = sessionFocus((int(p.focus) + 1) % int(focusCount))
}

func (p *sessionPicker) changeOption() {
	switch p.focus {
	case focusFilter:
		p.scope = sessionScope((int(p.scope) + 1) % 2)
		p.recompute()
	case focusSort:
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
	p.setFilter(p.filter + text)
	p.recompute()
}

func (p *sessionPicker) backspaceQuery() {
	if p.filter == "" {
		return
	}
	p.setFilter(trimLastRune(p.filter))
	p.recompute()
}

func (p *sessionPicker) clearSearch() {
	p.setFilter("")
	p.recompute()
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

// rowBudget caps the list's screen-line height so it never fills the terminal.
// The reserve is larger than the plain pickers' since the header row carries the
// scope/sort controls and a trailing blank alongside the search box.
func (p *sessionPicker) rowBudget(height int) int {
	return pickerRowBudget(height, 12)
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

	if len(p.all) == 0 {
		body.WriteString(dimStyle.Render("  No saved sessions. Press esc to start a new session.") + "\n")
		return panelView(title, body.String(), p.hint(), width)
	}
	if len(p.filtered) == 0 {
		body.WriteString(dimStyle.Render(fmt.Sprintf("  No sessions match %q", strings.TrimSpace(p.filter))) + "\n")
		return panelView(title, body.String(), p.hint(), width)
	}

	p.writeRows(&body, p.rowBudget(height), contentW, func(itemIdx int, selected bool) string {
		return strings.Join(p.rowLines(p.filtered[itemIdx], selected), "\n")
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
		return searchField(p.focus == focusSearch, p.filter, "Type to search…", width) + "\n" + controls
	}
	search := searchField(p.focus == focusSearch, p.filter, "Type to search…", boxW)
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
	return lib.CompactAgeSince(ts, p.now)
}

// sessionDetailIndent aligns the comfy/expanded detail lines under the row
// title, which sits past the pointer (2) + age column (8) + gap (2).
const sessionDetailIndent = "            "

// rowLines builds a session's screen lines; the count must match itemHeight.
func (p *sessionPicker) rowLines(s SessionInfo, selected bool) []string {
	age := dimStyle.Render(fmt.Sprintf("%-8s", p.age(s)))
	var head string
	if selected {
		head = boldStyle.Render(pickerPointer) + age + "  " + boldStyle.Underline(true).Render(s.Title())
	} else {
		head = pickerNoPointer + age + "  " + s.Title()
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

func (p *sessionPicker) metaLine(s SessionInfo) string {
	parts := make([]string, 0, 3)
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

func (p *sessionPicker) hint() string {
	density := "ctrl+o comfy"
	if p.density == densityComfy {
		density = "ctrl+o compact"
	}
	exp := "ctrl+e expand"
	if p.expanded {
		exp = "ctrl+e collapse"
	}
	switch p.focus {
	case focusSearch:
		return "type to filter · ↓ list · tab → scope · enter resume · esc back"
	case focusFilter:
		return "←/→ toggle scope · tab → sort · ↑ search · ↓ list · enter resume · esc back"
	case focusSort:
		return "←/→ toggle sort · tab → list · ↑ search · ↓ list · enter resume · esc back"
	default: // focusList
		return "↑/↓ browse · ↑ at top: search · type to filter · tab → search · " + density + " · " + exp + " · ctrl+t preview · enter resume · esc back"
	}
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
	items = append(items, buildTranscriptItems(history, model, "", width)...)
	if expanded {
		for _, it := range items {
			if t, ok := it.(*toolItem); ok {
				t.collapsed = false
			}
		}
	}
	lines, _ := renderItemLines(items, width)
	return lines
}
