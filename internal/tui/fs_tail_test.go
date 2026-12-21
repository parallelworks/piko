package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// tailFS is a model mid-turn with one message above the live tail.
func tailFS(t *testing.T, stub *stubAgent) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = append(m.cur().items, &userItem{text: "audit the config loader"})
	m.rebuild()
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: make(chan any)})
	return started.(FSModel)
}

// contentRow is the first transcript content row containing want.
func contentRow(t *testing.T, m FSModel, want string) int {
	t.Helper()
	for i, ln := range m.transcript.plainFull {
		if strings.Contains(ln, want) {
			return i
		}
	}
	t.Fatalf("%q is not in the transcript content:\n%s", want, strings.Join(m.transcript.plainFull, "\n"))
	return -1
}

const activityHint = "esc to interrupt"

// A waiting message sits in the conversation as the next one, above the line naming the work it waits on.
func TestTailPendingMessageRendersAboveTheActivityLine(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	m.cur().queued = []string{"also check the defaults"}
	m.relayout()

	activity := contentRow(t, m, activityHint)
	queued := contentRow(t, m, "also check the defaults")
	if queued > activity {
		t.Errorf("pending message renders below the activity line (row %d vs %d):\n%s", queued, activity, strings.Join(m.transcript.plainFull, "\n"))
	}
	if !strings.HasPrefix(m.transcript.plainFull[queued], "> ") {
		t.Errorf("pending message is not drawn as a message: %q", m.transcript.plainFull[queued])
	}
	w := m.contentWidth()
	if raw := m.transcript.tailRendered[queued-m.transcript.tailStart]; raw != pendingBandLines("also check the defaults", w)[0] || raw == messageBandLines("also check the defaults", w)[0] {
		t.Errorf("pending message is not dimmed: %q", raw)
	}
	if strings.Contains(ansi.Strip(m.footerCache), "also check the defaults") {
		t.Errorf("queued message still renders in the footer:\n%s", ansi.Strip(m.footerCache))
	}
}

// The line always names the running turn, so a picked-up message ends up above it.
func TestTailActivityLineMovesBelowAPickedUpMessage(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	m.cur().queued = []string{"also check the defaults"}
	m.relayout()

	done, _ := m.Update(agentTurnDoneMsg{Content: "done", Iterations: 1})
	m = done.(FSModel)
	if len(m.cur().queued) != 0 {
		t.Fatalf("queue not drained: %v", m.cur().queued)
	}

	activity := contentRow(t, m, activityHint)
	sent := contentRow(t, m, "also check the defaults")
	if activity < sent {
		t.Errorf("activity line stayed above the message it is working on (row %d vs %d):\n%s", activity, sent, strings.Join(m.transcript.plainFull, "\n"))
	}
}

// The plan is the running turn's, so it hangs off the line and travels with it.
func TestTailPlanHangsFromTheActivityLine(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	m.cur().todos = firstTodos(threeTodos)
	m.cur().queued = []string{"also check the defaults"}
	m.relayout()

	activity := contentRow(t, m, activityHint)
	plan := contentRow(t, m, "Inspect the failed job")
	queued := contentRow(t, m, "also check the defaults")
	if plan != activity+1 {
		t.Errorf("plan at row %d, want it attached under the activity line at %d:\n%s", plan, activity, strings.Join(m.transcript.plainFull, "\n"))
	}
	if !strings.HasPrefix(m.transcript.plainFull[plan], todoIndent+"⎿ ") {
		t.Errorf("plan's first row does not hang from the line above: %q", m.transcript.plainFull[plan])
	}
	if queued > activity {
		t.Errorf("pending message renders between the activity line and its plan (row %d vs %d)", queued, activity)
	}

	// The whole block moves below the message once the agent picks it up.
	done, _ := m.Update(agentTurnDoneMsg{Content: "done", Iterations: 1})
	m = done.(FSModel)
	if sent := contentRow(t, m, "also check the defaults"); contentRow(t, m, "Inspect the failed job") < sent {
		t.Errorf("the plan stayed above the message it is executing:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}
}

// A pasted wall of text must not push the turn it is queued behind off screen.
func TestTailQueuedMessageIsCapped(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	var paste []string
	for i := range 40 {
		paste = append(paste, fmt.Sprintf("line %d", i))
	}
	m.cur().queued = []string{strings.Join(paste, "\n")}
	m.relayout()

	first := contentRow(t, m, "line 0")
	if note := m.transcript.plainFull[first+queuedPreviewRows]; !strings.Contains(note, "… +34 more lines") {
		t.Errorf("queued paste is not cut at %d rows with the rest accounted for:\n%s", queuedPreviewRows, strings.Join(m.transcript.plainFull[first:], "\n"))
	}
}

// Unowned rows are what keep the mouse code free of a special case for the tail.
func TestTailLinesOwnNoItem(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	m.cur().queued = []string{"also check the defaults"}
	m.relayout()

	if m.transcript.tailStart <= 0 || m.transcript.tailStart+len(m.transcript.tailRendered) != len(m.transcript.lineOwner) {
		t.Fatalf("tail spans [%d,%d) of %d owner rows", m.transcript.tailStart, m.transcript.tailStart+len(m.transcript.tailRendered), len(m.transcript.lineOwner))
	}
	for row := m.transcript.tailStart; row < len(m.transcript.lineOwner); row++ {
		if m.transcript.lineOwner[row] != -1 {
			t.Errorf("tail row %d owned by item %d, want -1", row, m.transcript.lineOwner[row])
		}
		if _, _, ok := m.transcript.collapsibleAt(row, m.cur().items, m.contentWidth()); ok {
			t.Errorf("tail row %d is clickable as a collapsible block", row)
		}
	}
}

// Sharing the scroll region with the conversation must not make the line part
// of it: never an item, never sent to the model, never pinned as a header.
func TestTailActivityLineIsNotAMessage(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := tailFS(t, stub)
	m.cur().queued = []string{"also check the defaults"}
	m.relayout()

	for i, it := range m.cur().items {
		for _, ln := range it.render(m.contentWidth()) {
			if strings.Contains(ansi.Strip(ln), activityHint) {
				t.Errorf("item %d (%T) renders the activity line: %q", i, it, ln)
			}
		}
	}
	for _, prompt := range stub.turnPrompts {
		if strings.Contains(prompt, activityHint) || strings.Contains(prompt, "also check the defaults") {
			t.Errorf("the tail reached the model as a prompt: %q", prompt)
		}
	}
	// Scroll so every row has been past the fold; no offset may pin the tail.
	for off := range len(m.transcript.lineOwner) {
		m.transcript.vp.SetYOffset(off)
		if line, _ := m.transcript.stickyHeader(m.cur().items, m.contentWidth()); strings.Contains(ansi.Strip(line), activityHint) {
			t.Fatalf("the activity line pinned as a sticky header at offset %d: %q", off, line)
		}
	}
}

// relayout is the only refresh, so no queue mutation site rebuilds for itself.
func TestTailRefreshesThroughRelayoutAlone(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})

	for _, r := range "also check the defaults" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = u.(FSModel)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.cur().queued) != 1 {
		t.Fatalf("message did not queue: %v", m.cur().queued)
	}
	contentRow(t, m, "also check the defaults")

	// ↑ recalls it to the composer, which must take it back out of the tail.
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	for _, ln := range m.transcript.plainFull {
		if strings.Contains(ln, "also check the defaults") {
			t.Errorf("recalled message still renders in the tail:\n%s", strings.Join(m.transcript.plainFull, "\n"))
			break
		}
	}
}

// The composer advertises the ↑ recall only while something is queued.
func TestTailQueuePromptsForTheUpArrow(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	if got := ansi.Strip(m.inputView()); strings.Contains(got, queuedPlaceholder) {
		t.Errorf("empty queue advertises the recall:\n%s", got)
	}
	m.cur().queued = []string{"also check the defaults"}
	if got := ansi.Strip(m.inputView()); !strings.Contains(got, queuedPlaceholder) {
		t.Errorf("queued message does not advertise the recall:\n%s", got)
	}
}

// blanksAbove counts the blank content rows immediately above row.
func blanksAbove(m FSModel, row int) int {
	n := 0
	for r := row - 1; r >= 0 && strings.TrimSpace(m.transcript.plainFull[r]) == ""; r-- {
		n++
	}
	return n
}

// Like a page footer: while the conversation leaves room, the tail sits on the
// bottom row of the viewport rather than floating under the last message.
func TestTailHangsFromTheBottomOfAShortTranscript(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})

	row := contentRow(t, m, activityHint)
	if row != len(m.transcript.plainFull)-1 || len(m.transcript.plainFull) != m.transcript.vp.Height() {
		t.Errorf("activity line at row %d of %d content rows, want the last row of a %d-row viewport:\n%s",
			row, len(m.transcript.plainFull), m.transcript.vp.Height(), strings.Join(m.transcript.plainFull, "\n"))
	}
	if gap := blanksAbove(m, row); gap < 2 {
		t.Errorf("only %d blank rows above the activity line, want a gap holding it down", gap)
	}
	// The conversation itself must not move: the transcript still starts on row 0.
	if m.transcript.lineOwner[0] != 0 {
		t.Errorf("row 0 is owned by item %d, want the first message:\n%s", m.transcript.lineOwner[0], strings.Join(m.transcript.plainFull, "\n"))
	}

	// A streamed chunk eats into the gap instead of pushing the tail down.
	chunk, _ := m.Update(agentStreamChunkMsg{Content: "Looking at the loader"})
	m = chunk.(FSModel)
	if row := contentRow(t, m, activityHint); row != len(m.transcript.plainFull)-1 {
		t.Errorf("activity line left the last row after streaming: %d of %d", row, len(m.transcript.plainFull)-1)
	}
}

// The composer grows into the transcript's space, so the gap has to be measured
// against the height the footer actually leaves.
func TestTailHoldsTheBottomAsTheComposerGrows(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	m.composer.textarea.SetValue("first line\nsecond line\nthird line")
	m.relayout()

	if len(m.transcript.plainFull) != m.transcript.vp.Height() {
		t.Errorf("content is %d rows for a %d-row viewport", len(m.transcript.plainFull), m.transcript.vp.Height())
	}
	if row := contentRow(t, m, activityHint); row != len(m.transcript.plainFull)-1 {
		t.Errorf("activity line at row %d, want the last content row %d", row, len(m.transcript.plainFull)-1)
	}
}

// Once the conversation fills the screen the gap is gone: the tail follows the
// last message and scrolls away with it.
func TestTailFollowsTheContentOnceItFills(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	for i := range 60 {
		m.cur().items = append(m.cur().items, &noticeItem{text: fmt.Sprintf("log line %d", i+1), style: dimStyle})
	}
	m.rebuild()

	if row := contentRow(t, m, activityHint); blanksAbove(m, row) != 1 {
		t.Errorf("%d blank rows above the activity line, want only the separator:\n%s", blanksAbove(m, row), strings.Join(m.transcript.plainFull[row-4:], "\n"))
	}

	up, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m = up.(FSModel)
	if row, last := contentRow(t, m, activityHint), m.transcript.vp.YOffset()+m.transcript.vp.Height(); row < last {
		t.Errorf("activity line still on screen at row %d after pgup (viewport ends at %d)", row, last)
	}
}

// A list typed over a running turn takes the activity line's place, which comes back once the list closes.
func TestATypeaheadTakesTheActivityLinesPlace(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits", files: []string{"cmd/main.go"}})
	activity := func(m FSModel) bool { return strings.Contains(strings.Join(m.transcript.plainFull, "\n"), "…  (") }

	if m = typeFS(t, m, "look at @cmd"); !m.atPickerActive() || activity(m) {
		t.Fatalf("list open %v; want it in place of the activity line:\n%s", m.atPickerActive(), ansi.Strip(m.View().Content))
	}
	if m = typeFS(t, m, " "); !activity(m) {
		t.Errorf("the activity line stayed hidden after the list closed:\n%s", ansi.Strip(m.View().Content))
	}
}

// A menu freezes the transcript so it stays readable while the footer covers the
// bottom rows. The tail repaints on every spinner tick, so it is the one thing
// that could scroll the chat back out from under the reader.
func TestTailRepaintLeavesAFrozenTranscriptAlone(t *testing.T) {
	m := viewedRunningChild(t)
	for i := range 200 {
		m.cur().items = append(m.cur().items, &noticeItem{text: fmt.Sprintf("log line %d", i+1), style: dimStyle})
	}
	m.rebuild()
	m.openSettings(settingsList)
	m.relayout()

	off := m.transcript.vp.YOffset()
	if !m.transcriptFrozen() {
		t.Fatal("the settings menu did not freeze the transcript")
	}
	if off+m.transcript.vp.Height() >= len(m.transcript.plainFull) {
		t.Fatalf("offset %d over a %d-row viewport already reaches the end of %d rows, so a bottom-pin would be a no-op",
			off, m.transcript.vp.Height(), len(m.transcript.plainFull))
	}

	tick, _ := m.Update(m.spinner.Tick())
	m = tick.(FSModel)
	if got := m.transcript.vp.YOffset(); got != off {
		t.Errorf("a spinner tick scrolled the frozen transcript from row %d to %d", off, got)
	}
}

// Reduce motion swaps the spinner for a static glyph, wherever the line renders.
func TestTailHonorsReduceMotion(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	m.reduceMotion = true
	m.relayout()

	row := contentRow(t, m, activityHint)
	if got := m.transcript.plainFull[row]; !strings.HasPrefix(got, ansi.Strip(staticActivityGlyph)) {
		t.Errorf("activity line = %q, want the static reduce-motion glyph", got)
	}
}
