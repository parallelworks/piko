package tui

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/internal/format"

	"charm.land/bubbles/v2/key"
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

// The resume picker's focus zones, in Tab order.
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

// sessionPickerSurface is the /resume picker, which `pw code -r` and `pw agents` open at startup.
type sessionPickerSurface struct {
	picker
	svc       SessionService
	all       []SessionInfo
	filtered  []SessionInfo
	scope     sessionScope
	sortBy    sessionSort
	density   sessionDensity
	expanded  bool
	workspace string // current cwd, for the Cwd scope
	banner    string // heads a preview, as it heads a resumed transcript
	// stacked pickers open over the agents list, which esc goes back to.
	stacked bool
	now     time.Time // reference for relative ages, frozen at open

	width, maxHeight int // from the last render, which keys and the mouse measure against

	// renameID pins the edit to its session, not the cursor, across a re-sort.
	renaming    bool
	renameInput textinput.Model
	renameID    string
	// notice shows a refused rename in the picker, whose panel hides the transcript.
	notice string

	// ctrl+t preview: a read-only peek that renders like a resume, minus the prompt box.
	previewing bool
	preview    sessionPreview
}

// newSessionPickerSurface's scope is the workspace for `pw code -r`, the machine for `pw agents`.
func newSessionPickerSurface(svc SessionService, workspace, banner string, scope sessionScope) *sessionPickerSurface {
	p := &sessionPickerSurface{
		picker:    newPickerWithSearch(2),
		svc:       svc,
		all:       svc.ResumableSessions(),
		workspace: workspace,
		banner:    banner,
		scope:     scope,
		sortBy:    sortUpdated,
		density:   densityCompact,
		now:       time.Now(),
	}
	p.rowHeight = p.itemHeight
	p.recompute()
	return p
}

// sessionPickedMsg is the picker's answer; ok is false when it closed without a session.
type sessionPickedMsg struct {
	sel SessionInfo
	ok  bool
	// worktree marks a session in a worktree just made for it, which a switch
	// that fails leaves behind.
	worktree bool
}

func (*sessionPickerSurface) id() string { return "resume" }

func (p *sessionPickerSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return p.handleKey(msg)
	case fsReflowMsg:
		p.preview.width = 0
	}
	return surfaceResult{}, nil
}

func (p *sessionPickerSurface) handleKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	if p.previewing {
		return p.previewKey(msg)
	}
	// The inline rename editor owns typing while it is open.
	if p.renaming {
		return p.renameKey(msg)
	}
	switch {
	case key.Matches(msg, sessionPickerKeys.density):
		p.toggleDensity()
		p.followCursor(p.rowBudget())
		return surfaceResult{}, nil
	case key.Matches(msg, sessionPickerKeys.expand):
		p.expanded = !p.expanded
		p.followCursor(p.rowBudget())
		return surfaceResult{}, nil
	case key.Matches(msg, sessionPickerKeys.preview):
		p.openPreview()
		return surfaceResult{}, nil
	case key.Matches(msg, sessionPickerKeys.rename):
		p.beginRename()
		return surfaceResult{}, nil
	case key.Matches(msg, sessionPickerKeys.prev):
		p.focusUp(p.rowBudget())
		return surfaceResult{}, nil
	case key.Matches(msg, sessionPickerKeys.next):
		p.focusDown(p.rowBudget())
		return surfaceResult{}, nil
	case key.Matches(msg, sessionPickerKeys.nextZone):
		p.cycleFocus(false)
		return surfaceResult{}, nil
	case key.Matches(msg, sessionPickerKeys.prevZone):
		p.cycleFocus(true)
		return surfaceResult{}, nil
	case key.Matches(msg, pickerKeys.confirm):
		// Unlike the other pickers, enter picks from the search box too.
		return p.pick()
	}
	switch p.navigate(msg, pickerNav{budget: p.rowBudget(), pageStep: p.pageStep()}) {
	case pickerRefilter:
		p.recompute()
	case pickerToggle:
		p.changeOption()
	case pickerDismiss:
		if p.stacked {
			return surfaceResult{close: true}, nil
		}
		return surfaceResult{close: true, intent: sessionPickedMsg{}}, nil
	}
	return surfaceResult{}, nil
}

// pick closes the picker on the highlighted session, or on none when the list is empty.
func (p *sessionPickerSurface) pick() (surfaceResult, tea.Cmd) {
	sel, ok := p.selected()
	if !ok && p.stacked {
		// Back to the agents list below, as esc goes: no pick must not hand input to the chat under it.
		return surfaceResult{close: true}, nil
	}
	return surfaceResult{close: true, intent: sessionPickedMsg{sel: sel, ok: ok}}, nil
}

// mouse hovers and clicks rows and wheels the list; the open preview takes every wheel.
func (p *sessionPickerSurface) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	if p.previewing {
		p.preview.wheel(msg, p.previewRowBudget())
		return surfaceResult{}, nil, true
	}
	// A click mid-rename would resume or reselect and discard the edit.
	if p.renaming {
		return surfaceResult{}, nil, false
	}
	clicked, took := p.listMouse(msg, row, p.firstRow(), p.rowBudget())
	if clicked {
		res, cmd := p.pick()
		return res, cmd, true
	}
	return surfaceResult{}, nil, took
}

// firstRow is the list's first row, counted from the same head panel draws.
func (p *sessionPickerSurface) firstRow() int {
	return 2 + strings.Count(p.listHead(min(p.width, sessionPickerWidth)), "\n")
}

func (p *sessionPickerSurface) recompute() {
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
	if strings.Contains(strings.ToLower(s.Title()), lowerQuery) ||
		strings.Contains(strings.ToLower(s.Preview), lowerQuery) ||
		strings.Contains(strings.ToLower(s.Workspace), lowerQuery) {
		return true
	}
	for _, url := range s.PullRequests {
		pr := pullRequestLabel(url)
		if pr == "" {
			continue
		}
		if strings.Contains(strings.ToLower(pr), lowerQuery) ||
			strings.Contains(strings.ToLower(pullRequestStateName(s.PullRequestStates[url])), lowerQuery) {
			return true
		}
	}
	return false
}

// pullRequestRe admits only a plain PR URL: the value comes from a file or a peer daemon and reaches the terminal.
var pullRequestRe = regexp.MustCompile(`^https://github\.com/([\w.-]+/[\w.-]+)/pull/(\d+)$`)

// pullRequestLabel shortens a pull request URL to owner/repo#number, "" for anything else.
func pullRequestLabel(url string) string {
	m := pullRequestRe.FindStringSubmatch(url)
	if m == nil {
		return ""
	}
	return m[1] + "#" + m[2]
}

// pullRequestIcon is a pull request's state in GitHub's colors, shaped so states read apart without color; "" until it is known.
func pullRequestIcon(state string) string {
	switch state {
	case serverapi.PullRequestOpen:
		return successStyle.Render("○")
	case serverapi.PullRequestDraft:
		return dimStyle.Render("◌")
	case serverapi.PullRequestMerged:
		return mergedStyle.Render("✓")
	case serverapi.PullRequestClosed:
		return errorStyle.Render("×")
	}
	return ""
}

// pullRequestStateName is the state as GitHub names it.
func pullRequestStateName(state string) string {
	switch state {
	case serverapi.PullRequestOpen:
		return "Open"
	case serverapi.PullRequestDraft:
		return "Draft"
	case serverapi.PullRequestMerged:
		return "Merged"
	case serverapi.PullRequestClosed:
		return "Closed"
	}
	return ""
}

func (p *sessionPickerSurface) selected() (SessionInfo, bool) {
	if p.cursor < 0 || p.cursor >= len(p.filtered) {
		return SessionInfo{}, false
	}
	return p.filtered[p.cursor], true
}

// changeOption cycles the focused control: 0 is Scope and 1 is Sort, in Tab order.
func (p *sessionPickerSurface) changeOption() {
	switch p.controlIndex() {
	case 0:
		p.scope = sessionScope((int(p.scope) + 1) % 2)
		p.recompute()
	case 1:
		p.sortBy = sessionSort((int(p.sortBy) + 1) % 2)
		p.recompute()
	}
}

func (p *sessionPickerSurface) toggleDensity() {
	if p.density == densityCompact {
		p.density = densityComfy
	} else {
		p.density = densityCompact
	}
}

// beginRename seeds the editor with the highlighted session's name; with no row it does nothing.
func (p *sessionPickerSurface) beginRename() {
	sel, ok := p.selected()
	if !ok {
		return
	}
	p.renaming = true
	p.notice = ""
	p.renameID = sel.Id
	p.renameInput = newRenameInput()
	p.renameInput.SetValue(sel.Name)
	p.renameInput.CursorEnd()
}

func (p *sessionPickerSurface) renameKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, pickerKeys.confirm):
		return p.commitRename(), nil
	case key.Matches(msg, pickerKeys.dismiss):
		p.cancelRename()
		return surfaceResult{}, nil
	}
	p.editRename(msg)
	return surfaceResult{}, nil
}

// commitRename treats an empty name as cancel: clearing a label drops a header-only named session.
func (p *sessionPickerSurface) commitRename() surfaceResult {
	id := p.renameID
	name := strings.TrimSpace(p.renameInput.Value())
	p.cancelRename()
	if id == "" || name == "" {
		return surfaceResult{}
	}
	if err := p.svc.RenameSavedSession(id, name); err != nil {
		p.notice = "Rename failed: " + err.Error()
		return surfaceResult{intent: noticeMsg{text: "Failed to rename session: " + err.Error(), style: errorStyle}}
	}
	p.applyRename(id, name)
	return surfaceResult{}
}

func (p *sessionPickerSurface) editRename(msg tea.KeyPressMsg) {
	p.renameInput, _ = p.renameInput.Update(normalizeRuneKey(msg))
}

func (p *sessionPickerSurface) cancelRename() {
	p.renaming = false
	p.renameInput = textinput.Model{}
	p.renameID = ""
}

// applyRename edits rows in place, keeping the cursor and scroll that recompute would reset.
func (p *sessionPickerSurface) applyRename(id, name string) {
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
func (p *sessionPickerSurface) itemHeight(i int) int {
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

// rowBudget gives the list everything the chrome leaves, since the picker owns the screen.
func (p *sessionPickerSurface) rowBudget() int {
	return max(p.maxHeight-5, 3)
}

// pageStep is how far pgup/pgdn move the cursor: a screenful of a plain picker's list.
func (p *sessionPickerSurface) pageStep() int {
	return pickerRowBudget(p.maxHeight, 2)
}

// sessionPickerWidth caps the content column so it stays readable on wide terminals.
const sessionPickerWidth = 100

func (p *sessionPickerSurface) view(width, maxHeight int) string {
	p.width, p.maxHeight = width, maxHeight
	return strings.TrimSuffix(p.panel(width), "\n")
}

func (p *sessionPickerSurface) panel(width int) string {
	if p.previewing {
		return p.previewView(width)
	}
	const title = "Resume a previous session"
	contentW := min(width, sessionPickerWidth)
	var body strings.Builder
	body.WriteString(p.listHead(contentW))

	if len(p.all) == 0 {
		body.WriteString(dimStyle.Render("No saved sessions. Press esc to start a new session.") + "\n")
		return panelView(title, body.String(), p.hint(), width)
	}
	if len(p.filtered) == 0 {
		body.WriteString(dimStyle.Render(fmt.Sprintf("No sessions match %q", strings.TrimSpace(p.query()))) + "\n")
		return panelView(title, body.String(), p.hint(), width)
	}

	p.writeRows(&body, p.rowBudget(), contentW, func(itemIdx int, selected bool) string {
		return strings.Join(p.rowLines(p.filtered[itemIdx], selected, contentW), "\n")
	}, nil)
	body.WriteString(p.positionLine(contentW) + "\n")
	return panelView(title, body.String(), p.hint(), width)
}

// listHead is everything above the list: the header and a refused rename's notice.
func (p *sessionPickerSurface) listHead(width int) string {
	head := p.headerRow(width) + "\n\n"
	if p.notice != "" {
		head += errorStyle.Render(p.notice) + "\n\n"
	}
	return head
}

// headerRow stacks the search box over the controls only when one row can't fit both.
func (p *sessionPickerSurface) headerRow(width int) string {
	controls := p.controlsLine()
	boxW := width - lipgloss.Width(controls) - 4
	if boxW < 24 {
		return searchField(p.focus == focusSearch, p.search, "Type to search…", width) + "\n" + controls
	}
	search := searchField(p.focus == focusSearch, p.search, "Type to search…", boxW)
	return lipgloss.JoinHorizontal(lipgloss.Center, search, "  ", controls)
}

func (p *sessionPickerSurface) controlsLine() string {
	scope := optionControl("Scope", []string{"Cwd", "All"}, int(p.scope), p.focus == focusFilter)
	order := optionControl("Sort", []string{"Updated", "Created"}, int(p.sortBy), p.focus == focusSort)
	return scope + "    " + order
}

// optionControl renders a toggle like "Scope: Cwd All", underlining the active value.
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

func (p *sessionPickerSurface) age(s SessionInfo) string {
	ts := s.UpdatedAt
	if p.sortBy == sortCreated {
		ts = s.CreatedAt
	}
	return format.CompactAgeSince(ts, p.now)
}

// sessionDetailIndent lines details up under the title: pointer (2) + age (8) + gap (2).
const sessionDetailIndent = "            "

// rowLines builds a session's screen lines; the count must match itemHeight.
func (p *sessionPickerSurface) rowLines(s SessionInfo, selected bool, width int) []string {
	age := dimStyle.Render(fmt.Sprintf("%-8s", p.age(s)))
	dot := statusDot(s) + " "
	var head string
	switch {
	case selected && p.renaming && s.Id == p.renameID:
		head = rowMarker(true) + age + dot + p.renameField(width)
	default:
		head = rowMarker(selected) + age + dot + rowText(s.Title(), selected)
	}
	sep := dimStyle.Render(" · ")
	var pullRequests []string
	for _, url := range s.PullRequests {
		pr := pullRequestLabel(url)
		if pr == "" {
			continue
		}
		part := dimStyle.Render(pr)
		if icon := pullRequestIcon(s.PullRequestStates[url]); icon != "" {
			part = icon + " " + part
		}
		pullRequests = append(pullRequests, part)
	}
	if len(pullRequests) > 0 {
		head += sep + strings.Join(pullRequests, sep)
	}
	if s.Archived {
		head += dimStyle.Render(" · archived")
	}
	lines := []string{head}
	if p.density == densityComfy {
		lines = append(lines, sessionDetailIndent+dimStyle.Render(p.metaLine(s)))
	}
	if selected && p.expanded {
		lines = append(lines, p.expandedLines(s)...)
	}
	// A multi-line row gets a trailing blank so rows read apart.
	if len(lines) > 1 {
		lines = append(lines, "")
	}
	return lines
}

// newRenameInput has no prompt and bold text, so the edited name reads like the row title.
func newRenameInput() textinput.Model {
	ti := baseTextInput()
	ti.Prompt = ""
	ti.Placeholder = "type a name…"
	styles := ti.Styles()
	styles.Focused.Text = styles.Focused.Text.Bold(true)
	ti.SetStyles(styles)
	return ti
}

func (p *sessionPickerSurface) renameField(width int) string {
	p.renameInput.SetWidth(max(width-lipgloss.Width(sessionDetailIndent), 1))
	return p.renameInput.View()
}

// statusDot leaves idle rows blank so the dots read as signal, not decoration.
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
		if s.WantsAnswer {
			return warnStyle.Render("needs an answer")
		}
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

func (p *sessionPickerSurface) metaLine(s SessionInfo) string {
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

func (p *sessionPickerSurface) expandedLines(s SessionInfo) []string {
	var lines []string
	add := func(label, val string) {
		if val != "" {
			lines = append(lines, sessionDetailIndent+dimStyle.Render(label+": "+val))
		}
	}
	add("status", statusLabel(s))
	add("workspace", s.Workspace)
	add("model", s.Model)
	for _, url := range s.PullRequests {
		if pullRequestLabel(url) == "" {
			continue
		}
		state := s.PullRequestStates[url]
		if icon := pullRequestIcon(state); icon != "" {
			lines = append(lines, sessionDetailIndent+dimStyle.Render("pull request: ")+icon+" "+dimStyle.Render(pullRequestStateName(state)+" · "+url))
			continue
		}
		add("pull request", url)
	}
	add("created", s.CreatedAt.Format("2006-01-02 15:04"))
	add("updated", s.UpdatedAt.Format("2006-01-02 15:04"))
	add("messages", strconv.Itoa(s.Messages))
	return lines
}

func (p *sessionPickerSurface) positionLine(width int) string {
	label := p.positionLabel()
	pad := max(width-len(label), 0)
	return strings.Repeat(" ", pad) + dimStyle.Render(label)
}

// hint takes two lines so the legend fits 80 columns.
func (p *sessionPickerSurface) hint() string {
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

// openPreview enters the read-only preview of the highlighted session.
func (p *sessionPickerSurface) openPreview() {
	sel, ok := p.selected()
	if !ok {
		return
	}
	p.preview = newSessionPreview(p.svc, sel, p.banner)
	p.previewing = true
}

// previewKey scrolls the preview, leaves it, or resumes its session.
func (p *sessionPickerSurface) previewKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, previewKeys.back):
		p.previewing = false
	case key.Matches(msg, previewKeys.resume):
		if _, ok := p.selected(); ok {
			return p.pick()
		}
		p.previewing = false
	default:
		p.preview.scrollKey(msg, p.previewRowBudget())
	}
	return surfaceResult{}, nil
}

func (p *sessionPickerSurface) previewHint() string {
	return "↑/↓ scroll · ctrl+home/end top/bottom · ctrl+t/esc back · enter resume"
}

// previewRowBudget caps visible preview lines so the transcript keeps some room.
func (p *sessionPickerSurface) previewRowBudget() int {
	return max(p.maxHeight-1, 3)
}

func (p *sessionPickerSurface) previewView(width int) string {
	return panelView(p.preview.title, p.preview.body(width, p.previewRowBudget()), p.previewHint(), width)
}
