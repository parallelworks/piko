package tui

import (
	"cmp"
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/internal/format"
	"github.com/parallelworks/piko/serverapi"
)

// centerStatus is the agents list's reading of a session's state, in tab order.
type centerStatus int

const (
	statusNeedsYou centerStatus = iota
	statusWorking
	statusReady
	statusInactive
	statusArchived
)

func classifySession(s SessionInfo) centerStatus {
	switch {
	case s.Archived:
		return statusArchived
	case s.Status == "awaiting_approval", failed(s):
		return statusNeedsYou
	case s.Status == "running" || s.Status == "live_elsewhere":
		return statusWorking
	case s.Hosted:
		return statusReady
	}
	return statusInactive
}

// failed is an idle session whose last turn ended in an error, which needs
// the user as much as an approval does.
func failed(s SessionInfo) bool { return s.Error != "" && s.Status == "" && !s.Archived }

// centerStatusLabel, centerStatusGlyph and centerStatusDot are the row's status, which spells a
// failure apart from the tab it sorts under.
func centerStatusLabel(s SessionInfo) string {
	if failed(s) {
		return "Error"
	}
	return classifySession(s).label()
}

func centerStatusGlyph(s SessionInfo) string {
	if failed(s) {
		return "!"
	}
	return classifySession(s).glyph()
}

func centerStatusDot(s SessionInfo) string {
	if failed(s) {
		return centerNeedsYouStyle.Render("!")
	}
	return classifySession(s).dot()
}

// tab names the status's filter tab and status group.
func (st centerStatus) tab() string {
	switch st {
	case statusNeedsYou:
		return "Needs you"
	case statusWorking:
		return "Working"
	case statusReady:
		return "Ready"
	case statusArchived:
		return "Archived"
	}
	return "Inactive"
}

// label is the status as a row and the details pane spell it.
func (st centerStatus) label() string {
	if st == statusNeedsYou {
		return "Needs input"
	}
	return st.tab()
}

func (st centerStatus) glyph() string {
	if st == statusNeedsYou || st == statusWorking {
		return "●"
	}
	return "○"
}

func (st centerStatus) dot() string {
	switch st {
	case statusNeedsYou:
		return centerNeedsYouStyle.Render(st.glyph())
	case statusWorking:
		return successStyle.Render(st.glyph())
	case statusReady:
		return centerReadyStyle.Render(st.glyph())
	}
	return dimStyle.Render(st.glyph())
}

// centerFilter is a tab: every session, or one status.
type centerFilter int

const (
	filterAll centerFilter = iota
	filterNeedsYou
	filterWorking
	filterReady
	filterInactive
	filterArchived
	filterCount
)

func (f centerFilter) admits(st centerStatus) bool {
	return f == filterAll || centerStatus(f-1) == st
}

// centerGroup cycles in this order; its name is what the settings file saves.
type centerGroup int

const (
	groupProject centerGroup = iota
	groupStatus
	groupModel
	groupCount
)

var centerGroupNames = [groupCount]string{"project", "status", "model"}

func parseCenterGroup(name string) centerGroup {
	if i := slices.Index(centerGroupNames[:], name); i >= 0 {
		return centerGroup(i)
	}
	return groupProject
}

func (g centerGroup) label() string {
	switch g {
	case groupStatus:
		return "Status"
	case groupModel:
		return "Model"
	}
	return "Project"
}

type centerMode int

const (
	modeList centerMode = iota
	modeHelp
	modeConfirm
)

// centerConfirm is an archive or delete waiting on its answer.
type centerConfirm struct {
	action string // "archive" or "delete"
	sel    SessionInfo
	cursor int // 0 is Cancel, 1 the action, which is where the dialog opens, and 2 a delete that removes the worktree
	// worktree is the one the session to delete works in, read while checking is set.
	worktree serverapi.SessionWorktree
	checking bool
}

// centerDetail is what the details pane shows beyond the listing: the session's
// last answer, read from its history once per update.
type centerDetail struct {
	updatedAt   time.Time
	lastMessage string
	err         bool
	// rendered is lastMessage as markdown at renderedW, kept so a frame does
	// not re-run glamour.
	rendered  []string
	renderedW int
}

type centerDetailMsg struct {
	id          string
	updatedAt   time.Time
	lastMessage string
	err         bool
}

type centerTickMsg struct{ gen int }

// centerWatchMsg is a dial of the change feed landing; centerChangedMsg the
// daemon reporting a list change, centerFeedLostMsg its feed dropping, and
// centerReconnectMsg the time to dial it again.
type (
	centerWatchMsg struct {
		gen     int
		changes <-chan SessionsChange
		stop    func()
		err     error
	}
	centerChangedMsg struct {
		gen     int
		change  SessionsChange
		changes <-chan SessionsChange
	}
	centerFeedLostMsg  struct{ gen int }
	centerReconnectMsg struct{ gen int }
)

// centerActionDoneMsg is an action run off the update loop landing; notice
// says why it failed.
type centerActionDoneMsg struct {
	gen    int
	notice string
}

// centerPatch is a change applied while a read was out, which the read's older
// snapshot must not undo.
type centerPatch struct {
	seq    int
	change SessionsChange
}

type centerListMsg struct {
	gen int
	// seq orders reads, so one that lands after a newer one is dropped.
	seq      int
	sessions []SessionInfo
	err      error
	// resync marks the periodic read, which re-arms its own timer.
	resync bool
}

type centerWorktreeFailedMsg struct{ err error }

// centerConfirmWorktreeMsg is the worktree of the session the delete dialog asks about.
type centerConfirmWorktreeMsg struct {
	gen      int
	id       string
	worktree serverapi.SessionWorktree
	err      error
}

// agentCenterDetachMsg asks the root to move this window to a blank session
// and then archive or delete the one it was in.
type agentCenterDetachMsg struct {
	action string
	sel    SessionInfo
	// worktreeRoot is the worktree a delete removes too.
	worktreeRoot string
	// stay leaves the window on the blank session instead of reopening the agents list.
	stay bool
}

// agentCenterNewMsg asks the root for a fresh session in workspace.
type agentCenterNewMsg struct{ workspace string }

const (
	// centerResyncEvery re-reads the list although the feed is quiet: a host
	// sharing the session store changes it without telling this daemon.
	centerResyncEvery   = 30 * time.Second
	centerReconnectWait = 2 * time.Second
	centerPageSize      = 10
	centerStatusW       = 11
	centerUpdatedW      = 9
	centerListMinW      = 46
	centerDetailW       = 38
	centerColumnsMinW   = 56 // narrower lists drop the Status and Updated columns
	centerGroupLabelW   = 64
)

// agentCenterSurface is `pw agents` and the /agents list: every session on
// this machine, filtered by status and grouped by project.
type agentCenterSurface struct {
	svc       SessionService
	workspace string
	banner    Banner
	// hidden is the window's hide set: h drops a session until it is opened
	// again or the window restarts, as nothing saves it.
	hidden map[string]bool
	keys   agentCenterKeyMap

	all  []SessionInfo
	rows []centerRow

	filter centerFilter
	group  centerGroup
	// pageOf is how many sessions each group lists, by group label; a group
	// not in it lists centerPageSize.
	pageOf map[string]int

	cursor int // index into rows; always a selectable row when any exists
	scroll int

	searching bool
	search    textinput.Model

	renaming    bool
	renameInput textinput.Model
	renameID    string

	naming        bool
	nameInput     textinput.Model
	nameWorkspace string

	mode    centerMode
	confirm centerConfirm
	busy    string // an action in flight, such as a worktree being created; keys wait it out
	// loaded is set once the first listing lands; the list opens on the
	// window's own session then.
	loaded bool

	notice string
	// stale is set while the change feed is down and the list may lag.
	stale     bool
	stopWatch func()
	details   map[string]centerDetail
	fetching  map[string]bool
	gen       int
	readSeq   int
	shownSeq  int
	reading   int
	patches   []centerPatch
	now       time.Time

	width, height int
}

type centerRowKind int

const (
	rowHeader centerRowKind = iota
	rowSession
	rowMore
	rowGap
)

type centerRow struct {
	kind  centerRowKind
	label string
	sess  SessionInfo
}

func newAgentCenterSurface(svc SessionService, workspace string, banner Banner, hidden map[string]bool) *agentCenterSurface {
	search := baseTextInput()
	search.Prompt = centerSearchPromptStyle.Render("Search › ")
	c := &agentCenterSurface{
		svc:       svc,
		workspace: workspace,
		banner:    banner,
		hidden:    hidden,
		group:     parseCenterGroup(svc.AgentsGrouping()),
		keys:      agentCenterKeys.withKeymap(svc.AgentsKeymap()),
		pageOf:    map[string]int{},
		search:    search,
		details:   map[string]centerDetail{},
		fetching:  map[string]bool{},
		now:       time.Now(),
	}
	c.rebuild("")
	return c
}

// centerGens numbers every opening and closing of an agents list across
// instances: messages reach every open surface, so a closed list's timers and
// feed must never carry a generation a later list also holds.
var centerGens atomic.Int64

// init subscribes to list changes and starts the first read and the resync
// loop, all off the update loop: over `pw piko attach` each is a round trip
// to another machine. A reopen retires the loops the last opening started.
func (c *agentCenterSurface) init() tea.Cmd {
	c.gen = int(centerGens.Add(1))
	return tea.Batch(c.watch(), c.fetchChanges(), c.scheduleRefresh())
}

func (c *agentCenterSurface) closed() {
	c.gen = int(centerGens.Add(1))
	if c.stopWatch != nil {
		c.stopWatch()
		c.stopWatch = nil
	}
}

// watch dials the change feed; the dial lands as a centerWatchMsg.
func (c *agentCenterSurface) watch() tea.Cmd {
	svc, gen := c.svc, c.gen
	return func() tea.Msg {
		changes, stop, err := svc.WatchSessions()
		return centerWatchMsg{gen: gen, changes: changes, stop: stop, err: err}
	}
}

// watched adopts a landed dial, or on failure marks the list stale and tries
// again shortly. A dial a closed list started is ended, not adopted.
func (c *agentCenterSurface) watched(msg centerWatchMsg) tea.Cmd {
	if msg.gen != c.gen {
		if msg.stop != nil {
			msg.stop()
		}
		return nil
	}
	if msg.err != nil {
		c.stale = true
		gen := c.gen
		return tea.Tick(centerReconnectWait, func(time.Time) tea.Msg { return centerReconnectMsg{gen: gen} })
	}
	if c.stopWatch != nil {
		c.stopWatch()
	}
	c.stale = false
	c.stopWatch = msg.stop
	return waitForChange(msg.changes, msg.gen)
}

// waitForChange delivers the next change; the surface re-arms it after each.
func waitForChange(changes <-chan SessionsChange, gen int) tea.Cmd {
	return func() tea.Msg {
		change, ok := <-changes
		if !ok {
			return centerFeedLostMsg{gen: gen}
		}
		return centerChangedMsg{gen: gen, change: change, changes: changes}
	}
}

func (*agentCenterSurface) id() string { return "agents" }

func (*agentCenterSurface) fullScreen() {}

func (c *agentCenterSurface) loading() bool { return c.busy != "" }

func (c *agentCenterSurface) scheduleRefresh() tea.Cmd {
	gen := c.gen
	return tea.Tick(centerResyncEvery, func(time.Time) tea.Msg { return centerTickMsg{gen: gen} })
}

func (c *agentCenterSurface) fetchList() tea.Cmd { return c.read(true) }

func (c *agentCenterSurface) fetchChanges() tea.Cmd { return c.read(false) }

func (c *agentCenterSurface) read(resync bool) tea.Cmd {
	c.readSeq++
	c.reading++
	svc, gen, seq := c.svc, c.gen, c.readSeq
	return func() tea.Msg {
		sessions, err := svc.AgentSessions()
		return centerListMsg{gen: gen, seq: seq, sessions: sessions, err: err, resync: resync}
	}
}

// listed shows a landed read, replaying the changes that arrived after it was
// sent, which its snapshot predates.
func (c *agentCenterSurface) listed(msg centerListMsg) {
	c.reading = max(c.reading-1, 0)
	switch {
	case msg.err != nil:
		if !c.loaded {
			c.notice = "Failed to list sessions: " + msg.err.Error()
		}
	case !c.renaming && msg.seq >= c.shownSeq:
		c.shownSeq = msg.seq
		sessions := msg.sessions
		for _, p := range c.patches {
			if p.seq >= msg.seq {
				sessions = patchSessions(sessions, p.change)
			}
		}
		c.setSessions(sessions)
		if !c.loaded {
			c.loaded = true
			if i := slices.IndexFunc(c.all, func(s SessionInfo) bool { return s.Current }); i >= 0 {
				c.rebuild(c.all[i].Id)
			}
		}
	}
	if c.reading == 0 {
		c.patches = nil
	}
}

// changed applies a change from the feed in place instead of listing every
// session again.
func (c *agentCenterSurface) changed(change SessionsChange) tea.Cmd {
	if change.Full || !c.loaded {
		return c.fetchChanges()
	}
	// A rename holds the list still; its end reads the list again.
	if c.renaming {
		return nil
	}
	if c.reading > 0 {
		c.patches = append(c.patches, centerPatch{seq: c.readSeq, change: change})
	}
	c.setSessions(patchSessions(c.all, change))
	return c.loadDetail()
}

// patchSessions replaces change's sessions in sessions with their new rows,
// newest first as the daemon lists them; one with no row is gone.
func patchSessions(sessions []SessionInfo, change SessionsChange) []SessionInfo {
	out := slices.DeleteFunc(slices.Clone(sessions), func(s SessionInfo) bool { return slices.Contains(change.Ids, s.Id) })
	out = append(out, change.Rows...)
	slices.SortStableFunc(out, func(a, b SessionInfo) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return out
}

// act runs an action off the update loop, holding keys until it lands so a
// second press cannot act on a list about to change.
func (c *agentCenterSurface) act(progress, failure string, run func() error) tea.Cmd {
	c.busy = progress
	gen := c.gen
	return func() tea.Msg {
		if err := run(); err != nil {
			return centerActionDoneMsg{gen: gen, notice: failure + err.Error()}
		}
		return centerActionDoneMsg{gen: gen}
	}
}

// setSessions keeps the highlighted session highlighted across a refresh, or
// highlights the row nearest it once it is gone, as after a delete.
func (c *agentCenterSurface) setSessions(sessions []SessionInfo) {
	c.all = slices.DeleteFunc(slices.Clone(sessions), func(s SessionInfo) bool { return c.hidden[s.Id] })
	c.now = time.Now()
	at := c.cursor
	if !c.rebuildKeepingSelection() && at >= 0 {
		c.cursor = c.nearestSelectable(at)
		c.followCursor()
	}
}

func (c *agentCenterSurface) matches(s SessionInfo) bool {
	q := strings.ToLower(strings.TrimSpace(c.search.Value()))
	return q == "" || sessionMatches(s, q)
}

// counts are per tab, over every listed session whatever the search.
func (c *agentCenterSurface) counts() [filterCount]int {
	var n [filterCount]int
	for _, s := range c.all {
		n[filterAll]++
		n[classifySession(s)+1]++
	}
	return n
}

func (c *agentCenterSurface) shown(s SessionInfo) bool {
	return c.matches(s) && c.filter.admits(classifySession(s))
}

// rebuild reports whether selID is still listed; when it is not, the first row is highlighted.
func (c *agentCenterSurface) rebuild(selID string) bool {
	totals := map[string]int{}
	for _, g := range c.groupSessions(c.all) {
		totals[g.label] = len(g.sessions)
	}
	var visible []SessionInfo
	for _, s := range c.all {
		if c.shown(s) {
			visible = append(visible, s)
		}
	}
	groups := c.groupSessions(visible)

	c.rows = c.rows[:0]
	for gi, g := range groups {
		if gi > 0 {
			c.rows = append(c.rows, centerRow{kind: rowGap})
		}
		count := strconv.Itoa(len(g.sessions))
		if all := totals[g.label]; all != len(g.sessions) {
			count += " of " + strconv.Itoa(all)
		}
		c.rows = append(c.rows, centerRow{kind: rowHeader, label: centerTruncate(g.label, centerGroupLabelW) + "  " + count})
		limit := cmp.Or(c.pageOf[g.label], centerPageSize)
		for _, s := range g.sessions[:min(limit, len(g.sessions))] {
			c.rows = append(c.rows, centerRow{kind: rowSession, sess: s})
		}
		if len(g.sessions) > limit {
			c.rows = append(c.rows, centerRow{kind: rowMore, label: g.label})
		}
	}

	c.cursor = -1
	for i, r := range c.rows {
		if r.kind == rowSession && r.sess.Id == selID {
			c.cursor = i
			break
		}
	}
	found := c.cursor >= 0
	if !found {
		c.cursor = c.firstSelectable()
	}
	c.followCursor()
	return found
}

type centerGroupRows struct {
	label    string
	sessions []SessionInfo
}

// groupSessions puts pinned sessions first, then groups the rest: projects and
// models alphabetically, statuses in tab order, newest first inside each. An
// archived pin loses its place on top, as on the web.
func (c *agentCenterSurface) groupSessions(sessions []SessionInfo) []centerGroupRows {
	sorted := slices.Clone(sessions)
	slices.SortStableFunc(sorted, func(a, b SessionInfo) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	var pinned []SessionInfo
	index := map[string]int{}
	var out []centerGroupRows
	for _, s := range sorted {
		if s.Pinned && !s.Archived {
			pinned = append(pinned, s)
			continue
		}
		label := c.groupLabel(s)
		i, ok := index[label]
		if !ok {
			i = len(out)
			index[label] = i
			out = append(out, centerGroupRows{label: label})
		}
		out[i].sessions = append(out[i].sessions, s)
	}
	if c.group == groupStatus {
		rank := func(label string) int {
			for st := statusNeedsYou; st <= statusArchived; st++ {
				if st.tab() == label {
					return int(st)
				}
			}
			return int(statusArchived) + 1
		}
		slices.SortStableFunc(out, func(a, b centerGroupRows) int { return rank(a.label) - rank(b.label) })
	} else {
		slices.SortStableFunc(out, func(a, b centerGroupRows) int { return strings.Compare(a.label, b.label) })
	}
	if len(pinned) > 0 {
		out = append([]centerGroupRows{{label: "Pinned", sessions: pinned}}, out...)
	}
	return out
}

func (c *agentCenterSurface) groupLabel(s SessionInfo) string {
	switch c.group {
	case groupStatus:
		return classifySession(s).tab()
	case groupModel:
		return cmp.Or(s.Model, "(no model)")
	}
	return cmp.Or(homePath(s.Workspace), "(no project)")
}

// centerTruncate keeps both ends of a long path, the parts that tell projects apart.
func centerTruncate(s string, width int) string {
	runes := []rune(s)
	if len(runes) <= width {
		return s
	}
	keep := width - 1
	head := keep / 2
	return string(runes[:head]) + "…" + string(runes[len(runes)-(keep-head):])
}

func selectable(r centerRow) bool { return r.kind == rowSession || r.kind == rowMore }

func (c *agentCenterSurface) firstSelectable() int {
	for i, r := range c.rows {
		if selectable(r) {
			return i
		}
	}
	return -1
}

// nearestSelectable is the selectable row closest to row i, the lower one on a tie.
func (c *agentCenterSurface) nearestSelectable(i int) int {
	i = min(i, len(c.rows)-1)
	for d := range len(c.rows) {
		for _, j := range []int{i + d, i - d} {
			if j >= 0 && j < len(c.rows) && selectable(c.rows[j]) {
				return j
			}
		}
	}
	return -1
}

func (c *agentCenterSurface) selected() (SessionInfo, bool) {
	if c.cursor < 0 || c.cursor >= len(c.rows) || c.rows[c.cursor].kind != rowSession {
		return SessionInfo{}, false
	}
	return c.rows[c.cursor].sess, true
}

func (c *agentCenterSurface) move(delta int) {
	if c.cursor < 0 {
		return
	}
	for i := c.cursor + delta; i >= 0 && i < len(c.rows); i += delta {
		if selectable(c.rows[i]) {
			c.cursor = i
			break
		}
	}
	c.followCursor()
}

func (c *agentCenterSurface) moveBy(steps int) {
	delta := 1
	if steps < 0 {
		delta, steps = -1, -steps
	}
	for range steps {
		c.move(delta)
	}
}

// listRows is how many list lines fit under the chrome.
func (c *agentCenterSurface) listRows() int {
	chrome := 6 // title, tabs, rule, column header, blank, footer
	if c.searching {
		chrome++
	}
	if c.notice != "" || c.busy != "" || c.stale {
		chrome += 2
	}
	return max(c.height-chrome, 3)
}

func (c *agentCenterSurface) followCursor() {
	budget := c.listRows()
	if c.cursor < 0 {
		c.scroll = 0
		return
	}
	// A group's header stays on screen with its first session.
	top := c.cursor
	for top > 0 && (c.rows[top-1].kind == rowHeader || c.rows[top-1].kind == rowGap) && c.cursor-top < 2 {
		top--
	}
	if top < c.scroll {
		c.scroll = top
	}
	if c.cursor >= c.scroll+budget {
		c.scroll = c.cursor - budget + 1
	}
	c.scroll = max(min(c.scroll, len(c.rows)-budget), 0)
}

func (c *agentCenterSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if c.busy != "" {
			return surfaceResult{}, nil
		}
		res, cmd := c.handleKey(msg)
		if res.close || res.intent != nil || res.push != nil {
			return res, cmd
		}
		return res, tea.Batch(cmd, c.loadDetail())
	case centerTickMsg:
		if msg.gen != c.gen {
			return surfaceResult{}, nil
		}
		return surfaceResult{}, c.fetchList()
	case centerWatchMsg:
		return surfaceResult{}, c.watched(msg)
	case centerChangedMsg:
		if msg.gen != c.gen {
			return surfaceResult{}, nil
		}
		return surfaceResult{}, tea.Batch(c.changed(msg.change), waitForChange(msg.changes, msg.gen))
	case centerFeedLostMsg:
		if msg.gen != c.gen {
			return surfaceResult{}, nil
		}
		c.stale = true
		gen := c.gen
		return surfaceResult{}, tea.Tick(centerReconnectWait, func(time.Time) tea.Msg { return centerReconnectMsg{gen: gen} })
	case centerReconnectMsg:
		if msg.gen != c.gen {
			return surfaceResult{}, nil
		}
		// What changed while the feed was down never arrives, so read it now.
		return surfaceResult{}, tea.Batch(c.watch(), c.fetchChanges())
	case centerListMsg:
		if msg.gen != c.gen {
			return surfaceResult{}, nil
		}
		c.listed(msg)
		if msg.resync {
			return surfaceResult{}, tea.Batch(c.scheduleRefresh(), c.loadDetail())
		}
		return surfaceResult{}, c.loadDetail()
	case centerDetailMsg:
		delete(c.fetching, msg.id)
		c.details[msg.id] = centerDetail{updatedAt: msg.updatedAt, lastMessage: msg.lastMessage, err: msg.err}
	case fsReflowMsg:
		for id, d := range c.details {
			d.renderedW = 0
			c.details[id] = d
		}
	case centerWorktreeFailedMsg:
		c.busy = ""
		c.notice = "New worktree failed: " + msg.err.Error()
	case centerConfirmWorktreeMsg:
		if msg.gen != c.gen || c.mode != modeConfirm || c.confirm.action != "delete" || c.confirm.sel.Id != msg.id {
			return surfaceResult{}, nil
		}
		c.confirm.checking = false
		// Without it the dialog offers only the delete that keeps the worktree.
		if msg.err == nil {
			c.confirm.worktree = msg.worktree
		}
	case centerActionDoneMsg:
		if msg.gen != c.gen {
			return surfaceResult{}, nil
		}
		c.busy = ""
		c.notice = msg.notice
		return surfaceResult{}, c.fetchChanges()
	}
	return surfaceResult{}, nil
}

// loadDetail reads the highlighted session's history unless it is cached for
// the session's current update.
func (c *agentCenterSurface) loadDetail() tea.Cmd {
	sel, ok := c.selected()
	if !ok || c.fetching[sel.Id] {
		return nil
	}
	if d, ok := c.details[sel.Id]; ok && d.updatedAt.Equal(sel.UpdatedAt) {
		return nil
	}
	c.fetching[sel.Id] = true
	svc := c.svc
	return func() tea.Msg {
		items, err := svc.SessionHistory(sel.Id)
		return centerDetailMsg{id: sel.Id, updatedAt: sel.UpdatedAt, lastMessage: lastAssistantText(items), err: err != nil}
	}
}

func lastAssistantText(items []HistoryItem) string {
	for _, item := range slices.Backward(items) {
		if item.Kind == "assistant" && strings.TrimSpace(item.Text) != "" {
			return item.Text
		}
	}
	return ""
}

func (c *agentCenterSurface) handleKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch c.mode {
	case modeHelp:
		if key.Matches(msg, pickerKeys.dismiss, c.keys.help) {
			c.mode = modeList
		}
		return surfaceResult{}, nil
	case modeConfirm:
		return c.confirmKey(msg)
	}
	if c.renaming {
		return c.renameKey(msg)
	}
	if c.naming {
		return c.worktreeNameKey(msg)
	}
	if c.searching {
		return c.searchKey(msg)
	}
	c.notice = ""
	switch {
	case key.Matches(msg, pickerKeys.dismiss):
		return surfaceResult{close: true, intent: sessionPickedMsg{}}, nil
	case key.Matches(msg, pickerKeys.up), key.Matches(msg, sessionPickerKeys.prev):
		c.move(-1)
	case key.Matches(msg, pickerKeys.down), key.Matches(msg, sessionPickerKeys.next):
		c.move(1)
	case msg.String() == "pgup":
		c.moveBy(-max(c.listRows()-2, 1))
	case msg.String() == "pgdown":
		c.moveBy(max(c.listRows()-2, 1))
	case key.Matches(msg, c.keys.nextFilter):
		c.filter = (c.filter + 1) % filterCount
		c.rebuildKeepingSelection()
	case key.Matches(msg, c.keys.prevFilter):
		c.filter = (c.filter + filterCount - 1) % filterCount
		c.rebuildKeepingSelection()
	case key.Matches(msg, c.keys.group):
		c.group = (c.group + 1) % groupCount
		c.svc.SetAgentsGrouping(centerGroupNames[c.group])
		c.rebuildKeepingSelection()
	case key.Matches(msg, c.keys.search):
		c.searching = true
		c.search.Focus()
	case key.Matches(msg, c.keys.help):
		c.mode = modeHelp
	case key.Matches(msg, pickerKeys.confirm, c.keys.open):
		return c.open()
	case key.Matches(msg, c.keys.newSession):
		return surfaceResult{close: true, intent: agentCenterNewMsg{workspace: c.targetWorkspace()}}, nil
	case key.Matches(msg, c.keys.newWorktree):
		c.beginWorktreeName()
	case key.Matches(msg, c.keys.resume):
		picker := newSessionPickerSurface(c.svc, c.workspace, c.banner, scopeAll)
		picker.stacked = true
		return surfaceResult{push: picker}, nil
	case key.Matches(msg, c.keys.fork):
		return c.fork()
	case key.Matches(msg, c.keys.rename):
		c.beginRename()
	case key.Matches(msg, c.keys.pin):
		return surfaceResult{}, c.togglePin()
	case key.Matches(msg, c.keys.stop):
		return surfaceResult{}, c.stop()
	case key.Matches(msg, c.keys.archive):
		if sel, ok := c.selected(); ok && sel.Archived {
			return surfaceResult{}, c.restore(sel)
		}
		c.askConfirm("archive")
	case key.Matches(msg, c.keys.hide):
		c.hide()
	case key.Matches(msg, c.keys.remove):
		c.askConfirm("delete")
		if c.mode != modeConfirm {
			return surfaceResult{}, nil
		}
		if !c.confirm.sel.Current && c.confirm.sel.Title() == emptySessionTitle {
			return c.applyConfirm()
		}
		return surfaceResult{}, c.loadConfirmWorktree()
	}
	return surfaceResult{}, nil
}

// loadConfirmWorktree reads the worktree of the session the delete dialog asks about, so it can offer to remove it.
func (c *agentCenterSurface) loadConfirmWorktree() tea.Cmd {
	c.confirm.checking = true
	svc, id, gen := c.svc, c.confirm.sel.Id, c.gen
	return func() tea.Msg {
		wt, err := svc.SessionWorktree(id)
		return centerConfirmWorktreeMsg{gen: gen, id: id, worktree: wt, err: err}
	}
}

func (c *agentCenterSurface) rebuildKeepingSelection() bool {
	selID := ""
	if sel, ok := c.selected(); ok {
		selID = sel.Id
	}
	return c.rebuild(selID)
}

// searchKey edits the query; the arrows still move, enter opens what they
// landed on, and leaving search drops the query.
func (c *agentCenterSurface) searchKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	// Typed text belongs to the query: a printable search key such as / is a
	// character of the path being searched for.
	case key.Matches(msg, pickerKeys.dismiss), key.Matches(msg, c.keys.search) && msg.Text == "":
		c.endSearch()
		return surfaceResult{}, nil
	case key.Matches(msg, pickerKeys.up):
		c.move(-1)
		return surfaceResult{}, nil
	case key.Matches(msg, pickerKeys.down):
		c.move(1)
		return surfaceResult{}, nil
	case key.Matches(msg, pickerKeys.confirm):
		res, cmd := c.open()
		if res.close {
			c.endSearch()
		}
		return res, cmd
	}
	before := c.search.Value()
	c.search, _ = c.search.Update(normalizeRuneKey(msg))
	if c.search.Value() != before {
		clear(c.pageOf)
		c.rebuild("")
	}
	return surfaceResult{}, nil
}

func (c *agentCenterSurface) endSearch() {
	c.searching = false
	c.search.SetValue("")
	c.search.Blur()
	c.rebuildKeepingSelection()
}

func (c *agentCenterSurface) targetWorkspace() string {
	if sel, ok := c.selected(); ok && sel.Workspace != "" {
		return sel.Workspace
	}
	return c.workspace
}

func (c *agentCenterSurface) open() (surfaceResult, tea.Cmd) {
	if c.cursor >= 0 && c.cursor < len(c.rows) && c.rows[c.cursor].kind == rowMore {
		// Land on the first session the new page reveals, below the last one shown.
		last := ""
		for i := c.cursor - 1; i >= 0; i-- {
			if c.rows[i].kind == rowSession {
				last = c.rows[i].sess.Id
				break
			}
		}
		group := c.rows[c.cursor].label
		c.pageOf[group] = cmp.Or(c.pageOf[group], centerPageSize) + centerPageSize
		c.rebuild(last)
		c.move(1)
		return surfaceResult{}, nil
	}
	sel, ok := c.selected()
	if !ok {
		return surfaceResult{}, nil
	}
	if sel.Current {
		return surfaceResult{close: true, intent: sessionPickedMsg{}}, nil
	}
	if sel.Status == "live_elsewhere" {
		return surfaceResult{push: newSnapshotSurface(c.svc, sel, c.banner)}, nil
	}
	return surfaceResult{close: true, intent: sessionPickedMsg{sel: sel, ok: true}}, nil
}

// beginWorktreeName asks which worktree of the highlighted project the new session works in.
func (c *agentCenterSurface) beginWorktreeName() {
	c.naming = true
	c.nameWorkspace = c.targetWorkspace()
	c.nameInput = baseTextInput()
	c.nameInput.Prompt = centerSearchPromptStyle.Render("New worktree in " + homePath(c.nameWorkspace) + " › ")
	c.nameInput.Placeholder = "empty for a random name"
}

func (c *agentCenterSurface) worktreeNameKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, pickerKeys.dismiss):
		c.naming = false
		return surfaceResult{}, nil
	case key.Matches(msg, pickerKeys.confirm):
		c.naming = false
		return c.newWorktree(strings.TrimSpace(c.nameInput.Value()))
	}
	c.nameInput, _ = c.nameInput.Update(normalizeRuneKey(msg))
	return surfaceResult{}, nil
}

// newWorktree opens the worktree off the update loop, since git checks out
// the whole tree; its success is a pick the root handles directly.
func (c *agentCenterSurface) newWorktree(name string) (surfaceResult, tea.Cmd) {
	c.busy = "Opening worktree…"
	svc, workspace := c.svc, c.nameWorkspace
	return surfaceResult{}, func() tea.Msg {
		info, err := svc.NewWorktreeSession(workspace, name)
		if err != nil {
			return centerWorktreeFailedMsg{err: err}
		}
		return sessionPickedMsg{sel: info, ok: true, worktree: true}
	}
}

// fork copies the session off the update loop; its success is a pick the
// root handles directly, like a new worktree's.
func (c *agentCenterSurface) fork() (surfaceResult, tea.Cmd) {
	sel, ok := c.selected()
	if !ok {
		return surfaceResult{}, nil
	}
	c.busy = "Forking task…"
	svc, gen := c.svc, c.gen
	return surfaceResult{}, func() tea.Msg {
		id, err := svc.ForkSavedSession(sel.Id)
		if err != nil {
			return centerActionDoneMsg{gen: gen, notice: "Fork failed: " + err.Error()}
		}
		forked := sel
		forked.Id, forked.Current, forked.Status, forked.Hosted, forked.LiveHost, forked.Pinned = id, false, "", false, "", false
		forked.Name = cmp.Or(sel.Name, sel.AutoName, sel.Preview) + " (fork)"
		return sessionPickedMsg{sel: forked, ok: true}
	}
}

func (c *agentCenterSurface) togglePin() tea.Cmd {
	sel, ok := c.selected()
	if !ok {
		return nil
	}
	svc := c.svc
	progress := "Pinning task…"
	if sel.Pinned {
		progress = "Unpinning task…"
	}
	return c.act(progress, "Pin failed: ", func() error { return svc.PinSession(sel.Id, !sel.Pinned) })
}

func (c *agentCenterSurface) stop() tea.Cmd {
	sel, ok := c.selected()
	if !ok {
		return nil
	}
	switch sel.Status {
	case "running", "awaiting_approval":
	case "live_elsewhere":
		c.notice = "That task is running on " + cmp.Or(sel.LiveHost, "another host") + "; stop it there."
		return nil
	default:
		c.notice = "Nothing is running in that session."
		return nil
	}
	svc := c.svc
	return c.act("Stopping task…", "Stop failed: ", func() error { return svc.StopSession(sel.Id) })
}

// restore asks nothing first: unlike an archive, it stops no work.
func (c *agentCenterSurface) restore(sel SessionInfo) tea.Cmd {
	svc := c.svc
	return c.act("Restoring task…", "Could not restore task: ", func() error { return svc.UnarchiveSession(sel.Id) })
}

func (c *agentCenterSurface) hide() {
	sel, ok := c.selected()
	if !ok {
		return
	}
	c.hidden[sel.Id] = true
	c.setSessions(c.all)
}

func (c *agentCenterSurface) askConfirm(action string) {
	sel, ok := c.selected()
	if !ok {
		return
	}
	c.confirm = centerConfirm{action: action, sel: sel, cursor: 1}
	c.mode = modeConfirm
}

// confirmKey answers the dialog. A digit picks its option, except that 2 and 3
// only highlight a delete, so deleting always takes enter.
func (c *agentCenterSurface) confirmKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, pickerKeys.dismiss):
		c.mode = modeList
	case key.Matches(msg, pickerKeys.up):
		c.confirm.cursor = max(c.confirm.cursor-1, 0)
	case key.Matches(msg, pickerKeys.down):
		c.confirm.cursor = min(c.confirm.cursor+1, len(c.confirmOptions())-1)
	case msg.String() == "1":
		c.mode = modeList
	case msg.String() == "2":
		c.confirm.cursor = 1
		if c.confirm.action != "delete" {
			return c.applyConfirm()
		}
	case msg.String() == "3" && len(c.confirmOptions()) > 2:
		c.confirm.cursor = 2
	case key.Matches(msg, pickerKeys.confirm):
		if c.confirm.cursor == 0 {
			c.mode = modeList
			return surfaceResult{}, nil
		}
		return c.applyConfirm()
	}
	return surfaceResult{}, nil
}

// confirmOptions are the dialog's answers, Cancel first.
func (c *agentCenterSurface) confirmOptions() []string {
	switch {
	case c.confirm.action == "archive":
		return []string{"Cancel", "Archive task and child agents"}
	case c.confirm.worktree.Removable:
		return []string{"Cancel", "Permanently delete task and child agents, keep the worktree", "Permanently delete task, child agents and the worktree"}
	}
	return []string{"Cancel", "Permanently delete task and child agents"}
}

// applyConfirm acts on the answered dialog. The window's own session is
// left first, so the window never shows one that is gone.
func (c *agentCenterSurface) applyConfirm() (surfaceResult, tea.Cmd) {
	c.mode = modeList
	sel := c.confirm.sel
	root := ""
	if c.confirm.action == "delete" && c.confirm.cursor == 2 {
		root = c.confirm.worktree.Root
	}
	if sel.Current {
		return surfaceResult{close: true, intent: agentCenterDetachMsg{action: c.confirm.action, sel: sel, worktreeRoot: root}}, nil
	}
	svc, action := c.svc, c.confirm.action
	run, progress := func() error { return svc.ArchiveSession(sel.Id) }, "Archiving task…"
	if action == "delete" {
		run, progress = func() error { return svc.DeleteSavedSession(sel.Id, root) }, "Deleting task…"
	}
	if action == "archive" {
		c.stepOff()
	}
	return surfaceResult{}, c.act(progress, "Could not "+action+" task: ", run)
}

// stepOff moves the highlight to the next task, or else the one above: an
// archived task can stay listed, and a second a on it would restore it.
func (c *agentCenterSurface) stepOff() {
	at := c.cursor
	c.move(1)
	if c.cursor == at {
		c.move(-1)
	}
}

func (c *agentCenterSurface) beginRename() {
	sel, ok := c.selected()
	if !ok {
		return
	}
	c.renaming = true
	c.renameID = sel.Id
	c.renameInput = newRenameInput()
	c.renameInput.SetValue(sel.Name)
	c.renameInput.CursorEnd()
}

func (c *agentCenterSurface) renameKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, pickerKeys.dismiss):
		c.renaming = false
		// Reads and changes that landed during the rename were dropped.
		return surfaceResult{}, c.fetchChanges()
	case key.Matches(msg, pickerKeys.confirm):
		c.renaming = false
		name := strings.TrimSpace(c.renameInput.Value())
		if name == "" {
			return surfaceResult{}, c.fetchChanges()
		}
		svc, id := c.svc, c.renameID
		return surfaceResult{}, c.act("Renaming task…", "Rename failed: ", func() error { return svc.RenameSavedSession(id, name) })
	}
	c.renameInput, _ = c.renameInput.Update(normalizeRuneKey(msg))
	return surfaceResult{}, nil
}

func (c *agentCenterSurface) view(width, height int) string {
	c.width, c.height = width, height
	c.followCursor()
	var body string
	switch c.mode {
	case modeHelp:
		body = c.helpView(width)
	default:
		body = c.listView(width)
	}
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	footer := c.footer()
	for len(lines) < height-1 {
		lines = append(lines, "")
	}
	if len(lines) > height-1 {
		lines = lines[:max(height-1, 0)]
	}
	if c.mode == modeConfirm {
		listW, _ := centerPaneWidths(width)
		overlay(lines, strings.Split(c.confirmView(listW), "\n"), 2, listW)
	}
	return strings.Join(append(lines, footer), "\n")
}

func keyHint(k, desc string) string { return boldStyle.Render(k) + " " + dimStyle.Render(desc) }

func (c *agentCenterSurface) footer() string {
	var hints []string
	sep := "  "
	switch {
	case c.mode == modeHelp:
		hints = []string{keyHint("esc", "back")}
	case c.mode == modeConfirm:
		return ""
	case c.renaming:
		hints = []string{keyHint("esc", "back"), keyHint("enter", "rename")}
	case c.naming, c.searching:
		hints = []string{keyHint("esc", "back"), keyHint("enter", "open")}
	default:
		hints = []string{keyHint(keyLabel(c.keys.help), "help"), keyHint("esc", "back"), keyHint("↑/↓", "move"), keyHint("enter", "open"), keyHint(keyLabel(c.keys.newSession), "new")}
	}
	return "  " + strings.Join(hints, sep)
}

func (c *agentCenterSurface) headerLines(width int) []string {
	title := "  " + boldStyle.Render("Agent command center") + "   " + dimStyle.Render("Group: "+c.group.label()) + "  " + boldStyle.Render("g")
	counts := c.counts()
	labels := make([]string, 0, filterCount)
	for f := range filterCount {
		label := "All"
		if f > filterAll {
			label = centerStatus(f - 1).tab()
		}
		labels = append(labels, fmt.Sprintf("%s %d", label, counts[f]))
	}
	tabLine := "  " + strings.Join(tabLabels(labels, int(c.filter)), " ")
	hint := keyHint(c.filterLabel(), "filter")
	if pad := width - lipgloss.Width(tabLine) - lipgloss.Width(hint) - 2; pad > 0 {
		tabLine += strings.Repeat(" ", pad) + hint
	}
	lines := []string{title, tabLine, "  " + dimStyle.Render(strings.Repeat("─", max(width-4, 1)))}
	switch {
	case c.naming:
		c.nameInput.SetWidth(max(width-4-lipgloss.Width(c.nameInput.Prompt), 1))
		lines = append(lines, "  "+c.nameInput.View())
	case c.searching:
		c.search.SetWidth(max(width-4-lipgloss.Width(c.search.Prompt), 1))
		lines = append(lines, "  "+c.search.View())
	}
	switch {
	case c.busy != "":
		lines = append(lines, "  "+dimStyle.Render(c.busy), "")
	case c.stale:
		lines = append(lines, "  "+dimStyle.Render("Reconnecting — agent list is stale"), "")
	case c.notice != "":
		lines = append(lines, "  "+warnStyle.Render(ansi.Truncate(c.notice, max(width-4, 1), "…")), "")
	}
	return lines
}

// centerPaneWidths splits the body between the list and, when there is room,
// the details pane.
func centerPaneWidths(width int) (list, detail int) {
	body := width - 4
	if body >= centerListMinW+3+centerDetailW {
		return body - 3 - centerDetailW, centerDetailW
	}
	return body, 0
}

func (c *agentCenterSurface) listView(width int) string {
	lines := c.headerLines(width)
	listW, detailW := centerPaneWidths(width)
	listLines := c.listLines(listW)
	if detailW == 0 {
		for _, l := range listLines {
			lines = append(lines, "  "+l)
		}
		return strings.Join(lines, "\n")
	}
	detail := c.detailLines(detailW)
	n := max(len(listLines), c.listRows()+1)
	sep := dimStyle.Render("│")
	for i := range n {
		left, right := "", ""
		if i < len(listLines) {
			left = listLines[i]
		}
		if i < len(detail) {
			right = detail[i]
		}
		lines = append(lines, "  "+padRight(left, listW)+" "+sep+" "+right)
	}
	return strings.Join(lines, "\n")
}

// listLines draws the column header and the visible window of rows, each at
// most width columns wide.
func (c *agentCenterSurface) listLines(width int) []string {
	columns := width >= centerColumnsMinW
	titleW := width - 4
	head := "    Tasks"
	if columns {
		titleW = max(width-centerStatusW-centerUpdatedW-4, 8)
		head = "    " + padRight("Tasks", titleW) + padRight("Status", centerStatusW) + padLeft("Updated", centerUpdatedW)
	}
	out := []string{dimStyle.Render(head)}
	if len(c.all) == 0 {
		return append(out, "", dimStyle.Render("  No sessions yet. Press n to start one."))
	}
	if len(c.rows) == 0 {
		return append(out, "", dimStyle.Render("  No sessions match."))
	}
	budget := c.listRows()
	end := min(c.scroll+budget, len(c.rows))
	for i := c.scroll; i < end; i++ {
		out = append(out, c.rowLine(c.rows[i], i == c.cursor, width, titleW, columns))
	}
	return out
}

func (c *agentCenterSurface) rowLine(r centerRow, selected bool, width, titleW int, columns bool) string {
	switch r.kind {
	case rowGap:
		return ""
	case rowHeader:
		return dimStyle.Render(ansi.Truncate(r.label, width, "…"))
	case rowMore:
		if selected {
			return centerSelectedStyle.Render(padRight(pickerPointer+"  Show more", width))
		}
		return "    Show more"
	}
	s := r.sess
	if selected && c.renaming && s.Id == c.renameID {
		c.renameInput.SetWidth(max(titleW-1, 1))
		return pickerPointer + centerStatusDot(s) + " " + c.renameInput.View()
	}
	// One column short, as the rename field is, so a clipped title never touches its status.
	title := padRight(ansi.Truncate(sanitizeLabel(s.Title()), titleW-1, "…"), titleW)
	meta := ""
	if columns {
		meta = padRight(centerStatusLabel(s), centerStatusW) + padLeft(format.CompactAgeSince(s.UpdatedAt, c.now), centerUpdatedW)
	}
	if selected {
		return centerSelectedStyle.Render(padRight(pickerPointer+centerStatusGlyph(s)+" "+title+meta, width))
	}
	return "  " + centerStatusDot(s) + " " + sessionColorStyle(s.Id).Render(title) + dimStyle.Render(meta)
}

// sessionColorStyle gives each session a stable title color, so one task is
// easy to follow across refreshes and regroupings.
func sessionColorStyle(id string) lipgloss.Style {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return lipgloss.NewStyle().Foreground(lipgloss.Color(centerTitleColors[h.Sum32()%uint32(len(centerTitleColors))]))
}

var centerTitleColors = []string{"2", "3", "4", "5", "6", "10", "11", "12", "13", "14"}

func padRight(s string, w int) string {
	return s + strings.Repeat(" ", max(w-lipgloss.Width(s), 0))
}

func padLeft(s string, w int) string {
	return strings.Repeat(" ", max(w-lipgloss.Width(s), 0)) + s
}

// pullRequestDetailLine links the pull request between its state icon and name; the label gives up width first.
func pullRequestDetailLine(url, state, label string, width int) string {
	icon := pullRequestIcon(state)
	if icon == "" {
		return hyperlink(url, ansi.Truncate(label, width, "…"))
	}
	suffix := dimStyle.Render(" · " + pullRequestStateName(state))
	room := max(width-lipgloss.Width(icon)-1-lipgloss.Width(suffix), 1)
	return icon + " " + hyperlink(url, ansi.Truncate(label, room, "…")) + suffix
}

func (c *agentCenterSurface) detailLines(width int) []string {
	out := []string{boldStyle.Render("Task details"), ""}
	sel, ok := c.selected()
	if !ok {
		return out
	}
	wrap := func(s string) []string { return strings.Split(ansi.Wrap(s, width, ""), "\n") }
	st := classifySession(sel)
	out = append(out, wrap(sessionColorStyle(sel.Id).Bold(true).Render(sanitizeLabel(sel.Title())))...)
	status := centerStatusDot(sel) + " " + centerStatusLabel(sel)
	if sel.Status == "live_elsewhere" && sel.LiveHost != "" {
		status += dimStyle.Render(" on " + sel.LiveHost)
	}
	out = append(out, status, "")

	if sel.Model != "" {
		out = append(out, dimStyle.Render("Model: ")+sel.Model)
	}
	if sel.Effort != "" {
		out = append(out, dimStyle.Render("Reasoning: ")+sel.Effort)
	}
	if in, outTok := sel.Tokens[0], sel.Tokens[1]; in+outTok > 0 {
		out = append(out, dimStyle.Render("Tokens: ")+compactCount(in)+" in · "+compactCount(outTok)+" out")
	}
	out = append(out, "", dimStyle.Render("Project"))
	out = append(out, wrap(cmp.Or(sel.Workspace, "—"))...)
	if sel.Branch != "" {
		out = append(out, "", dimStyle.Render("Branch"))
		out = append(out, wrap(sel.Branch)...)
	}
	var pullRequests []string
	// The heading says merge requests only when every one is GitLab's.
	heading := "Merge request"
	for _, url := range sel.PullRequests {
		ref, ok := serverapi.ParsePullRequestURL(url)
		if !ok {
			continue
		}
		if ref.Forge != serverapi.ForgeGitLab {
			heading = "Pull request"
		}
		pullRequests = append(pullRequests, pullRequestDetailLine(url, sel.PullRequestStates[url], ref.Label(), width))
	}
	if len(pullRequests) > 0 {
		if len(pullRequests) > 1 {
			heading += "s"
		}
		out = append(out, "", dimStyle.Render(heading))
		out = append(out, pullRequests...)
	}

	out = append(out, "")
	switch {
	case failed(sel):
		out = append(out, warnStyle.Render("Needs attention"), "Task encountered an error.")
		for i, l := range wrap(sanitizeLabel(sel.Error)) {
			if i == 4 {
				out = append(out, dimStyle.Render("…"))
				break
			}
			out = append(out, dimStyle.Render(l))
		}
	case st == statusNeedsYou:
		waiting := "Waiting for approval."
		if sel.WantsAnswer {
			waiting = "Waiting for an answer."
		}
		out = append(out, warnStyle.Render("Needs attention"), waiting, dimStyle.Render("Open task to review."))
	default:
		out = append(out, dimStyle.Render("Last message"))
		d, cached := c.details[sel.Id]
		switch {
		case !cached:
			out = append(out, dimStyle.Render("Loading…"))
		case d.err:
			out = append(out, dimStyle.Render("Could not read the session."))
		case d.lastMessage == "":
			out = append(out, dimStyle.Render("No reply yet."))
		default:
			if d.renderedW != width {
				d.rendered = renderLastMessage(d.lastMessage, width)
				d.renderedW = width
				c.details[sel.Id] = d
			}
			out = append(out, d.rendered...)
		}
	}

	out = append(out, "", dimStyle.Render("Prompt"))
	if sel.Preview == "" {
		return append(out, dimStyle.Render("No prompt available."))
	}
	prompt := wrap(sanitizeLabel(sel.Preview))
	if len(prompt) > 2 {
		prompt = append(prompt[:2], "…")
	}
	return append(out, prompt...)
}

// renderLastMessage renders a reply as markdown, cut to the pane's width and to
// its first lines.
func renderLastMessage(text string, width int) []string {
	msgLines := strings.Split(strings.Trim(RenderMarkdown(text, width), "\n"), "\n")
	const maxMsgLines = 12
	if len(msgLines) > maxMsgLines {
		msgLines = append(msgLines[:maxMsgLines], dimStyle.Render("…"))
	}
	for i, l := range msgLines {
		msgLines[i] = ansi.Truncate(strings.TrimRight(l, " "), width, "")
	}
	return msgLines
}

func (c *agentCenterSurface) filterLabel() string {
	next, prev := keyLabel(c.keys.nextFilter), keyLabel(c.keys.prevFilter)
	if next == "tab" && prev == "⇧tab" {
		return "tab/⇧tab"
	}
	return next + "/" + prev
}

func (c *agentCenterSurface) helpView(width int) string {
	lines := c.headerLines(width)
	lines = append(lines, "  "+boldStyle.Render("Task shortcuts"), "")
	columns := []struct {
		title string
		rows  [][2]string
	}{
		{"Navigate", [][2]string{{"↑", "Up"}, {"↓", "Down"}, {"enter", "Open"}, {"pgup", "Page up"}, {"pgdn", "Page down"}, {"^c", "Quit"}}},
		{"Tasks", [][2]string{
			{keyLabel(c.keys.newSession), "New"}, {keyLabel(c.keys.newWorktree), "New worktree"},
			{keyLabel(c.keys.resume), "Resume"}, {keyLabel(c.keys.fork), "Fork"},
			{keyLabel(c.keys.rename), "Rename"}, {keyLabel(c.keys.pin), "Pin/unpin"},
			{keyLabel(c.keys.stop), "Stop"}, {keyLabel(c.keys.archive), "Archive/restore"},
			{keyLabel(c.keys.hide), "Hide"}, {keyLabel(c.keys.remove), "Delete"},
		}},
		{"View", [][2]string{{c.filterLabel(), "Filter"}, {keyLabel(c.keys.search), "Search"}, {keyLabel(c.keys.group), "Group"}}},
	}
	rendered := make([][]string, len(columns))
	widths := make([]int, len(columns))
	rows := 0
	for i, col := range columns {
		keyW := 0
		for _, r := range col.rows {
			keyW = max(keyW, lipgloss.Width(r[0]))
		}
		cells := []string{boldStyle.Render(col.title)}
		for _, r := range col.rows {
			cells = append(cells, accentStyle.Render(padRight(r[0], keyW))+"  "+r[1])
		}
		for _, cell := range cells {
			widths[i] = max(widths[i], lipgloss.Width(cell))
		}
		rendered[i] = cells
		rows = max(rows, len(cells))
	}
	for r := range rows {
		var b strings.Builder
		b.WriteString("  ")
		for i, cells := range rendered {
			cell := ""
			if r < len(cells) {
				cell = cells[r]
			}
			if i < len(rendered)-1 {
				cell = padRight(cell, widths[i]+4)
			}
			b.WriteString(cell)
		}
		lines = append(lines, b.String())
	}
	return strings.Join(lines, "\n")
}

// confirmView draws the archive or delete dialog as a box to lay over the list.
func (c *agentCenterSurface) confirmView(width int) string {
	inner := max(min(width-4, 72), 10)
	title := c.confirm.sel.Title()
	var question, detail string
	switch c.confirm.action {
	case "archive":
		question = "Archive “" + title + "”?"
		detail = "Whatever this task or its child agents are still running stops, and all of them move to Archived. They remain in the list there, and you can restore them."
	default:
		question = "Permanently delete “" + title + "”?"
		detail = "Whatever this task or its child agents are still running stops, and their history is permanently deleted. You can't undo this."
	}
	lines := []string{boldStyle.Render(ansi.Truncate(sanitizeLabel(question), inner, "…"))}
	for l := range strings.SplitSeq(ansi.Wrap(detail, inner, ""), "\n") {
		lines = append(lines, dimStyle.Render(l))
	}
	if c.confirm.action == "delete" {
		lines = append(lines, c.confirmWorktreeLines(inner)...)
	}
	lines = append(lines, "")
	for i, opt := range c.confirmOptions() {
		label := ansi.Truncate(fmt.Sprintf("%d. %s", i+1, opt), inner-2, "…")
		if i == c.confirm.cursor {
			lines = append(lines, centerSelectedStyle.Render(padRight(pickerPointer+label, inner)))
		} else {
			lines = append(lines, "  "+label)
		}
	}
	lines = append(lines, "", keyHint("enter", "select")+dimStyle.Render(" · ")+keyHint("esc", "back"))
	return centerDialogStyle.Width(inner + 4).Render(strings.Join(lines, "\n"))
}

// confirmWorktreeLines describe the worktree the session to delete works in, and what removing it deletes.
func (c *agentCenterSurface) confirmWorktreeLines(inner int) []string {
	if c.confirm.checking {
		return []string{"", dimStyle.Render("Checking its worktree…")}
	}
	wt := c.confirm.worktree
	if wt.Root == "" {
		return nil
	}
	lines := []string{"", ansi.Truncate("Worktree: "+sanitizeLabel(wt.Root), inner, "…")}
	if wt.Branch != "" {
		lines = append(lines, ansi.Truncate("Branch: "+sanitizeLabel(wt.Branch), inner, "…"))
	}
	var note string
	switch {
	case !wt.Removable:
		note = "The worktree stays on the computer whichever you choose."
	case wt.Unchecked:
		note = worktreeUncheckedNote
	case wt.FileCount > 0 || wt.CommitCount > 0:
		var work []string
		if wt.FileCount > 0 {
			work = append(work, plural(wt.FileCount, "uncommitted file"))
		}
		if wt.CommitCount > 0 {
			work = append(work, plural(wt.CommitCount, "commit"))
		}
		note = "Removing it deletes " + strings.Join(work, " and ") + "."
	default:
		note = "Removing it deletes no uncommitted files or commits."
	}
	for l := range strings.SplitSeq(ansi.Wrap(note, inner, ""), "\n") {
		lines = append(lines, dimStyle.Render(l))
	}
	return lines
}

// overlay lays box in place over the middle of the columns [left, left+width)
// of lines, keeping the text on either side of it.
func overlay(lines, box []string, left, width int) {
	placeAt(lines, box, left+max((width-boxWidth(box))/2, 0), max((len(lines)-len(box))/2, 0))
}

func boxWidth(box []string) int {
	w := 0
	for _, l := range box {
		w = max(w, lipgloss.Width(l))
	}
	return w
}

// placeAt lays box over lines with its top left corner at column x of row y, keeping the text on either side of it.
func placeAt(lines, box []string, x, y int) {
	boxW := boxWidth(box)
	for i, l := range box {
		if y+i >= len(lines) {
			return
		}
		under := lines[y+i]
		lines[y+i] = padRight(ansi.Truncate(under, x, ""), x) + padRight(l, boxW) + ansi.TruncateLeft(under, x+boxW, "")
	}
}
