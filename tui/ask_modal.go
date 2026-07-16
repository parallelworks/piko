package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// askEvent is the renderer-independent outcome of a key press on the ask
// prompt; the two models map events to their own submit/cancel side effects.
type askEvent int

const (
	askNone askEvent = iota
	askSubmit
	askFreeText // open free-text entry; the answer's Chat reports which row
	askBack     // free text back to the option list
	askCancel
	askTyping // free-text keystroke for the textarea
)

// applyAskListKey mutates cursor/selection for a key press on the option list
// and reports what the caller should do next.
func applyAskListKey(key string, options []AskOption, multiSelect bool, cursor *int, selected map[int]bool) (askEvent, AskAnswer) {
	otherIdx := len(options) // the "write my own answer" row
	chatIdx := otherIdx + 1  // the "chat about this" row
	switch key {
	case "up", "k":
		if *cursor > 0 {
			*cursor--
		}
	case "down", "j":
		if *cursor < chatIdx {
			*cursor++
		}
	case " ", "space":
		if multiSelect && *cursor < otherIdx {
			selected[*cursor] = !selected[*cursor]
		}
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		if idx := int(key[0] - '1'); idx <= chatIdx {
			*cursor = idx
		}
	case "esc":
		return askCancel, AskAnswer{}
	case "enter":
		if *cursor >= otherIdx {
			return askFreeText, AskAnswer{Chat: *cursor == chatIdx}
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

// applyAskOtherKey interprets a key press in the ask prompt's free-text mode.
func applyAskOtherKey(key, typed string, hasOptions, chat bool) (askEvent, AskAnswer) {
	switch key {
	case "enter":
		answer := strings.TrimSpace(typed)
		if answer == "" {
			return askNone, AskAnswer{}
		}
		return askSubmit, AskAnswer{Text: answer, Chat: chat}
	case "esc":
		if hasOptions {
			// Back to the option list rather than cancelling outright.
			return askBack, AskAnswer{}
		}
		return askCancel, AskAnswer{}
	}
	return askTyping, AskAnswer{}
}

// renderAskPrompt renders an agent question as a footer panel.
func renderAskPrompt(header, question string, options []AskOption, multiSelect bool, cursor int, selected map[int]bool, other bool, inputView string, width int) string {
	if header == "" {
		header = "Question"
	}
	var b strings.Builder
	b.WriteString(panelHeader(header, width) + "\n\n")
	b.WriteString(boldStyle.Render(wrapPanelText(question, width, 0)) + "\n\n")

	if other {
		b.WriteString(inputView + "\n")
		return b.String()
	}

	for i, opt := range options {
		b.WriteString(askOptionRow(i, cursor, len(options), opt.Label, opt.Description, multiSelect, selected[i], width))
	}
	b.WriteString(askOptionRow(len(options), cursor, len(options), "Write my own answer…", "", false, false, width))
	b.WriteString(ruleLine(width) + "\n")
	b.WriteString(askOptionRow(len(options)+1, cursor, len(options), "Chat about this", "", false, false, width))
	return b.String()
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

func askOptionRow(i, cursor, otherIdx int, label, desc string, multiSelect, checked bool, width int) string {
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
	} else if i >= otherIdx {
		line = dimStyle.Render(line)
	}
	out := line + "\n"
	if desc != "" {
		pad := strings.Repeat(" ", indent)
		out += dimStyle.Render(pad+wrapPanelText(desc, width, indent)) + "\n"
	}
	return out
}
