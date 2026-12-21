package tui

import "testing"

func TestSelectionRelease(t *testing.T) {
	fakeClickClock(t)
	for _, test := range []struct {
		name           string
		lines          []string
		press          cell
		drag           cell // the same as press for no drag
		clicks         int  // presses on the word before the release
		keepWhitespace bool
		wantClick      bool
		wantText       string
		wantShown      bool
	}{
		{name: "bare click", lines: []string{"hello world"}, press: cell{col: 1}, drag: cell{col: 1}, clicks: 1, wantClick: true},
		{name: "drag", lines: []string{"hello world"}, press: cell{col: 0}, drag: cell{col: 5}, clicks: 1, wantText: "hello", wantShown: true},
		{name: "reverse drag", lines: []string{"hello world"}, press: cell{col: 5}, drag: cell{col: 0}, clicks: 1, wantText: "hello", wantShown: true},
		{name: "multiline drag", lines: []string{"hello", "world"}, press: cell{col: 3}, drag: cell{row: 1, col: 3}, clicks: 1, wantText: "lo\nwor", wantShown: true},
		{name: "double click", lines: []string{"hello world"}, press: cell{col: 7}, drag: cell{col: 7}, clicks: 2, wantText: "world", wantShown: true},
		{name: "triple click", lines: []string{"hello world"}, press: cell{col: 7}, drag: cell{col: 7}, clicks: 3, wantText: "hello world", wantShown: true},
		{name: "discard whitespace", lines: []string{"hello   world"}, press: cell{col: 5}, drag: cell{col: 8}, clicks: 1},
		{name: "keep whitespace", lines: []string{"hello   world"}, press: cell{col: 5}, drag: cell{col: 8}, clicks: 1, keepWhitespace: true, wantText: "   ", wantShown: true},
		{name: "discard empty selection", lines: []string{""}, press: cell{col: 0}, drag: cell{col: 1}, clicks: 1},
		{name: "keep empty selection", lines: []string{""}, press: cell{col: 0}, drag: cell{col: 1}, clicks: 1, keepWhitespace: true, wantShown: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := selection{}
			for range test.clicks - 1 {
				s.press(test.press, test.lines)
				s.release(test.lines, test.keepWhitespace)
			}
			s.press(test.press, test.lines)
			s.drag(test.drag, test.lines)
			clicked, text := s.release(test.lines, test.keepWhitespace)
			if clicked != test.wantClick || text != test.wantText {
				t.Fatalf("release = (%v, %q), want (%v, %q)", clicked, text, test.wantClick, test.wantText)
			}
			if s.dragging || s.shown != test.wantShown || s.text != test.wantText {
				t.Fatalf("selection after release: dragging=%v shown=%v text=%q", s.dragging, s.shown, s.text)
			}
		})
	}
}

func TestSelectionDoubleClickSelectsAtPressAndDragsByWord(t *testing.T) {
	fakeClickClock(t)
	host := "login-01.cluster-a.hpc.example.com"
	lines := []string{"top line", "see " + host + " now", "and more words"}
	s := selection{}
	selected := func() string { return selectionTextLines(lines, s.anchor, s.cursor) }
	click := func(c cell) { s.press(c, lines); s.release(lines, false) }

	click(cell{row: 1, col: 8})
	s.press(cell{row: 1, col: 40}, lines) // another word is a new click, not a double click
	if s.clicks != 1 || s.shown {
		t.Fatalf("a press on another word completed the double click: clicks=%d shown=%v", s.clicks, s.shown)
	}
	s.release(lines, false)
	click(cell{row: 1, col: 8})
	s.press(cell{row: 1, col: 9}, lines) // a neighboring cell of the same word still completes it
	if s.clicks != 2 || !s.shown || selected() != host {
		t.Fatalf("double click at press: clicks=%d shown=%v selected %q", s.clicks, s.shown, selected())
	}

	for _, step := range []struct {
		to   cell
		want string
	}{
		{cell{row: 1, col: 40}, host + " now"},          // whole words to the pointer's far side
		{cell{row: 1, col: 38}, host},                   // the space between stops at the pointer
		{cell{row: 1, col: 10}, host},                   // back inside the clicked word
		{cell{row: 1, col: 1}, "see " + host},           // whole words from the pointer's near side
		{cell{row: 2, col: 6}, host + " now\nand more"}, // on to the row below
		{cell{row: 0, col: 0}, "top line\nsee " + host}, // and back up over the row above
	} {
		s.drag(step.to, lines)
		if got := selected(); got != step.want || !s.shown {
			t.Fatalf("drag to %v selected %q (shown %v), want %q", step.to, got, s.shown, step.want)
		}
	}
	s.drag(cell{row: 2, col: 6}, lines)
	if clicked, text := s.release(lines, false); clicked || text != host+" now\nand more" {
		t.Fatalf("release = (%v, %q)", clicked, text)
	}
	// The drag ended the run of clicks, so the next quick press starts over rather than selecting the line.
	s.press(cell{row: 2, col: 6}, lines)
	if s.clicks != 1 || s.shown {
		t.Fatalf("click after a drag: clicks=%d shown=%v", s.clicks, s.shown)
	}
	s.release(lines, false)

	// A drag that stays inside the clicked word leaves the run going, so a third press selects the line.
	click(cell{row: 1, col: 8})
	s.press(cell{row: 1, col: 8}, lines)
	s.drag(cell{row: 1, col: 20}, lines)
	if clicked, _ := s.release(lines, false); clicked || s.clicks != 2 {
		t.Fatalf("release inside the word: clicked=%v clicks=%d", clicked, s.clicks)
	}
	s.press(cell{row: 1, col: 8}, lines)
	if s.clicks != 3 || selected() != "see "+host+" now" {
		t.Fatalf("third press after a drag inside the word: clicks=%d selected %q", s.clicks, selected())
	}
}

func TestSelectionTripleClickDragsByLine(t *testing.T) {
	fakeClickClock(t)
	lines := []string{"one two", "three four", "five   "}
	s := selection{}
	selected := func() string { return selectionTextLines(lines, s.anchor, s.cursor) }

	s.press(cell{row: 1, col: 3}, lines)
	s.release(lines, false)
	s.press(cell{row: 1, col: 3}, lines)
	s.release(lines, false)
	s.press(cell{row: 1, col: 1}, lines)
	if s.clicks != 3 || !s.shown || selected() != "three four" {
		t.Fatalf("triple click at press: clicks=%d shown=%v selected %q", s.clicks, s.shown, selected())
	}
	s.drag(cell{row: 0, col: 2}, lines)
	if got := selected(); got != "one two\nthree four" {
		t.Fatalf("dragged up by lines = %q", got)
	}
	s.drag(cell{row: 2, col: 9}, lines)
	if got := selected(); got != "three four\nfive" {
		t.Fatalf("dragged down by lines = %q", got)
	}
	s.drag(cell{row: 0, col: 2}, lines)
	if clicked, text := s.release(lines, false); clicked || text != "one two\nthree four" || s.clicks != 0 {
		t.Fatalf("release = (%v, %q) with clicks=%d", clicked, text, s.clicks)
	}
}
