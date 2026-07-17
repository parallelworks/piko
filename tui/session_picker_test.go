package tui

import (
	"testing"
	"time"
)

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
	p.focusUp()
	if p.focus != focusSearch {
		t.Errorf("focus after ↑ at top = %v, want focusSearch", p.focus)
	}
	p.focusDown()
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
