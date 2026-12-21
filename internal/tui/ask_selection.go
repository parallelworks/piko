package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type askSelection struct {
	sel   selection
	lines []string
	width int
	page  int
}

func (s *askSelection) view(body string, width, page int) string {
	rows := strings.Split(body, "\n")
	lines := make([]string, len(rows))
	for i, row := range rows {
		lines[i] = ansi.Strip(row)
	}
	if width != s.width || page != s.page || selectionTextLines(s.lines, s.sel.anchor, s.sel.cursor) != selectionTextLines(lines, s.sel.anchor, s.sel.cursor) {
		s.sel.clear()
	}
	s.lines, s.width, s.page = lines, width, page
	if s.sel.shown {
		paintSelection(rows, s.sel.anchor, s.sel.cursor, 0, reverseOn, func(row int) int {
			return ansi.StringWidth(lines[row])
		})
	}
	return strings.Join(rows, "\n")
}

func (s *askSelection) cell(x, row int) cell {
	return cell{row: min(max(row, 0), len(s.lines)-1), col: min(max(x, 0), s.width)}
}

func (a *askPrompt) clearMouseSelection() { a.selection.sel.clear() }

func (a *askPrompt) selectMouse(msg tea.MouseMsg, row int) (tea.MouseMsg, string) {
	s := &a.selection
	switch e := msg.(type) {
	case tea.MouseClickMsg:
		if e.Button == tea.MouseLeft {
			if row >= 0 && row < len(s.lines) {
				s.sel.press(s.cell(e.X, row), s.lines)
				return nil, ""
			}
			s.sel.clear()
		}
	case tea.MouseMotionMsg:
		if s.sel.dragging {
			s.sel.drag(s.cell(e.X, row), s.lines)
			return nil, ""
		}
	case tea.MouseReleaseMsg:
		if e.Button != tea.MouseLeft || !s.sel.dragging {
			return nil, ""
		}
		s.sel.drag(s.cell(e.X, row), s.lines)
		clicked, text := s.sel.release(s.lines, false)
		if clicked {
			return tea.MouseClickMsg(e), ""
		}
		return nil, text
	}
	return msg, ""
}
