package tui

import (
	"fmt"
	"strings"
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

// renderAskPrompt renders an agent question set off from the chat transcript: a
// highlighted header chip, the question in bold, and numbered options with
// their descriptions beneath — or the free-text input when other is active.
// A rule separates the "chat about this" escape hatch from the answer rows.
func renderAskPrompt(header, question string, options []AskOption, multiSelect bool, cursor int, selected map[int]bool, other bool, inputView string, width int) string {
	if header == "" {
		header = "Question"
	}
	var b strings.Builder
	b.WriteString("\n" + ruleLine(width) + "\n")
	b.WriteString(askChipStyle.Render(" "+header+" ") + "\n\n")
	b.WriteString(boldStyle.Render(question) + "\n\n")

	if other {
		b.WriteString(inputView + "\n")
		return b.String()
	}

	for i, opt := range options {
		b.WriteString(askOptionRow(i, cursor, len(options), opt.Label, opt.Description, multiSelect, selected[i]))
	}
	b.WriteString(askOptionRow(len(options), cursor, len(options), "Write my own answer…", "", false, false))
	b.WriteString(ruleLine(width) + "\n")
	b.WriteString(askOptionRow(len(options)+1, cursor, len(options), "Chat about this", "", false, false))
	return b.String()
}

func askOptionRow(i, cursor, otherIdx int, label, desc string, multiSelect, checked bool) string {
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
	line := prefix + num + box + label
	if i == cursor {
		line = boldStyle.Render(line)
	} else if i >= otherIdx {
		line = dimStyle.Render(line)
	}
	out := line + "\n"
	if desc != "" {
		indent := strings.Repeat(" ", len(prefix)+len(num)+len(box))
		out += dimStyle.Render(indent+desc) + "\n"
	}
	return out
}
