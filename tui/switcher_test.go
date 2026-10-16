package tui

import (
	"fmt"
	"slices"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// finishedChildren is the root and n idle children, task-1 finishing first.
func finishedChildren(n int) []*agentSession {
	ss := []*agentSession{{id: rootSessionID, name: "main"}}
	for i := 1; i <= n; i++ {
		ss = append(ss, &agentSession{id: fmt.Sprintf("task-%d", i), name: fmt.Sprintf("scout %d", i), doneAt: time.Unix(int64(i), 0)})
	}
	return ss
}

// moveCaret presses keys the switcher handles itself, failing on any it hands to the root.
func moveCaret(t *testing.T, w *switcher, ss []*agentSession, shells bool, keys ...tea.KeyPressMsg) {
	t.Helper()
	for _, k := range keys {
		if intent, handled := w.handleKey(k, ss, 0, shells); !handled || intent != nil {
			t.Fatalf("%s: handled=%v intent=%v, want the switcher to keep it", k, handled, intent)
		}
	}
}

func TestSwitcherCaretMoves(t *testing.T) {
	ss := finishedChildren(2)
	var w switcher
	w.enter(ss, 0, true)
	moveCaret(t, &w, ss, true, downKey, downKey)
	if w.cursor != 2 || w.anchor != "task-2" {
		t.Fatalf("caret at row %d on %q, want the last row, task-2", w.cursor, w.anchor)
	}
	moveCaret(t, &w, ss, true, downKey)
	if !w.onShells() {
		t.Fatal("↓ on the last row did not stop on the shells count")
	}
	moveCaret(t, &w, ss, true, upKey, upKey, upKey, upKey)
	if w.focused {
		t.Fatal("↑ on the top row did not leave the list")
	}
}

// The fold keeps the newest finishers, whose Done summary is still worth reading, and only once it saves a line.
func TestSwitcherFoldsTheOldestFinishers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		children int
		want     []switcherRow
	}{
		{"five idle", 5, []switcherRow{{session: 0}, {session: 3}, {session: 4}, {session: 5}, {session: 6}, {session: -1, folded: 2}}},
		{"four idle", 4, []switcherRow{{session: 0}, {session: 1}, {session: 2}, {session: 3}, {session: 4}, {session: 5}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ss := finishedChildren(tc.children + 1)
			ss[len(ss)-1].taskRunning = true
			var w switcher
			if rows := w.rows(ss, 0); !slices.Equal(rows, tc.want) {
				t.Fatalf("rows = %+v, want %+v", rows, tc.want)
			}
		})
	}
}

// Expanding swaps the folded rows in where the summary stood, moving no other row.
func TestSwitcherSummaryRowFoldsAndUnfolds(t *testing.T) {
	ss := finishedChildren(5)
	var w switcher
	w.enter(ss, 0, false)
	folded := w.rows(ss, 0)
	moveCaret(t, &w, ss, false, downKey, downKey, downKey, downKey)
	if w.anchor != summaryAnchor {
		t.Fatalf("caret on %q, want the summary row", w.anchor)
	}

	moveCaret(t, &w, ss, false, enterKey)
	want := append(slices.Clone(folded[:4]), switcherRow{session: 1}, switcherRow{session: 2})
	if rows := w.rows(ss, 0); !slices.Equal(rows, want) {
		t.Fatalf("expanded rows = %+v, want %+v", rows, want)
	}
	if w.anchor != "task-1" {
		t.Fatalf("anchor %q, want the agent that took the summary's row", w.anchor)
	}

	moveCaret(t, &w, ss, false, escKey)
	if w.expanded || !w.focused {
		t.Fatalf("first esc: expanded=%v focused=%v, want refolded and still in the list", w.expanded, w.focused)
	}
	moveCaret(t, &w, ss, false, escKey)
	if w.focused {
		t.Fatal("second esc did not leave the list")
	}
}

func TestSwitcherLeavingRefolds(t *testing.T) {
	ss := finishedChildren(5)
	var w switcher
	w.enter(ss, 0, false)
	moveCaret(t, &w, ss, false, downKey, downKey, downKey, downKey, enterKey)
	moveCaret(t, &w, ss, false, upKey, upKey, upKey, upKey, upKey)
	if w.focused || w.expanded {
		t.Fatalf("focused=%v expanded=%v after ↑ off the top, want the list left and refolded", w.focused, w.expanded)
	}
}

// With nothing left to fold, esc leaves rather than refolding nothing.
func TestSwitcherEscLeavesWhenNothingIsFolded(t *testing.T) {
	ss := finishedChildren(5)
	var w switcher
	w.enter(ss, 0, false)
	moveCaret(t, &w, ss, false, downKey, downKey, downKey, downKey, enterKey)
	ss[1].taskRunning, ss[2].taskRunning = true, true
	moveCaret(t, &w, ss, false, escKey)
	if w.focused {
		t.Fatal("esc stayed in the list with nothing to refold")
	}
}

// A caret left on a list that no longer shows hands the key back, or x would stop main's turn.
func TestSwitcherWithNothingShowingHandsTheKeyBack(t *testing.T) {
	ss := finishedChildren(1)
	var w switcher
	w.enter(ss, 0, false)
	ss[1].hidden = true
	if intent, handled := w.handleKey(tea.KeyPressMsg{Code: 'x', Text: "x"}, ss, 0, false); handled || intent != nil || w.focused {
		t.Fatalf("handled=%v intent=%v focused=%v, want the key back and the list left", handled, intent, w.focused)
	}
}

func TestSwitcherCaretKeepsItsAgentAcrossAFold(t *testing.T) {
	ss := finishedChildren(6)
	ss[6].taskRunning = true
	var w switcher
	w.enter(ss, 0, false)
	moveCaret(t, &w, ss, false, downKey, downKey, downKey, downKey)
	if w.anchor != "task-6" {
		t.Fatalf("caret on %q, want task-6", w.anchor)
	}

	// The folded children run again, so the summary row dissolves and task-6 moves down.
	ss[1].taskRunning, ss[2].taskRunning = true, true
	w.reanchor(ss, 0, func() bool { return false })
	if row := w.rows(ss, 0)[w.cursor]; row.session != 6 {
		t.Fatalf("caret on row %+v after the fold dissolved, want task-6's", row)
	}
}

func TestSwitcherEvictionCountdownRestartsWhenRowsGrow(t *testing.T) {
	ss := finishedChildren(1)
	var w switcher
	if w.refreshEvict(ss, 0, true) == nil {
		t.Fatal("no countdown with an idle row")
	}
	first := w.evictGen
	if w.refreshEvict(ss, 0, true) != nil || w.evictGen != first {
		t.Fatal("the countdown restarted with no new idle row")
	}

	ss = append(ss, &agentSession{id: "task-2", name: "scout 2"})
	if w.refreshEvict(ss, 0, true) == nil || w.evictGen == first {
		t.Fatal("a row turning idle mid-countdown did not restart it, so it would vanish before it's read")
	}
	if w.evictDue(idleEvictMsg{gen: first}, true) {
		t.Fatal("the restarted countdown's first tick still evicts")
	}
	if !w.evictDue(idleEvictMsg{gen: w.evictGen}, true) || w.evictArmed {
		t.Fatal("the current tick did not evict and disarm")
	}
}

func TestSwitcherKeysAskTheRootForWhatTheyDo(t *testing.T) {
	for _, tc := range []struct {
		name     string
		children int
		downs    int  // from the root row
		shells   bool // with no list, the caret enters on the shells count
		key      tea.KeyPressMsg
		want     tea.Msg
		focused  bool
	}{
		{name: "enter views the agent", children: 2, downs: 1, key: enterKey, want: viewAgentMsg{session: 1}, focused: true},
		{name: "x stops it", children: 2, downs: 1, key: tea.KeyPressMsg{Code: 'x', Text: "x"}, want: stopAgentMsg{session: 1}, focused: true},
		{name: "x on the summary row stops nothing", children: 5, downs: 4, key: tea.KeyPressMsg{Code: 'x', Text: "x"}, focused: true},
		{name: "ctrl+x stops all and leaves", children: 2, downs: 1, key: tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl}, want: stopAllAgentsMsg{}},
		{name: "enter on the shells count opens /tasks", shells: true, key: enterKey, want: openTasksMsg{}, focused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ss := finishedChildren(tc.children)
			var w switcher
			w.enter(ss, 0, tc.shells)
			for range tc.downs {
				moveCaret(t, &w, ss, false, downKey)
			}
			intent, handled := w.handleKey(tc.key, ss, 0, tc.shells)
			if !handled || intent != tc.want {
				t.Fatalf("handled=%v intent=%#v, want %#v", handled, intent, tc.want)
			}
			if w.focused != tc.focused {
				t.Fatalf("focused=%v after the key, want %v", w.focused, tc.focused)
			}
		})
	}
}
