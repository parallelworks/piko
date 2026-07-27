package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

var ctrlT = tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}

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
	p := newSessionPicker([]SessionInfo{
		mkSession("a", "one", "/ws/x", now, now),
		mkSession("b", "two", "/ws/y", now, now),
	}, "/ws/x")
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
	p := newSessionPicker([]SessionInfo{
		mkSession("a", "fix login", "", now, now),
		mkSession("b", "add tests", "", now, now),
	}, "")
	p.editQuery("login")
	if len(p.filtered) != 1 || p.filtered[0].Id != "a" {
		t.Fatalf("search = %v, want [a]", sessionIds(p.filtered))
	}
}

// ctrl+g toggles the highlighted row's expand/collapse. It lives on ctrl+g (not
// ctrl+e) because many terminals send ctrl+e for cmd+→ / move-to-end-of-line.
func TestSessionPickerCtrlGTogglesExpand(t *testing.T) {
	m := newPickerModel(t, &stubAgent{mode: "accept-edits"}, []SessionInfo{{Id: "a", Preview: "hello"}})
	p := m.sessionPicker
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if !p.expanded {
		t.Fatal("ctrl+g should expand the highlighted row")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if p.expanded {
		t.Fatal("ctrl+g again should collapse the row")
	}
}

func TestSessionPickerSort(t *testing.T) {
	old := time.Now().Add(-48 * time.Hour)
	recent := time.Now().Add(-1 * time.Hour)
	// a: created recently, updated long ago; b: created long ago, updated recently.
	p := newSessionPicker([]SessionInfo{
		mkSession("a", "a", "", recent, old),
		mkSession("b", "b", "", old, recent),
	}, "")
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
	p := newSessionPicker([]SessionInfo{
		mkSession("a", "alpha", "", now, now),
		mkSession("b", "beta", "", now, now),
		mkSession("c", "gamma", "", now, now),
	}, "")
	p.cursor = 2
	p.editQuery("alpha") // narrows to one → cursor clamps into range
	if p.cursor != 0 {
		t.Errorf("cursor after filter = %d, want 0", p.cursor)
	}
}

func TestSessionPickerDensityAndExpandHeight(t *testing.T) {
	now := time.Now()
	p := newSessionPicker([]SessionInfo{
		mkSession("a", "one", "/ws", now, now),
	}, "")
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
	p := newSessionPicker([]SessionInfo{
		mkSession("a", "one", "", now, now),
		mkSession("b", "two", "", now, now),
	}, "")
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
	p := newSessionPicker([]SessionInfo{
		mkSession("a", "one", "", now, now),
		mkSession("b", "two", "", now, now),
	}, "")
	p.cursor = 1
	sel, ok := p.selected()
	if !ok || sel.Id != "b" {
		t.Errorf("selected = (%q,%v), want (b,true)", sel.Id, ok)
	}
	p.editQuery("nomatch")
	if _, ok := p.selected(); ok {
		t.Error("selected on empty filtered list should be false")
	}
}

func newPickerModel(t *testing.T, agent *stubAgent, all []SessionInfo) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 120, 30)
	m.state = stateSessionSelect
	m.sessionPicker = newSessionPicker(all, "")
	return m
}

func TestSessionPickerPreviewToggle(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionHistories: map[string][]HistoryItem{
		"a": {{Kind: "user", Text: "hello"}, {Kind: "assistant", Text: "hi there"}},
	}}
	m := newPickerModel(t, agent, []SessionInfo{{Id: "a", Preview: "hello"}, {Id: "b", Preview: "beta"}})

	opened := fsKey(t, m, ctrlT)
	if !opened.sessionPicker.previewing {
		t.Fatal("ctrl+t should open the preview")
	}
	if agent.previewedSession != "a" {
		t.Fatalf("preview should load the highlighted session, got %q", agent.previewedSession)
	}
	if len(opened.sessionPicker.previewItems) == 0 {
		t.Fatal("preview should load the session history")
	}

	closed := fsKey(t, opened, ctrlT)
	if closed.sessionPicker.previewing {
		t.Fatal("ctrl+t again should close the preview")
	}
	if closed.state != stateSessionSelect {
		t.Fatalf("closing the preview should stay in the picker, got state %d", closed.state)
	}
}

func TestSessionPickerPreviewEscReturnsToList(t *testing.T) {
	m := newPickerModel(t, &stubAgent{mode: "accept-edits"}, []SessionInfo{{Id: "a", Preview: "hello"}})
	m = fsKey(t, m, ctrlT)
	if !m.sessionPicker.previewing {
		t.Fatal("precondition: preview should be open")
	}
	back := fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if back.sessionPicker.previewing {
		t.Fatal("esc should close the preview")
	}
	if back.state != stateSessionSelect {
		t.Fatalf("esc from the preview should stay in the picker, got state %d", back.state)
	}
}

func TestSessionPickerPreviewEnterResumes(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := newPickerModel(t, agent, []SessionInfo{{Id: "sess-1", Preview: "hello"}})
	m = fsKey(t, m, ctrlT)
	resumed := fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if agent.resumedSession != "sess-1" {
		t.Fatalf("enter in the preview should resume the highlighted session, got %q", agent.resumedSession)
	}
	if resumed.state != stateReady {
		t.Fatalf("resuming should return to ready, got state %d", resumed.state)
	}
}

func scrollableHistory(n int) []HistoryItem {
	items := make([]HistoryItem, n)
	for i := range items {
		items[i] = HistoryItem{Kind: "user", Text: "message"}
	}
	return items
}

func TestSessionPickerPreviewScrollClamps(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionHistories: map[string][]HistoryItem{"a": scrollableHistory(60)}}
	m := newPickerModel(t, agent, []SessionInfo{{Id: "a"}})

	m = fsKey(t, m, ctrlT) // opening renders the footer, wrapping items into previewLines
	p := m.sessionPicker
	total := len(p.previewLines)
	budget := p.previewRowBudget(m.height)
	if total <= budget {
		t.Fatalf("test needs more preview lines than the viewport: total=%d budget=%d", total, budget)
	}

	up := tea.KeyPressMsg{Code: tea.KeyUp}
	down := tea.KeyPressMsg{Code: tea.KeyDown}

	// Preview opens at the tail; up steps back off the bottom.
	if want := total - budget; p.previewScroll != want {
		t.Fatalf("preview should open at the bottom %d, got %d", want, p.previewScroll)
	}
	m = fsKey(t, m, up)
	if want := total - budget - 1; p.previewScroll != want {
		t.Fatalf("scroll up should step back by one to %d, got %d", want, p.previewScroll)
	}
	for range total + 10 {
		m = fsKey(t, m, up)
	}
	if p.previewScroll != 0 {
		t.Fatalf("scroll up should clamp to 0, got %d", p.previewScroll)
	}
	for range total + 10 {
		m = fsKey(t, m, down)
	}
	if want := total - budget; p.previewScroll != want {
		t.Fatalf("scroll down should clamp at max %d, got %d", want, p.previewScroll)
	}
}

func TestSessionPickerPreviewWheelScrollsPanel(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionHistories: map[string][]HistoryItem{"a": scrollableHistory(60)}}
	m := newPickerModel(t, agent, []SessionInfo{{Id: "a"}})
	for range 40 {
		m.addNotice("scrollback line", dimStyle)
	}
	m.follow = true
	m.rebuild()
	m.relayout()

	m = fsKey(t, m, ctrlT)
	p := m.sessionPicker
	if len(p.previewLines) <= p.previewRowBudget(m.height) {
		t.Fatalf("test needs a scrollable preview")
	}
	behind := m.vp.YOffset()

	down, _ := m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	m = down.(FSModel)
	if p.previewScroll == 0 {
		t.Fatal("wheel down should scroll the preview panel content")
	}
	if m.vp.YOffset() != behind {
		t.Errorf("wheel should not scroll the transcript behind the preview (%d → %d)", behind, m.vp.YOffset())
	}
}

func TestSessionPickerPreviewCtrlEndHomeJump(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionHistories: map[string][]HistoryItem{"a": scrollableHistory(60)}}
	m := newPickerModel(t, agent, []SessionInfo{{Id: "a"}})
	m = fsKey(t, m, ctrlT)
	p := m.sessionPicker
	total := len(p.previewLines)
	budget := p.previewRowBudget(m.height)
	if total <= budget {
		t.Fatalf("test needs a scrollable preview: total=%d budget=%d", total, budget)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
	if want := total - budget; p.previewScroll != want {
		t.Fatalf("ctrl+end should jump to the bottom %d, got %d", want, p.previewScroll)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyHome, Mod: tea.ModCtrl})
	if p.previewScroll != 0 {
		t.Fatalf("ctrl+home should jump to the top, got %d", p.previewScroll)
	}
}

func TestSessionPickerPreviewEmptyIsNoop(t *testing.T) {
	m := newPickerModel(t, &stubAgent{mode: "accept-edits"}, nil)
	m = fsKey(t, m, ctrlT)
	if m.sessionPicker.previewing {
		t.Fatal("ctrl+t with no sessions should be a no-op")
	}
}

func TestSessionPickerPreviewLoadErrorSurfaced(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionErr: errors.New("corrupt session file")}
	m := newPickerModel(t, agent, []SessionInfo{{Id: "a", Preview: "hello"}})
	m = fsKey(t, m, ctrlT)
	p := m.sessionPicker
	if !p.previewing || !p.previewErr {
		t.Fatalf("preview should open with the load failure flagged: previewing=%v err=%v", p.previewing, p.previewErr)
	}
	if !strings.Contains(m.View().Content, "(failed to load session)") {
		t.Fatal("preview should say the session failed to load")
	}
}

func TestSessionPickerPreviewEmptyHistoryIndicator(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionHistories: map[string][]HistoryItem{"a": {}}}
	m := newPickerModel(t, agent, []SessionInfo{{Id: "a", Preview: "hello"}})
	m = fsKey(t, m, ctrlT)
	if !strings.Contains(m.View().Content, "(no message content)") {
		t.Fatal("previewing an empty session should say so, not show a bare banner")
	}
}

func TestSessionPickerPreviewCtrlOExpandsTools(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionHistories: map[string][]HistoryItem{
		"a": {
			{Kind: "tool_call", ToolName: "Bash", ToolArgs: `{"command":"ls"}`},
			{Kind: "tool_result", Text: strings.Repeat("output line\n", 40)},
		},
	}}
	m := newPickerModel(t, agent, []SessionInfo{{Id: "a"}})
	m = fsKey(t, m, ctrlT)
	p := m.sessionPicker
	collapsed := len(p.previewLines)
	if joined := strings.Join(p.previewLines, "\n"); !strings.Contains(joined, "more lines") {
		t.Fatalf("test needs a collapsed tool block:\n%s", joined)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if !p.previewExpanded {
		t.Fatal("ctrl+o should expand tool blocks in the preview")
	}
	if len(p.previewLines) <= collapsed {
		t.Fatalf("expanding should reveal the hidden tool output: %d -> %d lines", collapsed, len(p.previewLines))
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if p.previewExpanded || len(p.previewLines) != collapsed {
		t.Fatalf("ctrl+o again should collapse back to %d lines, got %d", collapsed, len(p.previewLines))
	}
}

func TestSessionPickerPreviewModelFallback(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionHistories: map[string][]HistoryItem{
		"a": {{Kind: "assistant", Text: "hi"}},
	}}
	m := newPickerModel(t, agent, []SessionInfo{{Id: "a"}})
	m = fsKey(t, m, ctrlT)
	// A resume keeps the current model when the session stored none; the preview
	// must label assistant turns the same way.
	if got := m.sessionPicker.previewModel; got != agent.Model() {
		t.Fatalf("preview of a session with no stored model should fall back to the current model, got %q", got)
	}
}

func TestRenderPreviewLines(t *testing.T) {
	history := []HistoryItem{
		{Kind: "user", Text: "hello"},
		{Kind: "assistant", Text: "hi"},
		{Kind: "tool_call", ToolName: "Read"},
		{Kind: "tool_result", Text: "the file contents"},
	}
	joined := strings.Join(renderPreviewLines(history, "pw code", "me:test/model", 60, false), "\n")
	// A preview reads exactly like a resume: banner, both turns, the tool block,
	// and its result are all present.
	for _, want := range []string{"pw code", "hello", "hi", "Read", "the file contents"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("preview missing %q:\n%s", want, joined)
		}
	}
}

// Opening a preview lands at the tail (where the conversation left off), not
// at the top banner.
func TestSessionPickerPreviewStartsAtBottom(t *testing.T) {
	var hist []HistoryItem
	for i := range 40 {
		hist = append(hist, HistoryItem{Kind: "user", Text: fmt.Sprintf("question %d", i)})
		hist = append(hist, HistoryItem{Kind: "assistant", Text: fmt.Sprintf("answer %d", i)})
	}
	agent := &stubAgent{mode: "accept-edits", sessionHistories: map[string][]HistoryItem{"a": hist}}
	m := newPickerModel(t, agent, []SessionInfo{{Id: "a", Preview: "question 0"}})
	m.sessionPicker.previewBanner = "PW BANNER"

	p := fsKey(t, m, ctrlT).sessionPicker
	if len(p.previewLines) <= p.previewRowBudget(30) {
		t.Fatal("test needs a session taller than the preview viewport")
	}
	body := ansi.Strip(p.view(120, 30))
	if !strings.Contains(body, "answer 39") {
		t.Fatalf("preview does not show the tail of the conversation:\n%s", body)
	}
	if strings.Contains(body, "PW BANNER") {
		t.Fatalf("preview opened at the top banner instead of the tail:\n%s", body)
	}
}
