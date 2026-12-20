package tui

import "testing"

func TestSelectionRelease(t *testing.T) {
	for _, test := range []struct {
		name           string
		lines          []string
		anchor         cell
		cursor         cell
		clicks         int
		keepWhitespace bool
		wantClick      bool
		wantText       string
		wantShown      bool
	}{
		{name: "bare click", lines: []string{"hello world"}, anchor: cell{col: 1}, cursor: cell{col: 1}, clicks: 1, wantClick: true},
		{name: "drag", lines: []string{"hello world"}, cursor: cell{col: 5}, wantText: "hello", wantShown: true},
		{name: "reverse drag", lines: []string{"hello world"}, anchor: cell{col: 5}, wantText: "hello", wantShown: true},
		{name: "multiline drag", lines: []string{"hello", "world"}, anchor: cell{col: 3}, cursor: cell{row: 1, col: 3}, wantText: "lo\nwor", wantShown: true},
		{name: "double click", lines: []string{"hello world"}, anchor: cell{col: 7}, cursor: cell{col: 7}, clicks: 2, wantText: "world", wantShown: true},
		{name: "triple click", lines: []string{"hello world"}, anchor: cell{col: 7}, cursor: cell{col: 7}, clicks: 3, wantText: "hello world", wantShown: true},
		{name: "discard whitespace", lines: []string{"hello   world"}, anchor: cell{col: 5}, cursor: cell{col: 8}},
		{name: "keep whitespace", lines: []string{"hello   world"}, anchor: cell{col: 5}, cursor: cell{col: 8}, keepWhitespace: true, wantText: "   ", wantShown: true},
		{name: "discard empty selection", lines: []string{""}, cursor: cell{col: 1}},
		{name: "keep empty selection", lines: []string{""}, cursor: cell{col: 1}, keepWhitespace: true, wantShown: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := selection{dragging: true, shown: true, anchor: test.anchor, cursor: test.cursor, clicks: test.clicks}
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
