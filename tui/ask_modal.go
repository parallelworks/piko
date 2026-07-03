package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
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

// handleAskKey drives the AskUserQuestion modal: a free-text entry when there
// are no options (or "Other"/"Chat about this" was chosen), otherwise a
// navigable option list.
func (m Model) handleAskKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.askOther {
		switch ev, answer := applyAskOtherKey(msg.String(), m.textarea.Value(), len(m.askOptions) > 0, m.askChat); ev {
		case askSubmit:
			cmd := m.submitAsk(answer)
			return m, cmd
		case askBack:
			m.askOther = false
			m.askChat = false
			m.textarea.Blur()
			return m, nil
		case askCancel:
			return m.cancelAsk()
		case askNone:
			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		return m, cmd
	}

	switch ev, answer := applyAskListKey(msg.String(), m.askOptions, m.askMultiSelect, &m.askCursor, m.askSelected); ev {
	case askSubmit:
		cmd := m.submitAsk(answer)
		return m, cmd
	case askFreeText:
		m.askOther = true
		m.askChat = answer.Chat
		m.openAskInput(answer.Chat)
	case askCancel:
		return m.cancelAsk()
	}
	return m, nil
}

// cancelAsk abandons the question by interrupting the whole turn (Claude Code
// parity) — answering "dismissed" invites the model to immediately re-ask. Esc
// on the deny-feedback prompt keeps the plain denial instead: the permission
// decision was already made, only its explanation is being abandoned.
func (m Model) cancelAsk() (tea.Model, tea.Cmd) {
	if m.askFeedback {
		cmd := m.submitAsk(AskAnswer{})
		return m, cmd
	}
	if m.askOther {
		// Discard the partial answer; a draft typed before the question appeared
		// only exists in list mode, where the box is untouched.
		m.textarea.Reset()
	}
	m.resetAsk()
	cmd := m.interruptTurn()
	return m, cmd
}

// submitAsk sends the answer back to the waiting tool, resets ask state, and
// returns a command echoing the answer to the transcript.
func (m *Model) submitAsk(answer AskAnswer) tea.Cmd {
	if m.askResponseCh != nil {
		m.askResponseCh <- answer
		m.askResponseCh = nil
	}
	m.textarea.Reset()
	m.resetAsk()
	m.state = stateToolExec
	echo := answer.Text
	if echo == "" {
		echo = "(dismissed)"
	}
	return tea.Println(userPrefixStyle.Render("you") + " " + echo)
}

func (m *Model) resetAsk() {
	m.askResponseCh = nil
	m.askOptions = nil
	m.askSelected = nil
	m.askCursor = 0
	m.askOther = false
	m.askChat = false
	m.askFeedback = false
	m.textarea.Placeholder = "Type a message (or /help for commands)..."
}

// askModalView renders the AskUserQuestion prompt and its options.
func (m Model) askModalView() string {
	return renderAskPrompt(m.askHeader, m.askQuestion, m.askOptions, m.askMultiSelect, m.askCursor, m.askSelected, m.askOther, m.inputView(), m.lineW())
}

// renderAskPrompt renders an agent question set off from the chat transcript: a
// highlighted header chip, the question in bold, and numbered options with
// their descriptions beneath — or the free-text input when other is active.
// A rule separates the "chat about this" escape hatch from the answer rows.
// Shared by the inline and full-screen models.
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
