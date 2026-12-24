package tui

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/serverapi"
)

var (
	ctrlT   = tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}
	renameK = tea.KeyPressMsg{Code: tea.KeyF2}
)

// stubSessions records what the picker asks of the saved sessions.
type stubSessions struct {
	sessions  []SessionInfo
	histories map[string][]HistoryItem
	loadErr   error
	renameErr error
	renamed   [2]string
	previewed string
	// actions records each center action as "verb id".
	actions  []string
	forkID   string
	grouping string
	changes  chan SessionsChange
	watching int
	watchErr error
	keymap   map[string][]string
	// worktrees are what SessionWorktree reports, by session id.
	worktrees map[string]serverapi.SessionWorktree
}

func (s *stubSessions) ResumableSessions() []SessionInfo { return slices.Clone(s.sessions) }

func (s *stubSessions) AgentSessions() ([]SessionInfo, error) {
	return slices.Clone(s.sessions), s.loadErr
}

func (s *stubSessions) StopSession(id string) error {
	s.actions = append(s.actions, "stop "+id)
	return nil
}

func (s *stubSessions) ArchiveSession(id string) error {
	s.actions = append(s.actions, "archive "+id)
	for i := range s.sessions {
		if s.sessions[i].Id == id {
			s.sessions[i].Archived = true
		}
	}
	return nil
}

func (s *stubSessions) UnarchiveSession(id string) error {
	s.actions = append(s.actions, "restore "+id)
	for i := range s.sessions {
		if s.sessions[i].Id == id {
			s.sessions[i].Archived = false
		}
	}
	return nil
}

func (s *stubSessions) PinSession(id string, pinned bool) error {
	s.actions = append(s.actions, fmt.Sprintf("pin %s %v", id, pinned))
	for i := range s.sessions {
		if s.sessions[i].Id == id {
			s.sessions[i].Pinned = pinned
		}
	}
	return nil
}

func (s *stubSessions) AgentsGrouping() string { return s.grouping }

func (s *stubSessions) AgentsKeymap() map[string][]string { return s.keymap }

// WatchSessions hands out a feed the test drives through s.changes.
func (s *stubSessions) WatchSessions() (<-chan SessionsChange, func(), error) {
	if s.watchErr != nil {
		return nil, nil, s.watchErr
	}
	if s.changes == nil {
		s.changes = make(chan SessionsChange, 1)
	}
	s.watching++
	return s.changes, func() { s.watching-- }, nil
}

func (s *stubSessions) SetAgentsGrouping(grouping string) { s.grouping = grouping }

func (s *stubSessions) DeleteSavedSession(id, worktreeRoot string) error {
	action := "delete " + id
	if worktreeRoot != "" {
		action += " with " + worktreeRoot
	}
	s.actions = append(s.actions, action)
	s.sessions = slices.DeleteFunc(s.sessions, func(x SessionInfo) bool { return x.Id == id })
	return nil
}

func (s *stubSessions) SessionWorktree(id string) (serverapi.SessionWorktree, error) {
	return s.worktrees[id], nil
}

func (s *stubSessions) NewSession(workspace string) (SessionInfo, error) {
	s.actions = append(s.actions, "new "+workspace)
	return SessionInfo{Id: "new", Workspace: workspace}, nil
}
func (s *stubSessions) NewBlankSession(workspace string) (SessionInfo, error) {
	return s.NewSession(workspace)
}

func (s *stubSessions) NewWorktreeSession(workspace, name string) (SessionInfo, error) {
	s.actions = append(s.actions, fmt.Sprintf("worktree %s %q", workspace, name))
	return SessionInfo{Id: "wt", Workspace: workspace}, nil
}

func (s *stubSessions) ForkSavedSession(id string) (string, error) {
	s.actions = append(s.actions, "fork "+id)
	return s.forkID, nil
}

func (s *stubSessions) RenameSavedSession(id, name string) error {
	if s.renameErr != nil {
		return s.renameErr
	}
	s.renamed = [2]string{id, name}
	return nil
}

func (s *stubSessions) SessionHistory(id string) ([]HistoryItem, error) {
	s.previewed = id
	return s.histories[id], s.loadErr
}

// openSessions opens the picker and renders it at the size the root gives it in a 120x30 terminal.
func openSessions(svc *stubSessions) *sessionPickerSurface {
	p := newSessionPickerSurface(svc, "", Banner{}, scopeCwd)
	var h surfaceHost
	p.view(120, h.budget(30))
	return p
}

func pressSessions(p *sessionPickerSurface, keys ...tea.KeyPressMsg) surfaceResult {
	var res surfaceResult
	for _, k := range keys {
		res, _ = p.update(k)
	}
	return res
}

// typeSessions feeds each rune of s with Text set, so spaces reach the filter and the rename field.
func typeSessions(p *sessionPickerSurface, s string) {
	for _, r := range s {
		p.update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func mkSession(id, preview, workspace string, created, updated time.Time) SessionInfo {
	return SessionInfo{Id: id, Preview: preview, Workspace: workspace, CreatedAt: created, UpdatedAt: updated}
}

func sessionIds(sessions []SessionInfo) []string {
	out := make([]string, len(sessions))
	for i, s := range sessions {
		out[i] = s.Id
	}
	return out
}

func TestSessionPickerScopeFilter(t *testing.T) {
	now := time.Now()
	p := newSessionPickerSurface(&stubSessions{sessions: []SessionInfo{
		mkSession("a", "one", "/ws/x", now, now),
		mkSession("b", "two", "/ws/y", now, now),
	}}, "/ws/x", Banner{}, scopeCwd)
	if len(p.filtered) != 1 || p.filtered[0].Id != "a" {
		t.Fatalf("cwd scope = %v, want [a]", sessionIds(p.filtered))
	}
	p.focus = focusFilter
	p.changeOption() // toggle scope → All
	if len(p.filtered) != 2 {
		t.Fatalf("all scope = %d sessions, want 2", len(p.filtered))
	}
}

func TestSessionPickerSearch(t *testing.T) {
	now := time.Now()
	p := openSessions(&stubSessions{sessions: []SessionInfo{
		mkSession("a", "fix login", "", now, now),
		mkSession("b", "add tests", "", now, now),
	}})
	typeSessions(p, "login")
	if len(p.filtered) != 1 || p.filtered[0].Id != "a" {
		t.Fatalf("search = %v, want [a]", sessionIds(p.filtered))
	}
}

func TestSessionPickerSearchPullRequests(t *testing.T) {
	for _, tt := range []struct {
		query string
		want  []string
	}{
		{"", []string{"a", "b"}},
		{"REPO#23375", []string{"a"}},
		{"#412", []string{"a"}},
	} {
		t.Run(tt.query, func(t *testing.T) {
			p := openSessions(&stubSessions{sessions: []SessionInfo{
				{Id: "a", Name: "Build", PullRequests: []string{
					"https://github.com/example/repo/pull/23375",
					"https://github.com/parallelworks/foundation/pull/412",
				}},
				{Id: "b", Name: "Other"},
			}})
			typeSessions(p, tt.query)
			if got := sessionIds(p.filtered); !slices.Equal(got, tt.want) {
				t.Fatalf("search %q = %v, want %v", tt.query, got, tt.want)
			}
		})
	}
}

func TestSessionPickerSaysAQuestionNeedsAnAnswer(t *testing.T) {
	s := SessionInfo{Id: "a", Name: "Build", Status: "awaiting_approval"}
	if got := ansi.Strip(statusLabel(s)); got != "needs approval" {
		t.Errorf("label = %q, want %q", got, "needs approval")
	}
	s.WantsAnswer = true
	if got := ansi.Strip(statusLabel(s)); got != "needs an answer" {
		t.Errorf("label = %q, want %q", got, "needs an answer")
	}
}

func TestSessionPickerPullRequests(t *testing.T) {
	const first = "https://github.com/example/repo/pull/23375"
	const second = "https://github.com/parallelworks/foundation/pull/412"
	for _, tt := range []struct {
		name   string
		urls   []string
		labels string
		valid  []string
	}{
		{name: "none"},
		{name: "one", urls: []string{first}, labels: " · example/repo#23375", valid: []string{first}},
		{name: "multiple", urls: []string{first, second}, labels: " · example/repo#23375 · parallelworks/foundation#412", valid: []string{first, second}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := SessionInfo{Id: "a", Name: "Build"}
			p := openSessions(&stubSessions{sessions: []SessionInfo{s}})
			base := p.view(120, 60)
			baseRow := ansi.Strip(p.rowLines(s, true, 100)[0])
			s.PullRequests = tt.urls
			p.all, p.filtered = []SessionInfo{s}, []SessionInfo{s}
			if got := ansi.Strip(p.rowLines(s, true, 100)[0]); got != baseRow+tt.labels {
				t.Fatalf("row = %q, want %q", got, baseRow+tt.labels)
			}
			view := p.view(120, 60)
			if len(tt.valid) == 0 && view != base {
				t.Fatalf("a session without PRs changed the view:\n%s", ansi.Strip(view))
			}
			if tt.labels != "" && !strings.Contains(ansi.Strip(view), tt.labels) {
				t.Fatalf("row missing labels %q:\n%s", tt.labels, ansi.Strip(view))
			}
			p.expanded = true
			var urls []string
			for _, line := range p.expandedLines(s) {
				if url, ok := strings.CutPrefix(ansi.Strip(line), sessionDetailIndent+"pull request: "); ok {
					urls = append(urls, url)
				}
			}
			if !slices.Equal(urls, tt.valid) {
				t.Fatalf("expanded URLs = %q, want %q", urls, tt.valid)
			}
			if got, want := p.itemHeight(0), len(p.rowLines(s, true, 100)); got != want {
				t.Fatalf("expanded row height = %d, want %d", got, want)
			}
			view = p.view(120, 60)
			for _, url := range tt.valid {
				if !strings.Contains(view, url) {
					t.Fatalf("expanded view missing %q:\n%s", url, ansi.Strip(view))
				}
			}
			if len(tt.valid) > 1 {
				p.expanded = false
				for _, width := range []int{40, 60} {
					view = ansi.Strip(p.view(width, 60))
					for line := range strings.SplitSeq(view, "\n") {
						if strings.Contains(line, "Build") && (ansi.StringWidth(line) > width || !strings.HasSuffix(line, "…")) {
							t.Fatalf("row should truncate to %d columns: %q", width, line)
						}
					}
				}
			}
		})
	}
}

// Expand lives on ctrl+g because many terminals send ctrl+e for cmd+→.
func TestSessionPickerCtrlGTogglesExpand(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "hello"}}})
	ctrlG := tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl}
	pressSessions(p, ctrlG)
	if !p.expanded {
		t.Fatal("ctrl+g should expand the highlighted row")
	}
	pressSessions(p, ctrlG)
	if p.expanded {
		t.Fatal("ctrl+g again should collapse the row")
	}
}

func TestSessionPickerSort(t *testing.T) {
	old := time.Now().Add(-48 * time.Hour)
	recent := time.Now().Add(-1 * time.Hour)
	// a: created recently, updated long ago; b: created long ago, updated recently.
	p := openSessions(&stubSessions{sessions: []SessionInfo{
		mkSession("a", "a", "", recent, old),
		mkSession("b", "b", "", old, recent),
	}})
	if p.filtered[0].Id != "b" {
		t.Errorf("sortUpdated first = %s, want b", p.filtered[0].Id)
	}
	p.focus = focusSort
	p.changeOption() // toggle sort → Created
	if p.filtered[0].Id != "a" {
		t.Errorf("sortCreated first = %s, want a", p.filtered[0].Id)
	}
}

func TestSessionPickerCursorClampOnFilter(t *testing.T) {
	now := time.Now()
	p := openSessions(&stubSessions{sessions: []SessionInfo{
		mkSession("a", "alpha", "", now, now),
		mkSession("b", "beta", "", now, now),
		mkSession("c", "gamma", "", now, now),
	}})
	p.cursor = 2
	typeSessions(p, "alpha") // narrows to one → cursor clamps into range
	if p.cursor != 0 {
		t.Errorf("cursor after filter = %d, want 0", p.cursor)
	}
}

func TestSessionPickerDensityAndExpandHeight(t *testing.T) {
	now := time.Now()
	p := openSessions(&stubSessions{sessions: []SessionInfo{mkSession("a", "one", "/ws", now, now)}})
	if h := p.itemHeight(0); h != 1 {
		t.Errorf("compact height = %d, want 1", h)
	}
	p.toggleDensity() // comfy: title + meta + a trailing blank separator
	if h := p.itemHeight(0); h != 3 {
		t.Errorf("comfy height = %d, want 3", h)
	}
	p.toggleDensity() // back to compact
	p.expanded = true // the selected row (cursor 0) grows, plus a trailing blank
	if want := 1 + len(p.expandedLines(p.filtered[0])) + 1; p.itemHeight(0) != want {
		t.Errorf("expanded height = %d, want %d (title + detail lines + blank)", p.itemHeight(0), want)
	}
}

func TestSessionPickerFocusUpEntersSearch(t *testing.T) {
	now := time.Now()
	p := openSessions(&stubSessions{sessions: []SessionInfo{
		mkSession("a", "one", "", now, now),
		mkSession("b", "two", "", now, now),
	}})
	// From the list top, ↑ steps into the search box rather than moving the cursor.
	if p.focus != focusList {
		t.Fatalf("initial focus = %v, want focusList", p.focus)
	}
	p.focusUp(10)
	if p.focus != focusSearch {
		t.Errorf("focus after ↑ at top = %v, want focusSearch", p.focus)
	}
	p.focusDown(10)
	if p.focus != focusList {
		t.Errorf("focus after ↓ from search = %v, want focusList", p.focus)
	}
}

func TestSessionPickerSelected(t *testing.T) {
	now := time.Now()
	p := openSessions(&stubSessions{sessions: []SessionInfo{
		mkSession("a", "one", "", now, now),
		mkSession("b", "two", "", now, now),
	}})
	p.cursor = 1
	sel, ok := p.selected()
	if !ok || sel.Id != "b" {
		t.Errorf("selected = (%q,%v), want (b,true)", sel.Id, ok)
	}
	typeSessions(p, "nomatch")
	if _, ok := p.selected(); ok {
		t.Error("selected on empty filtered list should be false")
	}
}

func TestSessionPickerTabCyclesZones(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "one"}, {Id: "b", Preview: "two"}}})
	if p.focus != focusList {
		t.Fatalf("picker opens on focus %v, want focusList", p.focus)
	}
	for _, want := range []int{focusSearch, focusFilter, focusSort, focusList} {
		pressSessions(p, tea.KeyPressMsg{Code: tea.KeyTab})
		if p.focus != want {
			t.Errorf("after tab, focus = %v, want %v", p.focus, want)
		}
	}
	pressSessions(p, tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if p.focus != focusSort {
		t.Errorf("after shift+tab from focusList, focus = %v, want focusSort", p.focus)
	}
}

func TestSessionPickerCtrlNAndCtrlPMoveLikeTheArrows(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "one"}, {Id: "b", Preview: "two"}}})
	if pressSessions(p, tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl}); p.cursor != 1 {
		t.Errorf("after ctrl+n, cursor = %d, want 1", p.cursor)
	}
	if pressSessions(p, tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}); p.cursor != 0 {
		t.Errorf("after ctrl+p, cursor = %d, want 0", p.cursor)
	}
}

func TestSessionPickerLeftRightTogglesFocusedControl(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "one"}}})
	p.focus = focusFilter
	if p.scope != scopeCwd {
		t.Fatalf("scope = %v, want the default scopeCwd", p.scope)
	}
	pressSessions(p, tea.KeyPressMsg{Code: tea.KeyRight})
	if p.scope != scopeAll {
		t.Errorf("right on the scope control should toggle to scopeAll, got %v", p.scope)
	}
	pressSessions(p, tea.KeyPressMsg{Code: tea.KeyLeft})
	if p.scope != scopeCwd {
		t.Errorf("left on the scope control should toggle back to scopeCwd, got %v", p.scope)
	}

	p.focus = focusSort
	if p.sortBy != sortUpdated {
		t.Fatalf("sort = %v, want the default sortUpdated", p.sortBy)
	}
	pressSessions(p, tea.KeyPressMsg{Code: tea.KeyRight})
	if p.sortBy != sortCreated {
		t.Errorf("right on the sort control should toggle to sortCreated, got %v", p.sortBy)
	}
}

func TestSessionPickerEnterPicksFromSearchZone(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "sess-a", Preview: "one"}, {Id: "sess-b", Preview: "two"}}})
	p.focus = focusSearch
	res := pressSessions(p, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got, ok := res.intent.(sessionPickedMsg); !res.close || !ok || !got.ok || got.sel.Id != "sess-a" {
		t.Fatalf("enter from the search zone = %+v, want it to close on sess-a", res)
	}
}

// Esc clears a filter first and leaves only from an empty one; an empty list's enter leaves too.
func TestSessionPickerLeavesWithoutASession(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "one"}}})
	typeSessions(p, "zzz")
	if res := pressSessions(p, tea.KeyPressMsg{Code: tea.KeyEsc}); res.close || p.query() != "" {
		t.Fatalf("esc with a filter = %+v, query %q; want the filter cleared and the picker open", res, p.query())
	}
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyEsc}, {Code: tea.KeyEnter}} {
		p := openSessions(&stubSessions{})
		res := pressSessions(p, k)
		if got, ok := res.intent.(sessionPickedMsg); !res.close || !ok || got.ok {
			t.Errorf("%s = %+v, want it to close with no session", k, res)
		}
	}
}

func TestSessionPickerPagesItsOwnCursor(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "one"}, {Id: "b", Preview: "two"}}})
	p.cursor = 1
	res := pressSessions(p, tea.KeyPressMsg{Code: tea.KeyPgUp})
	if p.cursor != 0 || res.page != "" {
		t.Errorf("pgup: cursor %d, page intent %q; want the cursor at the top and the transcript left alone", p.cursor, res.page)
	}
}

// The wheel scrolls the list over its own rows and leaves the rows above it to the transcript.
func TestSessionPickerWheelRoutesByRegion(t *testing.T) {
	sessions := make([]SessionInfo, 40)
	for i := range sessions {
		sessions[i] = SessionInfo{Id: strconv.Itoa(i), Preview: fmt.Sprintf("session %d", i)}
	}
	p := openSessions(&stubSessions{sessions: sessions})
	down := tea.MouseWheelMsg{Button: tea.MouseWheelDown}
	if _, _, took := p.mouse(down, -1); took || p.scroll != 0 {
		t.Fatalf("a wheel above the footer: took=%v scroll=%d, want it left to the transcript", took, p.scroll)
	}
	if _, _, took := p.mouse(down, p.firstRow()); !took || p.scroll != 1 {
		t.Fatalf("a wheel over the list: took=%v scroll=%d, want the list scrolled", took, p.scroll)
	}
	if p.cursor != 1 {
		t.Errorf("cursor = %d, want it kept on the first visible row", p.cursor)
	}
}

// A click mid-rename would resume or reselect and discard the edit.
func TestSessionPickerRenameIgnoresTheMouse(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "one"}, {Id: "b", Preview: "two"}}})
	pressSessions(p, renameK)
	res, _, took := p.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, p.firstRow()+1)
	if took || res.close || p.cursor != 0 || !p.renaming {
		t.Fatalf("click mid-rename: took=%v result=%+v cursor=%d renaming=%v; want it ignored", took, res, p.cursor, p.renaming)
	}
}

func TestSessionPickerPreviewToggle(t *testing.T) {
	svc := &stubSessions{
		sessions: []SessionInfo{{Id: "a", Preview: "hello"}, {Id: "b", Preview: "beta"}},
		histories: map[string][]HistoryItem{
			"a": {{Kind: "user", Text: "hello"}, {Kind: "assistant", Text: "hi there"}},
		},
	}
	p := openSessions(svc)
	pressSessions(p, ctrlT)
	if !p.previewing {
		t.Fatal("ctrl+t should open the preview")
	}
	if svc.previewed != "a" {
		t.Fatalf("preview should load the highlighted session, got %q", svc.previewed)
	}
	if len(p.preview.items) == 0 {
		t.Fatal("preview should load the session history")
	}
	if res := pressSessions(p, ctrlT); p.previewing || res.close {
		t.Fatalf("ctrl+t again should close the preview and stay in the picker, got %+v", res)
	}
}

func TestSessionPickerPreviewEscReturnsToList(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "hello"}}})
	pressSessions(p, ctrlT)
	if !p.previewing {
		t.Fatal("precondition: preview should be open")
	}
	if res := pressSessions(p, tea.KeyPressMsg{Code: tea.KeyEsc}); p.previewing || res.close {
		t.Fatalf("esc should close the preview and stay in the picker, got %+v", res)
	}
}

func TestSessionPickerPreviewEnterPicks(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "sess-1", Preview: "hello"}}})
	pressSessions(p, ctrlT)
	res := pressSessions(p, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got, ok := res.intent.(sessionPickedMsg); !res.close || !ok || got.sel.Id != "sess-1" {
		t.Fatalf("enter in the preview = %+v, want it to close on sess-1", res)
	}
}

func scrollableHistory(n int) []HistoryItem {
	items := make([]HistoryItem, n)
	for i := range items {
		items[i] = HistoryItem{Kind: "user", Text: "message"}
	}
	return items
}

// openPreview opens a's preview and renders it, which wraps its items into lines.
func openPreview(t *testing.T, history []HistoryItem) *sessionPickerSurface {
	t.Helper()
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a"}}, histories: map[string][]HistoryItem{"a": history}})
	pressSessions(p, ctrlT)
	p.view(p.width, p.maxHeight)
	return p
}

func TestSessionPickerPreviewScrollClamps(t *testing.T) {
	p := openPreview(t, scrollableHistory(60))
	total := len(p.preview.lines)
	budget := p.previewRowBudget()
	if total <= budget {
		t.Fatalf("test needs more preview lines than the viewport: total=%d budget=%d", total, budget)
	}

	up := tea.KeyPressMsg{Code: tea.KeyUp}
	down := tea.KeyPressMsg{Code: tea.KeyDown}

	// Preview opens at the tail; up steps back off the bottom.
	if want := total - budget; p.preview.scroll != want {
		t.Fatalf("preview should open at the bottom %d, got %d", want, p.preview.scroll)
	}
	pressSessions(p, up)
	if want := total - budget - 1; p.preview.scroll != want {
		t.Fatalf("scroll up should step back by one to %d, got %d", want, p.preview.scroll)
	}
	for range total + 10 {
		pressSessions(p, up)
	}
	if p.preview.scroll != 0 {
		t.Fatalf("scroll up should clamp to 0, got %d", p.preview.scroll)
	}
	for range total + 10 {
		pressSessions(p, down)
	}
	if want := total - budget; p.preview.scroll != want {
		t.Fatalf("scroll down should clamp at max %d, got %d", want, p.preview.scroll)
	}
}

func TestSessionPickerPreviewCtrlEndHomeJump(t *testing.T) {
	p := openPreview(t, scrollableHistory(60))
	total := len(p.preview.lines)
	budget := p.previewRowBudget()
	if total <= budget {
		t.Fatalf("test needs a scrollable preview: total=%d budget=%d", total, budget)
	}

	pressSessions(p, tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
	if want := total - budget; p.preview.scroll != want {
		t.Fatalf("ctrl+end should jump to the bottom %d, got %d", want, p.preview.scroll)
	}
	pressSessions(p, tea.KeyPressMsg{Code: tea.KeyHome, Mod: tea.ModCtrl})
	if p.preview.scroll != 0 {
		t.Fatalf("ctrl+home should jump to the top, got %d", p.preview.scroll)
	}
}

func TestSessionPickerPreviewEmptyIsNoop(t *testing.T) {
	p := openSessions(&stubSessions{})
	pressSessions(p, ctrlT)
	if p.previewing {
		t.Fatal("ctrl+t with no sessions should be a no-op")
	}
}

func TestSessionPickerPreviewLoadErrorSurfaced(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "hello"}}, loadErr: errors.New("corrupt session file")})
	pressSessions(p, ctrlT)
	if !p.previewing || !p.preview.err {
		t.Fatalf("preview should open with the load failure flagged: previewing=%v err=%v", p.previewing, p.preview.err)
	}
	if !strings.Contains(p.view(120, 23), "(failed to load session)") {
		t.Fatal("preview should say the session failed to load")
	}
}

func TestSessionPickerPreviewEmptyHistoryIndicator(t *testing.T) {
	p := openPreview(t, []HistoryItem{})
	if !strings.Contains(p.view(120, 23), "(no message content)") {
		t.Fatal("previewing an empty session should say so, not show a bare banner")
	}
}

func TestSessionPickerPreviewCtrlOExpandsTools(t *testing.T) {
	p := openPreview(t, []HistoryItem{
		{Kind: "tool_call", ToolName: "Bash", ToolArgs: `{"command":"ls"}`},
		{Kind: "tool_result", Text: strings.Repeat("output line\n", 40)},
	})
	collapsed := len(p.preview.lines)
	if joined := strings.Join(p.preview.lines, "\n"); !strings.Contains(joined, "Ran 1 shell command") {
		t.Fatalf("test needs a folded tool call:\n%s", joined)
	}

	ctrlO := tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl}
	pressSessions(p, ctrlO)
	p.view(p.width, p.maxHeight)
	if !p.preview.expanded {
		t.Fatal("ctrl+o should expand tool blocks in the preview")
	}
	if len(p.preview.lines) <= collapsed {
		t.Fatalf("expanding should reveal the hidden tool output: %d -> %d lines", collapsed, len(p.preview.lines))
	}

	pressSessions(p, ctrlO)
	p.view(p.width, p.maxHeight)
	if p.preview.expanded || len(p.preview.lines) != collapsed {
		t.Fatalf("ctrl+o again should collapse back to %d lines, got %d", collapsed, len(p.preview.lines))
	}
}

// A drag's stale reflow ticks must not re-render the preview at every width; the settled one does.
func TestFSSessionPreviewReflowsOnTheSettledWidth(t *testing.T) {
	m := goldenFS(t)
	p := openPreview(t, scrollableHistory(3))
	m.host.open(p)
	m.reflowGen = 2
	m.broadcastToSurfaces(fsReflowMsg{gen: 1})
	if p.preview.width == 0 {
		t.Fatal("a stale reflow tick should leave the preview's lines alone")
	}
	m.broadcastToSurfaces(fsReflowMsg{gen: 2})
	if p.preview.width != 0 {
		t.Fatal("the settled reflow should invalidate the preview's lines")
	}
}

// sessionPickerFS opens the resume picker over the given saved sessions, as /resume does.
func sessionPickerFS(t *testing.T, agent *stubAgent, sessions ...SessionInfo) FSModel {
	t.Helper()
	agent.sessions = sessions
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	return submitFS(t, sizedFS(t, m, 80, 24), "/resume")
}

func TestFSSessionPickerHoverAndClick(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", mouseClicks: true}
	m := sessionPickerFS(t, agent, SessionInfo{Id: "sess-a", Preview: "one"}, SessionInfo{Id: "sess-b", Preview: "two"})
	if got := m.View().MouseMode; got != tea.MouseModeAllMotion {
		t.Fatalf("MouseMode = %v, want AllMotion so hover reaches the rows", got)
	}
	p := requireSurface[*sessionPickerSurface](t, m)
	y := surfaceTop(m) + p.firstRow() + 1 // second session (compact = one line each)
	mv, _ := m.Update(tea.MouseMotionMsg{Y: y})
	m = mv.(FSModel)
	if p.cursor != 1 {
		t.Errorf("hover set cursor = %d, want 1", p.cursor)
	}
	var hovered string
	for ln := range strings.SplitSeq(ansi.Strip(m.View().Content), "\n") {
		if strings.Contains(ln, "two") {
			hovered = ln
		}
	}
	if !strings.HasPrefix(hovered, strings.Repeat(" ", panelMargin)+pickerPointer) {
		t.Errorf("the footer should repaint with the hovered row highlighted, got %q", hovered)
	}
	clicked, cmd := m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	completeSessionSwitch(t, clicked.(FSModel), cmd)
	if agent.resumedSession != "sess-b" {
		t.Errorf("click resumed session = %q, want sess-b", agent.resumedSession)
	}
}

// With mouse clicks off, hover and clicks never reach the picker.
func TestFSSessionPickerWithClicksOff(t *testing.T) {
	m := sessionPickerFS(t, &stubAgent{mode: "accept-edits"}, SessionInfo{Id: "sess-a", Preview: "one"}, SessionInfo{Id: "sess-b", Preview: "two"})
	if got := m.View().MouseMode; got != tea.MouseModeCellMotion {
		t.Fatalf("MouseMode = %v, want CellMotion", got)
	}
	p := requireSurface[*sessionPickerSurface](t, m)
	y := surfaceTop(m) + p.firstRow() + 1
	for _, msg := range []tea.Msg{tea.MouseMotionMsg{Y: y}, tea.MouseClickMsg{Y: y, Button: tea.MouseLeft}} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	if p.cursor != 0 {
		t.Errorf("cursor %d; want the picker untouched", p.cursor)
	}
	requirePhase(t, m, phaseIdle)
}

func TestFSResumePickerEnterResumesTheSession(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := sessionPickerFS(t, agent, SessionInfo{Id: "saved-1", Preview: "old work"})
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = completeSessionSwitch(t, next.(FSModel), cmd)
	if agent.resumedSession != "saved-1" || m.host.owner() != nil {
		t.Fatalf("resumed %q with footer owner %T; want saved-1 and the picker gone", agent.resumedSession, m.host.owner())
	}
}

func TestFSResumePickerEscReturnsToTheComposer(t *testing.T) {
	m := sessionPickerFS(t, &stubAgent{mode: "accept-edits"}, SessionInfo{Id: "saved-1", Preview: "old work"})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.host.owner() != nil || !m.composer.textarea.Focused() {
		t.Fatalf("owner %T, focused %v; want the composer back", m.host.owner(), m.composer.textarea.Focused())
	}
	requirePhase(t, m, phaseIdle)
}

// A failed rename also leaves a transcript notice, for after the picker closes.
func TestFSResumePickerRenameFailureNotesTheTranscript(t *testing.T) {
	m := goldenFS(t)
	m.host.open(openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "hello"}}, renameErr: errors.New("busy")}))
	for _, k := range []tea.KeyPressMsg{renameK, {Code: 'x', Text: "x"}, {Code: tea.KeyEnter}} {
		m = fsKey(t, m, k)
	}
	requireSurface[*sessionPickerSurface](t, m)
	items := m.cur().items
	if n, ok := items[len(items)-1].(*noticeItem); !ok || n.text != "Failed to rename session: busy" {
		t.Fatalf("last transcript item = %#v, want the rename failure notice", items[len(items)-1])
	}
}

// An initialPrompt under pw piko -r waits behind the picker, even when an event drains the queue.
func TestFSInitialPromptWaitsBehindTheResumePicker(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}, ResumePicker: true, InitialPrompt: "start"})
	m = sizedFS(t, m, 80, 24)
	for _, msg := range []tea.Msg{initialPromptMsg{}, SubagentEventMsg{Type: "subagent_action", ID: "gone"}} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	requirePhase(t, m, phaseIdle)
	if len(m.cur().queued) != 1 {
		t.Fatalf("queued %q; want the prompt waiting", m.cur().queued)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	requirePhase(t, m, phaseTurn)
	if len(m.cur().queued) != 0 {
		t.Fatalf("queued %q; want the prompt running once the picker closes", m.cur().queued)
	}
}

// `pw piko -r` holds its session back as `pw agents` does: esc starts it, and an initialPrompt waits for it.
func TestFSResumePickerEscStartsTheSessionTheLaunchHeldBack(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", heldSession: true, convHistory: []HistoryItem{}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, ResumePicker: true, InitialPrompt: "start"})
	m = sizedFS(t, m, 80, 24)
	requireSurface[*sessionPickerSurface](t, m)
	queued, _ := m.Update(initialPromptMsg{})
	next, cmd := queued.(FSModel).Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if got := next.(FSModel).cur().queued; len(agent.centerActions) != 0 || len(got) != 1 {
		t.Fatalf("actions %v, queued %q; want nothing started and the prompt waiting while the session starts", agent.centerActions, got)
	}
	m = landHeldStart(t, next, cmd)
	if m.host.owner() != nil || !slices.Equal(agent.centerActions, []string{"start"}) {
		t.Fatalf("owner %T, actions %v; want the composer on a started session", m.host.owner(), agent.centerActions)
	}
	requirePhase(t, m, phaseTurn)
	if len(m.cur().queued) != 0 {
		t.Fatalf("queued %q; want the prompt running in the started session", m.cur().queued)
	}
}

// A multi-line title must render as one row, or hover and click land on the wrong session.
func TestFSSessionPickerMultilineTitleRowMapping(t *testing.T) {
	m := sessionPickerFS(t, &stubAgent{mode: "accept-edits", mouseClicks: true},
		SessionInfo{Id: "sess-a", Preview: "spawning here means opening a fresh session\nArgument: ``"},
		SessionInfo{Id: "sess-b", Preview: "TARGET"},
	)

	row := -1
	for i, ln := range strings.Split(m.transcript.vp.View()+"\n"+m.footerCache, "\n") {
		if strings.Contains(ansi.Strip(ln), "TARGET") {
			row = i
			break
		}
	}
	if row < 0 {
		t.Fatal("TARGET row not rendered")
	}
	mv, _ := m.Update(tea.MouseMotionMsg{Y: row})
	if got := requireSurface[*sessionPickerSurface](t, mv.(FSModel)).cursor; got != 1 {
		t.Errorf("hover at rendered row %d set cursor = %d, want 1 (a wrapped first row shifts it)", row, got)
	}
}

func TestFSResumePickerNoModelFetchesModels(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", emptyModel: true}, ResumePicker: true})
	m = sizedFS(t, m, 80, 24)
	requireSurface[*sessionPickerSurface](t, m)
	esc, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = esc.(FSModel)
	if p := requireSurface[*modelPickerSurface](t, m); !p.loading() {
		t.Error("escaping the resume picker with no model should fetch models")
	}
}

// The pre-check refuses a session live elsewhere before anything moves; the composer comes back.
func TestFSResumePickerRefusedPreCheckReturnsToTheComposer(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", canResumeErr: errors.New("session is live in another process")}
	m := sessionPickerFS(t, agent, SessionInfo{Id: "saved-1", Preview: "old work"})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.host.owner() != nil {
		t.Fatalf("owner %T; want the composer back", m.host.owner())
	}
	requirePhase(t, m, phaseIdle)
	if !strings.Contains(ansi.Strip(m.View().Content), "Failed to resume session: session is live in another process") {
		t.Error("the refusal should say why")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'x', Text: "x"})
	if m.composer.textarea.Value() != "x" {
		t.Errorf("composer = %q, want the next key typed into it", m.composer.textarea.Value())
	}
}

// The preview covers the screen, so its wheel scrolls it even over the transcript rows above.
func TestFSSessionPreviewTakesTheWheelAnywhere(t *testing.T) {
	m := withLongTranscript(goldenFS(t))
	p := openPreview(t, scrollableHistory(60))
	m.host.open(p)
	m.relayout()
	behind := m.transcript.vp.YOffset()
	scroll := p.preview.scroll
	next, _ := m.Update(tea.MouseWheelMsg{Y: 0, Button: tea.MouseWheelUp})
	m = next.(FSModel)
	if p.preview.scroll == scroll {
		t.Fatal("wheel up should scroll the preview panel content")
	}
	if m.transcript.vp.YOffset() != behind {
		t.Errorf("wheel should not scroll the transcript behind the preview (%d → %d)", behind, m.transcript.vp.YOffset())
	}
}

func TestRenderPreviewLines(t *testing.T) {
	history := []HistoryItem{
		{Kind: "user", Text: "hello"},
		{Kind: "assistant", Text: "hi"},
		{Kind: "tool_call", ToolName: "Read"},
		{Kind: "tool_result", Text: "the file contents"},
	}
	// A preview reads like a resume: banner, both turns, and the call folded into its tally until ctrl+o opens it.
	for _, c := range []struct {
		expanded bool
		want     []string
	}{
		{false, []string{"piko", "hello", "hi", "Ran 1 tool"}},
		{true, []string{"Read", "the file contents"}},
	} {
		joined := strings.Join(renderPreviewLines(history, Banner{Note: "piko"}, 60, c.expanded), "\n")
		for _, want := range c.want {
			if !strings.Contains(joined, want) {
				t.Errorf("preview (expanded=%v) missing %q:\n%s", c.expanded, want, joined)
			}
		}
	}
}

func TestSessionPickerRenameCommits(t *testing.T) {
	svc := &stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "hello"}, {Id: "b", Preview: "beta"}}}
	p := openSessions(svc)

	pressSessions(p, renameK)
	if !p.renaming || p.renameID != "a" {
		t.Fatalf("F2 should start renaming the highlighted session, got renaming=%v id=%q", p.renaming, p.renameID)
	}
	// The empty editor advertises what to do before anything is typed.
	if !strings.Contains(ansi.Strip(p.view(120, 23)), "type a name…") {
		t.Fatal("empty rename editor should show its placeholder")
	}

	typeSessions(p, "My Session")
	res := pressSessions(p, tea.KeyPressMsg{Code: tea.KeyEnter})

	if p.renaming {
		t.Fatal("enter should close the rename editor")
	}
	if svc.renamed != [2]string{"a", "My Session"} {
		t.Fatalf("rename should persist id+name, got %v", svc.renamed)
	}
	if got := p.filtered[0].Name; got != "My Session" {
		t.Fatalf("picker row should show the new name, got %q", got)
	}
	if res.close {
		t.Fatal("committing a rename should stay in the picker")
	}
}

// A refused rename shows in the picker, which hides the transcript, and still notes the transcript.
func TestSessionPickerRenameFailureSaysSo(t *testing.T) {
	svc := &stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "hello"}}, renameErr: errors.New("session is live elsewhere")}
	p := openSessions(svc)
	pressSessions(p, renameK)
	typeSessions(p, "x")
	res := pressSessions(p, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(ansi.Strip(p.view(120, 23)), "Rename failed: session is live elsewhere") {
		t.Error("the picker should say the rename failed")
	}
	notice, ok := res.intent.(noticeMsg)
	if !ok || notice.text != "Failed to rename session: session is live elsewhere" || res.close {
		t.Errorf("result = %+v, want a transcript notice with the picker left open", res)
	}
}

// A refused rename's notice pushes the list down, and a click still picks the row under the pointer.
func TestSessionPickerClickBelowARenameNotice(t *testing.T) {
	svc := &stubSessions{
		sessions:  []SessionInfo{{Id: "a", Preview: "alpha"}, {Id: "b", Preview: "bravo"}, {Id: "c", Preview: "charlie"}},
		renameErr: errors.New("session is live elsewhere"),
	}
	p := openSessions(svc)
	pressSessions(p, renameK)
	typeSessions(p, "x")
	pressSessions(p, tea.KeyPressMsg{Code: tea.KeyEnter})
	var h surfaceHost
	row := slices.IndexFunc(strings.Split(ansi.Strip(p.view(120, h.budget(30))), "\n"), func(ln string) bool {
		return strings.Contains(ln, "alpha")
	})
	res, _, _ := p.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, row)
	if picked, _ := res.intent.(sessionPickedMsg); picked.sel.Id != "a" {
		t.Errorf("clicking alpha's row picked %q, want a", picked.sel.Id)
	}
}

func TestSessionPickerRenameSeedsAndCancels(t *testing.T) {
	svc := &stubSessions{sessions: []SessionInfo{{Id: "a", Name: "keep", Preview: "hello"}}}
	p := openSessions(svc)

	pressSessions(p, renameK)
	if got := p.renameInput.Value(); got != "keep" {
		t.Fatalf("rename should seed with the current name, got %q", got)
	}
	typeSessions(p, "xyz")
	pressSessions(p, tea.KeyPressMsg{Code: tea.KeyEsc})

	if p.renaming {
		t.Fatal("esc should cancel the rename editor")
	}
	if svc.renamed != [2]string{} {
		t.Fatalf("esc should not persist a rename, got %v", svc.renamed)
	}
	if got := p.filtered[0].Name; got != "keep" {
		t.Fatalf("esc should leave the name unchanged, got %q", got)
	}
}

func TestSessionPickerRenameEmptyIsCancel(t *testing.T) {
	svc := &stubSessions{sessions: []SessionInfo{{Id: "a", Name: "keep", Preview: "hello"}}}
	p := openSessions(svc)

	pressSessions(p, renameK)
	for range len("keep") {
		pressSessions(p, tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	pressSessions(p, tea.KeyPressMsg{Code: tea.KeyEnter})

	if p.renaming {
		t.Fatal("enter should close the rename editor")
	}
	if svc.renamed != [2]string{} {
		t.Fatalf("committing an empty name should not persist a rename, got %v", svc.renamed)
	}
	if got := p.filtered[0].Name; got != "keep" {
		t.Fatalf("empty commit should leave the name unchanged, got %q", got)
	}
}

func TestSessionPickerRenameBackspace(t *testing.T) {
	p := openSessions(&stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "hello"}}})
	pressSessions(p, renameK)
	typeSessions(p, "abc")
	pressSessions(p, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if got := p.renameInput.Value(); got != "ab" {
		t.Fatalf("backspace should delete the last rune, got %q", got)
	}
}

func TestSessionPickerRenameNoRowIsNoop(t *testing.T) {
	p := openSessions(&stubSessions{})
	pressSessions(p, renameK)
	if p.renaming {
		t.Fatal("F2 with no sessions should not open the rename editor")
	}
}

func TestSessionPickerHintSplitsAndAdvertisesRename(t *testing.T) {
	now := time.Now()
	p := openSessions(&stubSessions{sessions: []SessionInfo{mkSession("a", "one", "", now, now)}})
	lines := strings.Split(p.hint(), "\n")
	if len(lines) != 2 {
		t.Fatalf("the list hint should be two lines, got %d: %q", len(lines), p.hint())
	}
	if !strings.Contains(lines[1], "F2 rename") {
		t.Fatalf("the actions line should advertise rename, got %q", lines[1])
	}
	// Both hint lines survive into the rendered panel under the shared gutter.
	body := ansi.Strip(p.view(120, 23))
	for _, want := range []string{"↑/↓ browse", "F2 rename"} {
		if !strings.Contains(body, want) {
			t.Fatalf("panel should render hint %q:\n%s", want, body)
		}
	}

	p.beginRename()
	if got := p.hint(); got != "type a name · enter save · esc cancel" {
		t.Fatalf("rename hint = %q", got)
	}
}

// A preview opens at the tail, where the conversation left off, not at the banner.
func TestSessionPickerPreviewStartsAtBottom(t *testing.T) {
	var hist []HistoryItem
	for i := range 40 {
		hist = append(hist, HistoryItem{Kind: "user", Text: fmt.Sprintf("question %d", i)})
		hist = append(hist, HistoryItem{Kind: "assistant", Text: fmt.Sprintf("answer %d", i)})
	}
	svc := &stubSessions{sessions: []SessionInfo{{Id: "a", Preview: "question 0"}}, histories: map[string][]HistoryItem{"a": hist}}
	p := newSessionPickerSurface(svc, "", Banner{Note: "PW BANNER"}, scopeCwd)
	pressSessions(p, ctrlT)

	body := ansi.Strip(p.view(120, 23))
	if len(p.preview.lines) <= p.previewRowBudget() {
		t.Fatal("test needs a session taller than the preview viewport")
	}
	if !strings.Contains(body, "answer 39") {
		t.Fatalf("preview does not show the tail of the conversation:\n%s", body)
	}
	if strings.Contains(body, "PW BANNER") {
		t.Fatalf("preview opened at the top banner instead of the tail:\n%s", body)
	}
	pressSessions(p, tea.KeyPressMsg{Code: tea.KeyHome, Mod: tea.ModCtrl})
	if !strings.Contains(ansi.Strip(p.view(120, 23)), "PW BANNER") {
		t.Fatal("the preview's top should carry the banner, as a resume does")
	}
}

// The ladder every session listing resolves.
func TestSessionInfoTitlePrefersNamesOverPreview(t *testing.T) {
	both := SessionInfo{Name: "Chosen by hand", AutoName: "Session lease takeover", Preview: "why does the lease go stale"}
	if got := both.Title(); got != "Chosen by hand" {
		t.Errorf("title = %q, want the rename", got)
	}
	generated := SessionInfo{AutoName: "Session lease takeover", Preview: "why does the lease go stale"}
	if got := generated.Title(); got != "Session lease takeover" {
		t.Errorf("title = %q, want the generated label", got)
	}
	preview := SessionInfo{Preview: "why does the lease go stale"}
	if got := preview.Title(); got != "why does the lease go stale" {
		t.Errorf("title = %q, want the preview", got)
	}
	if got := (SessionInfo{}).Title(); got != "(empty session)" {
		t.Errorf("title = %q, want the placeholder", got)
	}
}

// /resume typed in main's window mid-turn opens the picker at once, as the
// agent list does: a pick leaves the working session running its turn.
func TestFSResumeOpensMidTurn(t *testing.T) {
	m := submitFS(t, workingFS(t, &stubAgent{mode: "accept-edits"}), "/resume")
	requireSurface[*sessionPickerSurface](t, m)
	if len(m.cur().queued) != 0 {
		t.Fatalf("queued = %v, want /resume run, not queued", m.cur().queued)
	}
}

// A pick while main works switches without stopping main's turn: its session
// keeps running it, and the messages queued behind it go to that session's queue.
func TestFSResumePickWhileMainWorksLeavesItRunning(t *testing.T) {
	sessions := []SessionInfo{{Id: "20240101-000000-abcd", Preview: "earlier work"}}
	for name, open := range map[string]func(FSModel) FSModel{
		"from a child's window": func(m FSModel) FSModel {
			m = beginTurn(t, m, "refactor the parser")
			child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}}
			m.sessions = append(m.sessions, child)
			m.sessionByID[child.id] = child
			m.switchSession(1)
			return submitFS(t, m, "/resume")
		},
		"a turn starts under the picker": func(m FSModel) FSModel {
			m = submitFS(t, m, "/resume")
			next, _ := m.Update(TurnStartedMsg{Session: rootSessionID, Events: make(chan any), Cancel: func() {}})
			return next.(FSModel)
		},
	} {
		agent := &stubAgent{mode: "accept-edits", sessions: sessions}
		m := open(sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24))
		requireSurface[*sessionPickerSurface](t, m)
		m.sessions[0].queued = []string{"also fix the tests"}
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
		requireSurface[*switchSpinner](t, m)
		if !m.sessions[0].turnInFlight() {
			t.Errorf("%s: the pick stopped main's turn before the resume moved on", name)
		}
		if !slices.Equal(agent.handedOff, []string{"also fix the tests"}) || len(m.sessions[0].queued) != 0 {
			t.Errorf("%s: queued %v, handed off %v; want the message in the session's own queue", name, m.sessions[0].queued, agent.handedOff)
		}
	}
}

// A command queued behind main's turn only this window can run, so a pick waits for it.
func TestFSResumePickIsRefusedWithACommandQueued(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessions: []SessionInfo{{Id: "20240101-000000-abcd", Preview: "earlier work"}}}
	m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24), "/resume")
	next, _ := m.Update(TurnStartedMsg{Session: rootSessionID, Events: make(chan any), Cancel: func() {}})
	m = next.(FSModel)
	requireSurface[*sessionPickerSurface](t, m)
	m.sessions[0].queued = []string{"/model"}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if owner := m.host.owner(); owner != nil {
		t.Fatalf("owner = %T, want the picker closed and no switch", owner)
	}
	if !transcriptHas(m.cur().items, "main has a command queued; let its turn finish first.") {
		t.Fatal("the refusal was not shown")
	}
	if len(agent.handedOff) != 0 || !m.sessions[0].turnInFlight() {
		t.Fatalf("a refused pick changed main: handed off %v, turn in flight %v", agent.handedOff, m.sessions[0].turnInFlight())
	}
}

// A worktree's session that cannot be switched to is kept, and the window names
// what it kept and how to open it.
func TestFSRefusedWorktreePickNamesTheKeptSession(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := beginTurn(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 120, 24), "refactor the parser")
	m.sessions[0].queued = []string{"/model"}
	next, _ := m.Update(sessionPickedMsg{sel: SessionInfo{Id: "wt", Workspace: "/src/core", Worktree: "/src/core/.agents/worktrees/fix-login"}, ok: true, worktree: true})
	m = next.(FSModel)
	if !transcriptHas(m.cur().items, "The new session in /src/core/.agents/worktrees/fix-login was kept") || !transcriptHas(m.cur().items, "pw piko -r wt") {
		t.Fatal("the refused switch did not name the kept session")
	}
	if m.worktreePick.Id != "" {
		t.Fatal("the kept session stayed pending for a later failure")
	}
}
