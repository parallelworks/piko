package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
)

// shownTranscript is a view rows tall that follows its tail, holding one plain row per line of text.
func shownTranscript(rows int, text string) transcriptView {
	v := transcriptView{vp: viewport.New(), follow: true}
	v.resize(80, rows)
	showText(&v, text)
	return v
}

func showText(v *transcriptView, text string) {
	v.rebuild([]transcriptItem{&bannerItem{banner: Banner{Note: text}}}, 80, 80, func(int) []string { return nil })
}

func typeQuery(v *transcriptView, query string) {
	for _, r := range query {
		v.handleSearchKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

// currentMatchRow is the row search paints in reverse video, or -1.
func currentMatchRow(v transcriptView) int {
	return slices.IndexFunc(strings.Split(v.vp.GetContent(), "\n"), func(row string) bool {
		return strings.Contains(row, reverseOn)
	})
}

func TestTranscriptSearchMovesBetweenMatches(t *testing.T) {
	v := shownTranscript(3, "alpha needle\nbeta\ngamma needle\ndelta\nepsilon\nzeta needle")
	v.openSearch()
	typeQuery(&v, "needle")
	if !slices.Equal(v.searchMatches, []int{0, 2, 5}) {
		t.Fatalf("matches = %v, want rows 0, 2 and 5", v.searchMatches)
	}
	if v.follow {
		t.Fatal("a match left the view following the tail, which would pull it away")
	}
	rows := strings.Split(v.vp.GetContent(), "\n")
	if currentMatchRow(v) != 0 || !strings.Contains(rows[2], underlineOn) || !strings.Contains(rows[5], underlineOn) {
		t.Fatal("the current match is not set apart from the others, which are underlined")
	}
	for _, step := range []struct {
		key  tea.KeyPressMsg
		want int
	}{
		{tea.KeyPressMsg{Code: tea.KeyEnter}, 2},
		{tea.KeyPressMsg{Code: tea.KeyDown}, 5},
		{tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl}, 0},
		{tea.KeyPressMsg{Code: tea.KeyUp}, 5},
		{tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}, 2},
	} {
		v.handleSearchKey(step.key)
		if row := currentMatchRow(v); row != step.want {
			t.Fatalf("after %s the current match is row %d, want %d", step.key, row, step.want)
		}
		if top := v.vp.YOffset(); step.want < top || step.want >= top+v.vp.Height() {
			t.Fatalf("after %s row %d is off screen at offset %d", step.key, step.want, top)
		}
	}
}

func TestTranscriptSearchEscClearsItsHighlights(t *testing.T) {
	v := shownTranscript(3, "alpha needle\nzeta needle")
	v.openSearch()
	typeQuery(&v, "needle")
	v.handleSearchKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if v.searching || strings.Contains(v.vp.GetContent(), reverseOn) || strings.Contains(v.vp.GetContent(), underlineOn) {
		t.Fatal("esc left search open or its highlight painted")
	}
}

func TestTranscriptSearchQueryKeepsWholeRunes(t *testing.T) {
	v := shownTranscript(3, "visit the café now")
	v.openSearch()
	// Synthetic keys carry no Text, and the é arrives as Text alone.
	for _, k := range []tea.KeyPressMsg{{Code: 'c'}, {Code: 'a'}, {Code: 'f'}, {Text: "é"}} {
		v.handleSearchKey(k)
	}
	if v.searchQuery != "café" || len(v.searchMatches) != 1 {
		t.Fatalf("query %q matched %v, want café on its row", v.searchQuery, v.searchMatches)
	}
	v.handleSearchKey(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if v.searchQuery != "caf" {
		t.Fatalf("backspace over é left %q, want caf", v.searchQuery)
	}
}

func TestTranscriptReleaseReturnsWhatTheDragCovered(t *testing.T) {
	long := "0123456789abcdefghijklmnopqrstuvwxyz"
	for _, tc := range []struct {
		name        string
		from, to    cell
		wantClicked bool
		wantText    string
	}{
		{name: "a row wider than the screen copies whole", from: cell{row: 0, col: 30}, to: cell{row: 1, col: 4}, wantText: "uvwxyz\nband"},
		{name: "the band's padding stays out of the copy", from: cell{row: 1, col: 0}, to: cell{row: 2, col: 3}, wantText: "band row\nend"},
		{name: "blank rows copy nothing", from: cell{row: 3, col: 0}, to: cell{row: 4, col: 2}},
		{name: "a bare click returns its cell", from: cell{row: 1, col: 2}, to: cell{row: 1, col: 2}, wantClicked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := transcriptView{vp: viewport.New()}
			v.resize(20, 10)
			v.rebuild([]transcriptItem{&bannerItem{banner: Banner{Note: long + "\nband row    \nend\n\n"}}}, 80, 20, func(int) []string { return nil })
			if !v.press(tc.from.col, tc.from.row) {
				t.Fatal("a press on the transcript's rows started no drag")
			}
			v.drag(tc.to.col, tc.to.row)
			click, clicked, text := v.release()
			if clicked != tc.wantClicked || text != tc.wantText {
				t.Fatalf("release = (%v, %v, %q), want clicked %v with %q", click, clicked, text, tc.wantClicked, tc.wantText)
			}
			if clicked && click != tc.from {
				t.Fatalf("click at %v, want %v", click, tc.from)
			}
			if shown := tc.wantText != ""; v.sel.shown != shown {
				t.Fatalf("selection shown = %v, want %v", v.sel.shown, shown)
			}
		})
	}
}

func TestTranscriptTailRepaintsInPlaceUntilItsHeightChanges(t *testing.T) {
	for _, tc := range []struct {
		name      string
		next      []string
		searching bool
		inPlace   bool
		wantRows  []string
	}{
		{name: "an unchanged tail keeps its rows", next: []string{"", "working"}, inPlace: true, wantRows: []string{"reply", "", "working"}},
		{name: "a tail of the same height repaints in place", next: []string{"", "thinking"}, inPlace: true, wantRows: []string{"reply", "", "thinking"}},
		{name: "under search the tail stays stale rather than rebuild", next: []string{"", "thinking"}, searching: true, inPlace: true, wantRows: []string{"reply", "", "working"}},
		{name: "a taller tail asks for a rebuild", next: []string{"", "working", "1 queued"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := transcriptView{vp: viewport.New()}
			v.resize(80, 10)
			v.rebuild([]transcriptItem{&bannerItem{banner: Banner{Note: "reply"}}}, 80, 80, func(int) []string { return []string{"", "working"} })
			if tc.searching {
				v.openSearch()
			}
			if got := v.repaintTail(80, func(int) []string { return tc.next }); got != tc.inPlace {
				t.Fatalf("repaintTail = %v, want %v", got, tc.inPlace)
			}
			if tc.inPlace && !slices.Equal(v.plainLines, tc.wantRows) {
				t.Fatalf("rows = %q, want %q", v.plainLines, tc.wantRows)
			}
		})
	}
}

func TestTranscriptKeepsAScrolledUpReaderInPlace(t *testing.T) {
	v := shownTranscript(3, numberedLines(10))
	if v.scrolledUp() || !v.vp.AtBottom() {
		t.Fatal("a following view did not start at the bottom")
	}
	v.wheel(tea.MouseWheelUp)
	if v.follow || !v.scrolledUp() {
		t.Fatal("the wheel up left the view following")
	}
	off := v.vp.YOffset()
	showText(&v, numberedLines(12))
	if v.vp.YOffset() != off {
		t.Fatalf("new output moved a scrolled-up reader from %d to %d", off, v.vp.YOffset())
	}
}

func TestTranscriptDragPastAnEdgeScrollsTheSelectionOn(t *testing.T) {
	v := shownTranscript(3, numberedLines(10))
	v.press(0, 1)
	cmd := v.drag(5, -1)
	for steps := 0; cmd != nil; steps++ {
		if steps > 20 {
			t.Fatal("the edge scroll never stopped at the top")
		}
		cmd = v.edgeScroll()
	}
	if !v.vp.AtTop() || v.follow {
		t.Fatalf("a drag held above the view left it at offset %d, following %v", v.vp.YOffset(), v.follow)
	}
	cmd = v.drag(5, 3)
	for steps := 0; cmd != nil; steps++ {
		if steps > 20 {
			t.Fatal("the edge scroll never stopped at the bottom")
		}
		cmd = v.edgeScroll()
	}
	if !v.vp.AtBottom() {
		t.Fatalf("a drag held below the view left it at offset %d", v.vp.YOffset())
	}
	_, clicked, text := v.release()
	if clicked || !strings.Contains(text, "line 00010 of 00010") {
		t.Fatalf("the drag copied %q, want it to run through the last line", text)
	}
	if v.edgeScroll() != nil {
		t.Fatal("the edge scroll kept going after the release")
	}
}

func TestTranscriptWheelDuringADragStretchesTheSelection(t *testing.T) {
	v := shownTranscript(3, numberedLines(10))
	v.press(0, 2)
	v.drag(4, 0)
	v.wheel(tea.MouseWheelUp)
	_, _, text := v.release()
	if !strings.HasPrefix(text, " 00006 of 00010\nline 00007") {
		t.Fatalf("the wheel under a drag copied %q, want the rows it scrolled in", text)
	}
}

func TestTranscriptClearSelectionUnpaintsIt(t *testing.T) {
	v := shownTranscript(3, "copy this")
	v.press(0, 0)
	v.drag(4, 0)
	v.release()
	if !strings.Contains(v.vp.GetContent(), reverseOn) {
		t.Fatal("the drag painted no selection")
	}
	v.clearSelection()
	if strings.Contains(v.vp.GetContent(), reverseOn) {
		t.Fatal("a cleared selection stayed painted until the next repaint")
	}
}

func TestTranscriptJumpToBottomFollowsAgain(t *testing.T) {
	v := shownTranscript(3, numberedLines(10))
	v.page("pgup")
	v.jumpToBottom()
	if !v.follow || !v.vp.AtBottom() {
		t.Fatal("jump to bottom did not land on the tail and follow it")
	}
	showText(&v, numberedLines(14))
	if !v.vp.AtBottom() {
		t.Fatal("a following view did not keep up with new output")
	}
	v.page("pgup")
	v.page("pgdown")
	if !v.follow {
		t.Fatal("paging back down to the tail did not follow it again")
	}
}

func TestMarkdownTickBacksOffWithRenderCost(t *testing.T) {
	var v transcriptView
	if got := v.mdTickInterval(); got != mdTickFloor {
		t.Errorf("interval with no measured cost = %v, want %v", got, mdTickFloor)
	}
	v.renderTook(20 * time.Millisecond)
	if got := v.mdTickInterval(); got != 60*time.Millisecond {
		t.Errorf("interval at 20ms render = %v, want 60ms", got)
	}
	v.renderTook(5 * time.Second)
	if got := v.mdTickInterval(); got != mdTickCeiling {
		t.Errorf("interval at a 5s render = %v, want the %v ceiling", got, mdTickCeiling)
	}
}

func TestRepaintStrayWritesGating(t *testing.T) {
	var v transcriptView
	cmd := v.repaintStrayWrites()
	if cmd == nil || cmd() != tea.ClearScreen() {
		t.Fatal("first repaint of a turn should force a ClearScreen")
	}
	if v.repaintStrayWrites() != nil {
		t.Error("a second repaint in the same turn should be a no-op")
	}

	v.turnStarted()
	if v.repaintStrayWrites() == nil {
		t.Error("repaint should re-arm on a new turn")
	}
}

func TestTranscriptMultiClickSelectsWordThenLine(t *testing.T) {
	now := time.Unix(0, 0)
	clickClock = func() time.Time { return now }
	t.Cleanup(func() { clickClock = time.Now })
	v := shownTranscript(3, "copy the_word, here")
	click := func() (bool, string) {
		v.press(10, 0)
		_, clicked, text := v.release()
		now = now.Add(100 * time.Millisecond)
		return clicked, text
	}
	if clicked, _ := click(); !clicked {
		t.Fatal("a single click selected text")
	}
	if clicked, text := click(); clicked || text != "the_word" {
		t.Fatalf("double click = (%v, %q), want the word", clicked, text)
	}
	if clicked, text := click(); clicked || text != "copy the_word, here" {
		t.Fatalf("triple click = (%v, %q), want the line", clicked, text)
	}
	if clicked, _ := click(); !clicked {
		t.Fatal("a fourth click did not start over")
	}
	now = now.Add(time.Second)
	if clicked, _ := click(); !clicked {
		t.Fatal("a slow second click selected a word")
	}
}

func TestTranscriptDoubleClickSelectsAtPressAndDragsByWords(t *testing.T) {
	fakeClickClock(t)
	v := shownTranscript(3, "ssh user@login-01.cluster-a.hpc.example.com now")
	v.press(10, 0)
	v.release()
	v.press(12, 0) // a neighboring cell of the same word still completes the double click
	if !v.sel.shown || !strings.Contains(v.vp.GetContent(), reverseOn) {
		t.Fatal("the double click painted nothing before the release")
	}
	if got := v.selectionText(v.sel.anchor, v.sel.cursor); got != "user@login-01.cluster-a.hpc.example.com" {
		t.Fatalf("double click at press selected %q", got)
	}
	v.drag(45, 0) // over "now": whole words up to its end
	if _, clicked, text := v.release(); clicked || text != "user@login-01.cluster-a.hpc.example.com now" {
		t.Fatalf("drag by words = (%v, %q)", clicked, text)
	}
	if v.sel.clicks != 0 {
		t.Fatalf("the drag left the click run going: clicks=%d", v.sel.clicks)
	}
}

func TestClickWordSpan(t *testing.T) {
	for _, tc := range []struct {
		line       string
		col        int
		start, end int
	}{
		{"go build ./...", 4, 3, 8},
		{"go build ./...", 2, 0, 0},
		{"go build ./...", 10, 9, 14},
		{"a.b", 1, 0, 3},
		{"login-01.cluster-a.hpc.example.com", 0, 0, 34},
		{"login-01.cluster-a.hpc.example.com", 33, 0, 34},
		{"ssh user@login-01.cluster-a.hpc.example.com:/data/set_1.nc", 38, 4, 58},
		{"see (https://example.com/a?b=c#d).", 6, 5, 32},
		{"<foo@bar.com>", 5, 1, 12},
		{"`code`, \"quoted\"", 3, 1, 5},
		{"Done.", 2, 0, 5},
		{"Note: /Users/x/y.md:12:", 16, 6, 23},
		{"...", 1, 0, 3},
		{"日本語 x", 2, 0, 6},
		{"a(b", 1, 1, 2},
		{"short", 9, 0, 0},
	} {
		if start, end := clickWordSpan(tc.line, tc.col); start != tc.start || end != tc.end {
			t.Errorf("clickWordSpan(%q, %d) = %d, %d; want %d, %d", tc.line, tc.col, start, end, tc.start, tc.end)
		}
	}
}

func TestTripleClickCopiesALineWithAFlagWhole(t *testing.T) {
	lines := []string{"🇺🇸 flag   "}
	s := selection{clicks: 3, anchor: cell{col: 5}, cursor: cell{col: 5}}
	if !s.expandClick(lines) {
		t.Fatal("triple click selected nothing")
	}
	if got := selectionTextLines(lines, s.anchor, s.cursor); got != "🇺🇸 flag" {
		t.Errorf("triple click copied %q, want the whole line", got)
	}
}
