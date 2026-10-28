package tui

import (
	"strings"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// typedRowMaxHeight caps how far a typed row grows; a longer note scrolls inside it.
const typedRowMaxHeight = 5

// typedRow is a prompt option typed into in place, so a prompt never borrows the composer.
type typedRow struct {
	num   string // the row's "4. ", or "" on a prompt whose rows are unnumbered
	input textarea.Model
}

func newTypedRow(num, label string) typedRow {
	ta := newTextarea(1, typedRowMaxHeight)
	ta.Placeholder = label
	width := lipgloss.Width(pickerPointer + num)
	ta.SetPromptFunc(width, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return listRow(num, true)
		}
		return strings.Repeat(" ", width)
	})
	return typedRow{num: num, input: ta}
}

// view draws one clipped line away from the cursor, so a long note costs the prompt rows only while it is being typed.
func (r *typedRow) view(focused bool, width int) string {
	if !focused {
		text := strings.ReplaceAll(r.input.Value(), "\n", " ")
		if text == "" {
			text = r.input.Placeholder
		}
		return dimStyle.Render("  "+r.num+ansi.Truncate(text, max(width-len("  "+r.num), 1), "...")) + "\n"
	}
	r.setWidth(width)
	return r.input.View() + "\n"
}

func (r *typedRow) setWidth(width int) { r.input.SetWidth(max(width, 1)) }

func (r *typedRow) height(focused bool) int {
	if !focused {
		return 1
	}
	return r.input.Height()
}

func (r *typedRow) update(msg tea.Msg) tea.Cmd {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		msg = normalizeRuneKey(k)
	}
	var cmd tea.Cmd
	r.input, cmd = r.input.Update(msg)
	return cmd
}

func (r *typedRow) value() string { return strings.TrimSpace(r.input.Value()) }

// navKey reports whether a key drives the prompt rather than the row: digits and k/j are text here,
// and ↑/↓ move between the row's lines before they leave it.
func (r *typedRow) navKey(key string) bool {
	switch key {
	case "up":
		return atFirstRow(&r.input)
	case "down":
		return atLastRow(&r.input)
	case "enter", "esc":
		return true
	}
	return false
}
