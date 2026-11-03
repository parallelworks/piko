package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// A preview question lists its options in a column this wide and frames the cursor's preview beside it.
const (
	askPreviewListWidth = 30
	askPreviewGap       = 4
	// askPreviewMinBox is the narrowest box drawn beside the options; a narrower prompt draws it under them.
	askPreviewMinBox = 24
)

const askNoPreview = "No preview available"

// previewLayout is where a preview question's page put its rows, in lines from the body's top, for the mouse.
type previewLayout struct {
	options   []int // the line each option starts on, then the line after the last
	listRight int   // the column past the options
	notesLeft int
	notesTop  int
	notesEnd  int
	chat      int
}

// at finds the option or chat row at line y and column x, or reports the notes.
func (l previewLayout) at(y, x int) (row int, notes, hit bool) {
	switch {
	case len(l.options) == 0:
		return 0, false, false
	case y >= l.notesTop && y < l.notesEnd && x >= l.notesLeft:
		return 0, true, true
	case y == l.chat:
		return len(l.options) - 1, false, true
	case x >= l.listRight:
		return 0, false, false
	}
	for i := 0; i+1 < len(l.options); i++ {
		if y >= l.options[i] && y < l.options[i+1] {
			return i, false, true
		}
	}
	return 0, false, false
}

// previewBody is a preview question's page: its options beside the cursor's preview and the notes, or above them when narrow, then the chat option.
func (q *askQuestion) previewBody(width, height int) string {
	question := boldStyle.Render(wrapPanelText(q.shown.Question, width, 0))
	top := 2 + lipgloss.Height(question)
	side := width >= askPreviewListWidth+askPreviewGap+askPreviewMinBox
	listWidth, column := width, width
	if side {
		listWidth, column = askPreviewListWidth, width-askPreviewListWidth-askPreviewGap
	}
	l := previewLayout{listRight: listWidth}
	var list []string
	for i, opt := range q.shown.Options {
		l.options = append(l.options, top+len(list))
		label := opt.Label
		if len(q.given.Picked) > 0 && q.given.Picked[0] == q.Options[i].Label {
			label += successStyle.Render(" ✓")
		}
		row := askOptionRow(i, q.picker.cursor == i, label, "", false, false, listWidth)
		list = append(list, strings.Split(strings.TrimSuffix(row, "\n"), "\n")...)
	}
	l.options = append(l.options, top+len(list))

	notes := q.notesLines(column)
	// The box gets what the budget leaves after the question, the blank and notes under it, its frame, the rule and the chat option.
	lines := height - top - 1 - len(notes) - 2 - 2
	if !side {
		lines -= len(list)
	}
	right := append(append(q.previewBox(column-4, lines), ""), notes...)
	var rows string
	if side {
		l.notesLeft = askPreviewListWidth + askPreviewGap
		l.notesTop = top + len(right) - len(notes)
		listBlock := lipgloss.NewStyle().Width(askPreviewListWidth).Render(strings.Join(list, "\n"))
		rows = lipgloss.JoinHorizontal(lipgloss.Top, listBlock, strings.Repeat(" ", askPreviewGap), strings.Join(right, "\n"))
	} else {
		l.notesTop = top + len(list) + len(right) - len(notes)
		rows = strings.Join(append(list, right...), "\n")
	}
	l.notesEnd = l.notesTop + len(notes)
	l.chat = top + lipgloss.Height(rows) + 1
	q.layout = l
	return "\n" + question + "\n\n" + rows + "\n" + ruleLine(width) + "\n" +
		askOptionRow(len(q.Options), q.picker.cursor == q.chatRow(), askChatLabel, "", false, false, width)
}

// notesLabel heads the notes line, and opened notes are typed after it, so opening them moves nothing.
func notesLabel() string { return accentStyle.Render("Notes:") + " " }

func newNotesRow() typedRow {
	r := newTypedRow("", "Add notes on this design…")
	r.promptWith(lipgloss.Width(notesLabel()), notesLabel)
	return r
}

// notesLines is the notes line under the preview: one clipped line until they are opened, then the typed row.
func (q *askQuestion) notesLines(width int) []string {
	if q.editingNotes {
		return strings.Split(strings.TrimSuffix(q.notes.view(true, width), "\n"), "\n")
	}
	text := strings.ReplaceAll(q.notes.value(), "\n", " ")
	if text == "" {
		text = "press n to add notes"
	}
	return []string{notesLabel() + dimStyle.Italic(true).Render(ansi.Truncate(text, max(width-lipgloss.Width(notesLabel()), 1), "…"))}
}

// previewBox frames the cursor's preview within inner columns and lines rows, as large as the question's largest so moving never shifts what is under it.
func (q *askQuestion) previewBox(inner, lines int) []string {
	inner = max(inner, 1)
	rendered := make([][]string, len(q.shown.Options))
	widest, tallest := lipgloss.Width(askNoPreview), 0
	for i, o := range q.shown.Options {
		rendered[i] = previewLines(o.Preview, inner)
		tallest = max(tallest, len(rendered[i]))
		for _, line := range rendered[i] {
			widest = max(widest, ansi.StringWidth(line))
		}
	}
	lines = max(min(tallest, lines), 1)
	if tallest > lines {
		widest = max(widest, ansi.StringWidth(previewCut(tallest))-2)
	}
	// On the chat row the last option's preview stays, as moving down from it leaves it.
	shown := rendered[min(q.picker.cursor, len(rendered)-1)]
	return framePreview(shown, min(widest, inner), lines)
}

func previewCut(hidden int) string {
	return fmt.Sprintf("─── ✂ ─── %d lines hidden ", hidden)
}

func previewLines(preview string, width int) []string {
	if strings.TrimSpace(preview) == "" {
		return []string{dimStyle.Render(askNoPreview)}
	}
	return strings.Split(RenderMarkdown(preview, width), "\n")
}

// framePreview frames lines inner columns wide and height rows tall; past that, its last row says how many it hides.
func framePreview(lines []string, inner, height int) []string {
	edge := strings.Repeat("─", inner+2)
	out := []string{dimStyle.Render("┌" + edge + "┐")}
	hidden := 0
	if len(lines) > height {
		hidden = len(lines) - height + 1
		lines = lines[:height-1]
	}
	for i := range height - min(hidden, 1) {
		line := ""
		if i < len(lines) {
			line = lines[i]
		}
		// The reset ends any style the preview left open before it reaches the frame.
		out = append(out, dimStyle.Render("│ ")+line+"\x1b[0m"+strings.Repeat(" ", max(inner-ansi.StringWidth(line), 0))+dimStyle.Render(" │"))
	}
	if hidden > 0 {
		cut := ansi.Truncate(previewCut(hidden), inner+2, "")
		out = append(out, warnStyle.Render("├"+cut+strings.Repeat("─", inner+2-ansi.StringWidth(cut))+"┤"))
	}
	return append(out, dimStyle.Render("└"+edge+"┘"))
}
