package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
)

// switcher is the agent list under the input; it reads the root's sessions and never stores them.
type switcher struct {
	cursor  int  // indexes rows, not sessions, so no key can address an off-screen row
	focused bool // the list has the keys: ↑/↓ move the caret, not the input
	// anchor is the session id under the caret, since a fold reorders rows under an index.
	anchor   string
	expanded bool // the summary row is open, unfolding the idle rows behind it
	// evictGen voids an eviction once work resumes; evictArmed stops a re-arm per message.
	evictGen   int
	evictArmed bool
	evictRows  int // evictable rows when the countdown armed; growth restarts it
}

type viewAgentMsg struct{ session int }

type stopAgentMsg struct{ session int }

type stopAllAgentsMsg struct{}

type openTasksMsg struct{}

// idleEvictMsg fires after the whole panel has sat idle for idleEvictDelay.
type idleEvictMsg struct{ gen int }

// idleEvictDelay leaves a finished row up to read its Done summary, which the transcript lacks.
const idleEvictDelay = 20 * time.Second

const idleRowsShown = 3

// summaryAnchor stands for the summary row; no session id can collide with it.
const summaryAnchor = "\x00summary"

// shellsAnchor stands for the status line's shells count, the agent list's stop after its last row.
const shellsAnchor = "\x00shells"

// switcherRow is a session's line, or the summary standing in for the idle rows folded behind it.
type switcherRow struct {
	session int // index into the sessions; -1 for the summary row
	folded  int // sessions the summary row stands for
}

func (w switcher) rows(sessions []*agentSession, active int) []switcherRow {
	keep := idleRowsKept(sessions, active)
	rows := make([]switcherRow, 0, len(sessions)+1)
	var folded []int
	for i, s := range sessions {
		if s.hidden {
			continue
		}
		if !s.evictable(i == active) || keep[i] {
			rows = append(rows, switcherRow{session: i})
			continue
		}
		folded = append(folded, i)
	}
	if len(folded) == 0 {
		return rows
	}
	// Folded rows and their summary go last, not in spawn order where they would sit above it,
	// so expanding swaps in place and moves no other row.
	if !w.expanded {
		return append(rows, switcherRow{session: -1, folded: len(folded)})
	}
	for _, i := range folded {
		rows = append(rows, switcherRow{session: i})
	}
	return rows
}

// idleRowsKept keeps the newest finishers, whose Done summary is still worth reading.
func idleRowsKept(sessions []*agentSession, active int) map[int]bool {
	idle := idleRowIndexes(sessions, active)
	keep := make(map[int]bool, len(idle))
	if !foldSavesALine(len(idle)) {
		for _, i := range idle {
			keep[i] = true
		}
		return keep
	}
	slices.SortStableFunc(idle, func(a, b int) int {
		return sessions[b].doneAt.Compare(sessions[a].doneAt)
	})
	for _, i := range idle[:idleRowsShown] {
		keep[i] = true
	}
	return keep
}

func idleRowIndexes(sessions []*agentSession, active int) []int {
	var idle []int
	for i, s := range sessions {
		if s.evictable(i == active) && !s.hidden {
			idle = append(idle, i)
		}
	}
	return idle
}

// foldSavesALine: folding one row behind a summary trades a line for a line, so it takes two.
func foldSavesALine(idle int) bool { return idle > idleRowsShown+1 }

func foldable(sessions []*agentSession, active int) bool {
	return foldSavesALine(len(idleRowIndexes(sessions, active)))
}

// visible hides a switcher that would show only the root row.
func (w switcher) visible(sessions []*agentSession, active int) bool {
	return len(w.rows(sessions, active)) > 1
}

func (w switcher) onShells() bool { return w.focused && w.anchor == shellsAnchor }

// browsing reports the caret on the agent list's rows rather than on the shells count.
func (w switcher) browsing() bool { return w.focused && w.anchor != shellsAnchor }

func (w *switcher) enter(sessions []*agentSession, active int, shells bool) bool {
	switch {
	case w.visible(sessions, active):
		w.cursor = rowIndexOf(w.rows(sessions, active), active)
		w.anchor = sessions[active].id
	case shells:
		w.anchor = shellsAnchor
	default:
		return false
	}
	w.focused = true
	return true
}

// leave refolds: an expansion is for browsing, not a mode carried back to the input.
func (w *switcher) leave() {
	w.focused = false
	w.expanded = false
	w.anchor = ""
}

// blur drops only the focus, keeping an expanded fold and the anchor.
func (w *switcher) blur() { w.focused = false }

func (w *switcher) leaveShells(sessions []*agentSession, active int) {
	if !w.visible(sessions, active) {
		w.leave()
		return
	}
	rows := w.rows(sessions, active)
	w.cursor = len(rows) - 1
	w.setAnchor(rows, sessions)
}

func (w *switcher) setAnchor(rows []switcherRow, sessions []*agentSession) {
	if w.cursor < 0 || w.cursor >= len(rows) {
		w.anchor = ""
		return
	}
	if r := rows[w.cursor]; r.session >= 0 {
		w.anchor = sessions[r.session].id
	} else {
		w.anchor = summaryAnchor
	}
}

// reanchor keeps the caret on its agent, or on the summary once it folds.
func (w *switcher) reanchor(sessions []*agentSession, active int, shells func() bool) {
	if w.anchor == shellsAnchor {
		// Asked only here: reanchor runs every update, and the count takes the client's lock.
		if !shells() {
			w.leaveShells(sessions, active)
		}
		return
	}
	rows := w.rows(sessions, active)
	if len(rows) == 0 {
		w.cursor = 0
		return
	}
	summary := -1
	for i, r := range rows {
		switch {
		case r.session < 0:
			summary = i
			if w.anchor == summaryAnchor {
				w.cursor = i
				return
			}
		case w.anchor != "" && sessions[r.session].id == w.anchor:
			w.cursor = i
			return
		}
	}
	// An evicted agent keeps its session with no row; only a folded one maps to the summary.
	i := slices.IndexFunc(sessions, func(s *agentSession) bool { return s.id == w.anchor })
	if summary >= 0 && i >= 0 && !sessions[i].hidden {
		w.cursor = summary
		return
	}
	// The agent is gone, so while browsing anchor where the caret lands: a rerun of its id must not pull the caret back.
	w.cursor = min(w.cursor, len(rows)-1)
	if w.focused {
		w.setAnchor(rows, sessions)
	}
}

// removed anchors on the session that took the removed row's index.
func (w *switcher) removed(sessions []*agentSession, active, idx int) {
	// By identity: a dissolving fold re-inserts rows above, so an index lands on an unseen agent.
	if len(sessions) > 1 {
		w.anchor = sessions[min(idx, len(sessions)-1)].id
	}
	if !w.visible(sessions, active) {
		w.leave()
	}
}

// handleKey leaves the list on a key it doesn't own and returns handled=false, so typing reaches the input.
func (w *switcher) handleKey(msg tea.KeyPressMsg, sessions []*agentSession, active int, shells bool) (intent tea.Msg, handled bool) {
	if !shells && !w.visible(sessions, active) {
		w.leave()
		return nil, false
	}
	if w.anchor == shellsAnchor {
		return w.handleShellsKey(msg, sessions, active)
	}
	rows := w.rows(sessions, active)
	// relayout's clamp hasn't seen this keystroke's fold yet, and a stale caret panics on rows.
	w.cursor = min(max(w.cursor, 0), len(rows)-1)
	switch {
	case key.Matches(msg, switcherKeys.down):
		if w.cursor < len(rows)-1 {
			w.cursor++
			w.setAnchor(rows, sessions)
		} else if shells {
			w.anchor = shellsAnchor
		}
	case key.Matches(msg, switcherKeys.up):
		if w.cursor > 0 {
			w.cursor--
			w.setAnchor(rows, sessions)
		} else {
			w.leave()
		}
	case key.Matches(msg, switcherKeys.open):
		if rows[w.cursor].session >= 0 {
			return viewAgentMsg{session: rows[w.cursor].session}, true
		}
		w.expanded = true
		// The summary row the anchor named is gone; re-anchor on the agent now in its place.
		w.setAnchor(w.rows(sessions, active), sessions)
	case key.Matches(msg, switcherKeys.back):
		// With nothing to refold, the first esc would silently do nothing.
		if w.expanded && foldable(sessions, active) {
			w.expanded = false // first esc refolds, second leaves the list
			return nil, true
		}
		w.leave()
	case key.Matches(msg, switcherKeys.stop):
		if rows[w.cursor].session >= 0 {
			return stopAgentMsg{session: rows[w.cursor].session}, true
		}
	case key.Matches(msg, switcherKeys.stopAll):
		w.leave()
		return stopAllAgentsMsg{}, true
	default:
		w.leave()
		return nil, false
	}
	return nil, true
}

func (w *switcher) handleShellsKey(msg tea.KeyPressMsg, sessions []*agentSession, active int) (tea.Msg, bool) {
	switch {
	case key.Matches(msg, shellsPillKeys.open):
		return openTasksMsg{}, true
	case key.Matches(msg, shellsPillKeys.up):
		w.leaveShells(sessions, active)
		return nil, true
	case key.Matches(msg, shellsPillKeys.leave):
		w.leave()
		return nil, true
	}
	w.leave()
	return nil, false
}

// refreshEvict arms on idleness, not a busy→idle edge: a resume adds rows without going busy.
func (w *switcher) refreshEvict(sessions []*agentSession, active int, idle bool) tea.Cmd {
	if !idle {
		if w.evictArmed {
			w.evictGen++
			w.evictArmed = false
		}
		return nil
	}
	n := len(idleRowIndexes(sessions, active))
	if n == 0 {
		return nil
	}
	// A row turning evictable mid-countdown restarts the clock, or it vanishes before it's read.
	if w.evictArmed && n <= w.evictRows {
		return nil
	}
	w.evictArmed = true
	w.evictRows = n
	w.evictGen++
	gen := w.evictGen
	// The spinner tick stops while idle, so the countdown needs a timer of its own.
	return tea.Tick(idleEvictDelay, func(time.Time) tea.Msg { return idleEvictMsg{gen: gen} })
}

func (w *switcher) evictDue(msg idleEvictMsg, idle bool) bool {
	if msg.gen != w.evictGen || !idle {
		return false
	}
	w.evictArmed = false
	return true
}

func (w *switcher) evicted(sessions []*agentSession, active int) {
	w.expanded = false
	if w.browsing() && !w.visible(sessions, active) {
		// The list emptied under the caret, which would keep the composer's cursor hidden.
		w.leave()
	}
}

// rowIndexOf falls back to the root row, never for the viewed session, which is never evictable.
func rowIndexOf(entries []switcherRow, session int) int {
	for i, r := range entries {
		if r.session == session {
			return i
		}
	}
	return 0
}

// view: ● marks the viewed agent, and the › browse caret switches only on enter.
func (w switcher) view(sessions []*agentSession, active, height int, runningDot string) string {
	entries := w.rows(sessions, active)
	rows := make([]string, 0, len(entries))
	for i, r := range entries {
		caret := " "
		if w.browsing() && i == w.cursor {
			caret = boldStyle.Render("›")
		}
		if r.session < 0 {
			// "…" and a "more" count, not ○, so the summary cannot read as an agent row.
			rows = append(rows, " "+caret+" "+dimStyle.Render("… "+plural(r.folded, "more idle agent")))
			continue
		}
		rows = append(rows, agentRow(sessions[r.session], r.session == active, caret, runningDot))
	}
	// Windowed like the pickers: an unbounded footer would push the status line off screen.
	var b strings.Builder
	maxRows := pickerRowBudget(height, 12)
	start := 0
	if len(rows) > maxRows {
		anchor := rowIndexOf(entries, active)
		if w.browsing() {
			anchor = w.cursor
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
	b.WriteString(dimStyle.Render("  "+w.hint(entries, w.expanded && foldable(sessions, active))) + "\n")
	return b.String()
}

// hint variants must fit 80 columns with the indent (View truncates); the longest is 80.
func (w switcher) hint(entries []switcherRow, refolds bool) string {
	if !w.browsing() {
		return "↓ for agents"
	}
	if w.cursor < len(entries) && entries[w.cursor].session < 0 {
		return "↑/↓ select · enter expand · esc input · ctrl+x stop & clear all"
	}
	if refolds {
		// Drops "↑/↓ select" to fit: a shared label must read the same in every variant.
		return "enter view · esc collapse · x stop/dismiss · ctrl+x stop & clear all"
	}
	return "↑/↓ select · enter view · esc input · x stop/dismiss · ctrl+x stop & clear all"
}

func agentRow(s *agentSession, viewed bool, caret, runningDot string) string {
	dot := toolGutterStyle.Render("○")
	if viewed {
		dot = toolDotStyle.Render("●")
	} else if s.taskRunning || s.events != nil {
		dot = runningDot
	}
	if st, ok := agentColorStyle(s.color); ok && !s.taskRunning && s.events == nil {
		glyph := "○"
		if viewed {
			glyph = "●"
		}
		dot = st.Render(glyph)
	}
	name := s.name
	if viewed {
		name = boldStyle.Render(name)
	} else {
		name = toolNameStyle.Render(name)
	}
	row := " " + caret + " " + dot + " " + name
	if s.agentType != "" {
		row += dimStyle.Render(" · " + sanitizeLabel(s.agentType))
	}
	activity := s.activity
	if n := len(s.reviewing); n > 0 {
		activity = reviewingWord(n)
	}
	if activity != "" {
		activityStyle := dimStyle
		if s.failed {
			activityStyle = errorStyle
		}
		row += activityStyle.Render("  " + textutil.Clip(sanitizeLabel(activity), 60))
	}
	return row
}
