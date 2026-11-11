package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// finishedChildren is the root and n idle children, task-1 finishing first.
func finishedChildren(n int) []*agentSession {
	ss := []*agentSession{{id: rootSessionID, name: "main"}}
	for i := 1; i <= n; i++ {
		ss = append(ss, &agentSession{id: fmt.Sprintf("task-%d", i), name: fmt.Sprintf("scout %d", i), doneAt: time.Unix(int64(i), 0)})
	}
	return ss
}

// agentRowOf is the agent list's row for the agent described as desc.
func agentRowOf(t *testing.T, m FSModel, desc string) string {
	t.Helper()
	for row := range strings.SplitSeq(m.switcherView(), "\n") {
		if strings.Contains(ansi.Strip(row), desc) {
			return row
		}
	}
	t.Fatalf("no row for %q in the agent list:\n%s", desc, m.switcherView())
	return ""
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

// The caret runs from the input to the shells count, then down the rows; ↑ climbs back the same way.
func TestSwitcherCaretMoves(t *testing.T) {
	ss := finishedChildren(2)
	var w switcher
	w.enter(ss, 0, true)
	if !w.onShells() {
		t.Fatal("↓ from the input did not stop on the shells count first")
	}
	moveCaret(t, &w, ss, true, downKey, downKey, downKey, downKey)
	if w.cursor != 2 || w.anchor != "task-2" {
		t.Fatalf("caret at row %d on %q, want it held on the last row, task-2", w.cursor, w.anchor)
	}
	moveCaret(t, &w, ss, true, upKey, upKey, upKey)
	if !w.onShells() {
		t.Fatal("↑ on the top row did not go back to the shells count")
	}
	moveCaret(t, &w, ss, true, upKey)
	if w.focused {
		t.Fatal("↑ on the shells count did not leave for the input")
	}
}

// Too narrow for both, a row keeps its description and drops its stats.
func TestSwitcherNarrowRowsKeepTheDescriptionOverTheStats(t *testing.T) {
	ss := []*agentSession{
		{id: rootSessionID, name: "main"},
		{id: "task-1", name: "Explore request forms", agentType: "explore", doneAt: time.Unix(1, 0), ranFor: 4 * time.Second},
	}
	usage := map[string]serverapi.SubagentUsage{"task-1": {LatestInputTokens: 19_000, OutputTokens: 600}}
	var w switcher
	rows := strings.Split(ansi.Strip(w.view(ss, 0, 40, 40, time.Unix(100, 0), usage)), "\n")
	if rows[1] != "  ○ explore  Explore request forms" {
		t.Errorf("row at 40 columns = %q, want the description whole and no stats", rows[1])
	}
}

func TestSwitcherDotColorFollowsTheAgentsState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		s      agentSession
		viewed bool
		want   string
	}{
		{"working, not in its agent's color", agentSession{taskRunning: true, color: "cyan"}, false, dimStyle.Render("○")},
		{"viewed", agentSession{doneAt: time.Unix(1, 0)}, true, dimStyle.Render("●")},
		{"stopped", agentSession{doneAt: time.Unix(1, 0), stopped: true}, false, errorStyle.Render("○")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentDot(&tc.s, tc.viewed, dimStyle); got != tc.want {
				t.Errorf("dot = %q, want %q", got, tc.want)
			}
		})
	}
}

// Only the viewed row and the one under the caret are drawn at full strength; a dimmed row keeps its dot's color.
func TestSwitcherDimsRowsNeitherViewedNorSelected(t *testing.T) {
	ss := finishedChildren(2)
	ss[1].failed = true
	w := switcher{focused: true, cursor: 2, anchor: "task-2"}
	rows := strings.Split(w.view(ss, 0, 80, 40, time.Unix(100, 0), nil), "\n")
	faint, _, _ := strings.Cut(dimStyle.Render("x"), "x")
	if !strings.Contains(rows[0], boldStyle.Render("● main")) {
		t.Errorf("the viewed row isn't bold: %q", rows[0])
	}
	if !strings.Contains(rows[1], faint) || !strings.Contains(rows[1], errorStyle.Render("○")) {
		t.Errorf("a row neither viewed nor selected isn't dimmed around its red dot: %q", rows[1])
	}
	if strings.Contains(rows[2], faint) {
		t.Errorf("the row under the caret is dimmed: %q", rows[2])
	}
}

func TestSwitcherStatsShowElapsedAndTokens(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, tc := range []struct {
		name  string
		s     agentSession
		usage serverapi.SubagentUsage
		want  string
	}{
		{"a running task counts from its start", agentSession{taskRunning: true, started: now.Add(-88 * time.Second)}, serverapi.SubagentUsage{}, "1m 28s"},
		{"a prompted turn counts from the turn's start", agentSession{started: now.Add(-time.Hour), turnStart: now.Add(-5 * time.Second), cancelTurn: func() {}}, serverapi.SubagentUsage{}, "5s"},
		{"a finished run stays at its run time", agentSession{started: now.Add(-time.Hour), doneAt: now.Add(-time.Minute), ranFor: 42 * time.Second}, serverapi.SubagentUsage{}, "42s"},
		{"a `!` in its window is no run of its own", agentSession{started: now.Add(-time.Hour), ranFor: 42 * time.Second, shell: &shellRun{}}, serverapi.SubagentUsage{}, "42s"},
		{"nor is a command holding its turn slot", agentSession{started: now.Add(-time.Hour), ranFor: 42 * time.Second, turnStart: now.Add(-5 * time.Second), cancelTurn: func() {}, command: &userItem{}}, serverapi.SubagentUsage{}, "42s"},
		{"tokens are its latest input plus all its output", agentSession{}, serverapi.SubagentUsage{InputTokens: 90_000, LatestInputTokens: 38_400, OutputTokens: 2_800}, "41.2k tokens"},
		{"both", agentSession{ranFor: 42 * time.Second}, serverapi.SubagentUsage{LatestInputTokens: 5_300, OutputTokens: 800}, "42s · 6.1k tokens"},
		{"nothing yet", agentSession{taskRunning: true}, serverapi.SubagentUsage{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentStats(tc.s.elapsed(now), tc.usage); got != tc.want {
				t.Errorf("stats = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSwitcherHintNamesWhatXDoes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		children int
		working  bool
		expanded bool
		cursor   int
		want     string
	}{
		{name: "on a working agent", children: 2, working: true, cursor: 1, want: "enter view · x stop · esc input · ctrl+x stop & clear all"},
		{name: "on a finished agent", children: 2, cursor: 1, want: "enter view · x dismiss · esc input · ctrl+x stop & clear all"},
		{name: "on the viewed row", children: 2, cursor: 0, want: "↑/↓ select · esc input · ctrl+x stop & clear all"},
		{name: "on the summary", children: 5, cursor: 4, want: "↓ expand · esc input · ctrl+x stop & clear all"},
		{name: "in an open fold", children: 5, expanded: true, cursor: 5, want: "enter view · x dismiss · esc collapse · ctrl+x stop & clear all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ss := finishedChildren(tc.children)
			ss[1].taskRunning = tc.working
			w := switcher{focused: true, cursor: tc.cursor, expanded: tc.expanded}
			if got := w.browseHint(ss, 0); got != tc.want {
				t.Errorf("hint = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSwitcherKeepsMainInViewWhileScrolling(t *testing.T) {
	ss := finishedChildren(20)
	for _, s := range ss[1:] {
		s.taskRunning = true
	}
	w := switcher{focused: true, cursor: 20, anchor: "task-20"}
	rows := strings.Split(ansi.Strip(w.view(ss, 0, 80, 20, time.Unix(100, 0), nil)), "\n")
	if !strings.HasPrefix(rows[0], "  ● main") || !strings.HasSuffix(rows[0], "↑ 13 more") {
		t.Errorf("first row = %q, want main with the count scrolled off above it", rows[0])
	}
	if last := rows[len(rows)-2]; !strings.HasPrefix(last, "❯ ○ Task") || !strings.Contains(last, "scout 20") {
		t.Errorf("last row = %q, want the caret's row, scout 20", last)
	}
}

// The fold keeps the newest finishers, and only once it saves a line.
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

// ↓ or enter on the summary swaps the folded rows in where it stood, moving no other row.
func TestSwitcherSummaryRowFoldsAndUnfolds(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  tea.KeyPressMsg
	}{
		{"↓", downKey},
		{"enter", enterKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ss := finishedChildren(5)
			var w switcher
			w.enter(ss, 0, false)
			folded := w.rows(ss, 0)
			moveCaret(t, &w, ss, false, downKey, downKey, downKey, downKey)
			if w.anchor != summaryAnchor {
				t.Fatalf("caret on %q, want the summary row", w.anchor)
			}

			moveCaret(t, &w, ss, false, tc.key)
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
		})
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

// A prompt blurs the list; the shells count going under it must not hand the keys back to the list.
func TestSwitcherLeavesTheKeysWithAPromptWhenTheCountGoes(t *testing.T) {
	ss := finishedChildren(2)
	var w switcher
	w.enter(ss, 0, true)
	w.blur()
	w.reanchor(ss, 0, func() bool { return false })
	if w.focused {
		t.Fatal("the count going under a prompt focused the agent list")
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
		shells   bool // the caret enters on the shells count
		key      tea.KeyPressMsg
		want     tea.Msg
		focused  bool
	}{
		{name: "enter views the agent", children: 2, downs: 1, key: enterKey, want: viewAgentMsg{session: 1}, focused: true},
		{name: "x stops it", children: 2, downs: 1, key: tea.KeyPressMsg{Code: 'x', Text: "x"}, want: stopAgentMsg{session: 1}, focused: true},
		{name: "x on the summary row stops nothing", children: 5, downs: 4, key: tea.KeyPressMsg{Code: 'x', Text: "x"}, focused: true},
		{name: "ctrl+x stops all and leaves", children: 2, downs: 1, key: tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl}, want: stopAllAgentsMsg{}},
		{name: "enter on the shells count opens /tasks", shells: true, key: enterKey, want: openTasksMsg{}, focused: true},
		{name: "↓ on the shells count opens /tasks with no list to go on to", shells: true, key: downKey, want: openTasksMsg{}, focused: true},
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
