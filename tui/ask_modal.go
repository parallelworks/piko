package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// askEvent is what a key press on the question's option list decides.
type askEvent int

const (
	askNone askEvent = iota
	askSubmit
	askCancel
)

// applyAskListKey mutates cursor/selection for a key press on the option list
// and reports what the caller should do next. The typed row below the options
// takes its own Enter.
func applyAskListKey(key string, options []AskOption, multiSelect bool, cursor *int, selected map[int]bool) (askEvent, AskAnswer) {
	last := askRows(len(options)) - 1
	switch key {
	case "up", "k":
		if *cursor > 0 {
			*cursor--
		}
	case "down", "j":
		if *cursor < last {
			*cursor++
		}
	case " ", "space":
		if multiSelect && *cursor < len(options) {
			selected[*cursor] = !selected[*cursor]
		}
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		if idx := int(key[0] - '1'); idx <= last {
			*cursor = idx
		}
	case "esc":
		return askCancel, AskAnswer{}
	case "enter":
		if *cursor == len(options)+1 {
			return askSubmit, AskAnswer{Chat: true}
		}
		if multiSelect {
			var labels []string
			for i, opt := range options {
				if selected[i] {
					labels = append(labels, opt.Label)
				}
			}
			if len(labels) == 0 {
				labels = append(labels, options[*cursor].Label)
			}
			return askSubmit, AskAnswer{Text: strings.Join(labels, ", ")}
		}
		return askSubmit, AskAnswer{Text: options[*cursor].Label}
	}
	return askNone, AskAnswer{}
}

const askChatLabel = "Chat about this"

// askRows counts a question's rows: its options, its own-answer row and the chat option, or one typed row alone.
func askRows(options int) int {
	if options == 0 {
		return 1
	}
	return options + 2
}

func newAskAnswerRow(options int) typedRow {
	if options == 0 {
		return newTypedRow("", "Type your answer…")
	}
	return newTypedRow(fmt.Sprintf("%d. ", options+1), "Write my own answer…")
}

// renderAskPrompt renders an agent question as a footer panel.
func renderAskPrompt(header, question string, options []AskOption, multiSelect bool, cursor int, selected map[int]bool, answer *typedRow, hint string, width int) string {
	if header == "" {
		header = "Question"
	}
	var b strings.Builder
	b.WriteString("\n" + boldStyle.Render(wrapPanelText(question, width, 0)) + "\n\n")

	for i, opt := range options {
		b.WriteString(askOptionRow(i, cursor, opt.Label, opt.Description, multiSelect, selected[i], width))
	}
	b.WriteString(answer.view(cursor == len(options), width))
	if len(options) > 0 {
		b.WriteString(ruleLine(width) + "\n")
		b.WriteString(askOptionRow(len(options)+1, cursor, askChatLabel, "", false, false, width))
	}
	return panelView(header, b.String()+"\n", hint, width)
}

// askIndent is the hanging indent askOptionRow lays wrapped label/description
// lines under: the two-column prefix, the "N. " number, and the multi-select
// checkbox. Row i's number matches renderAskPrompt's "%d. " numbering.
func askIndent(i int, multiSelect bool) int {
	indent := len("  ") + len(fmt.Sprintf("%d. ", i+1))
	if multiSelect {
		indent += len("[ ] ")
	}
	return indent
}

// askOptionHeight is the number of screen lines askOptionRow draws for one row:
// the wrapped label plus, when present, the wrapped description. The mouse
// hit-test (askRowAtY) sums these so hover/click line up with what's rendered.
func askOptionHeight(label, desc string, width, indent int) int {
	h := lipgloss.Height(wrapPanelText(label, width, indent))
	if desc != "" {
		h += lipgloss.Height(wrapPanelText(desc, width, indent))
	}
	return h
}

func askOptionRow(i, cursor int, label, desc string, multiSelect, checked bool, width int) string {
	prefix := "  "
	if i == cursor {
		prefix = "> "
	}
	num := fmt.Sprintf("%d. ", i+1)
	box := ""
	if multiSelect {
		if checked {
			box = "[x] "
		} else {
			box = "[ ] "
		}
	}
	indent := len(prefix) + len(num) + len(box)
	line := prefix + num + box + wrapPanelText(label, width, indent)
	if i == cursor {
		line = boldStyle.Render(prefix+num+box) + wrapUnderlined(label, width, indent)
	}
	out := line + "\n"
	if desc != "" {
		pad := strings.Repeat(" ", indent)
		out += dimStyle.Render(pad+wrapPanelText(desc, width, indent)) + "\n"
	}
	return out
}
