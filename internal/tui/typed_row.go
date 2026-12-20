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
	boxed bool   // a multi-select row, ticked while it holds text
	input textarea.Model
}

func newTypedRow(num, label string) typedRow {
	ta := newTextarea(1, typedRowMaxHeight)
	ta.Placeholder = label
	r := typedRow{num: num, input: ta}
	r.setPrompt()
	return r
}

func newBoxedRow(num, label string) typedRow {
	r := newTypedRow(num, label)
	r.boxed = true
	r.setPrompt()
	return r
}

// prefix is what precedes the text: the row's number, then its box on a multi-select question.
func (r *typedRow) prefix() string {
	if !r.boxed {
		return r.num
	}
	return r.num + askBox(r.value() != "")
}

func (r *typedRow) setPrompt() {
	prefix := r.prefix()
	r.promptWith(lipgloss.Width(pickerPointer+prefix), func() string { return listRow(prefix, true) })
}

// promptWith draws first before the row's first line and indents the lines under it to match.
func (r *typedRow) promptWith(width int, first func() string) {
	r.input.SetPromptFunc(width, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return first()
		}
		return strings.Repeat(" ", width)
	})
}

// view draws one clipped line away from the cursor, so a long note costs the prompt rows only while it is being typed.
func (r *typedRow) view(focused bool, width int) string {
	prefix := r.prefix()
	if !focused {
		text := strings.ReplaceAll(r.input.Value(), "\n", " ")
		if text == "" {
			text = r.input.Placeholder
		}
		return dimStyle.Render("  "+prefix+ansi.Truncate(text, max(width-len("  "+prefix), 1), "...")) + "\n"
	}
	if r.boxed {
		r.setPrompt() // the box ticks and clears with the text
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
