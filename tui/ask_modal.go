package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// handleAskKey drives the AskUserQuestion modal: a free-text entry when there
// are no options (or "Other" was chosen), otherwise a navigable option list.
func (m Model) handleAskKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.askOther {
		switch msg.String() {
		case "enter":
			answer := strings.TrimSpace(m.textarea.Value())
			if answer == "" {
				return m, nil
			}
			cmd := m.submitAsk(answer)
			return m, cmd
		case "esc":
			if len(m.askOptions) > 0 {
				// Back to the option list rather than cancelling outright.
				m.askOther = false
				m.textarea.Blur()
				return m, nil
			}
			cmd := m.submitAsk("")
			return m, cmd
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		return m, cmd
	}

	otherIdx := len(m.askOptions) // the "write my own answer" row
	switch msg.String() {
	case "up", "k":
		if m.askCursor > 0 {
			m.askCursor--
		}
		return m, nil
	case "down", "j":
		if m.askCursor < otherIdx {
			m.askCursor++
		}
		return m, nil
	case " ", "space":
		if m.askMultiSelect && m.askCursor < otherIdx {
			m.askSelected[m.askCursor] = !m.askSelected[m.askCursor]
		}
		return m, nil
	case "enter":
		if m.askCursor == otherIdx {
			m.askOther = true
			m.textarea.SetValue("")
			m.textarea.Placeholder = "Type your answer..."
			m.textarea.Focus()
			return m, nil
		}
		if m.askMultiSelect {
			var labels []string
			for i, opt := range m.askOptions {
				if m.askSelected[i] {
					labels = append(labels, opt.Label)
				}
			}
			if len(labels) == 0 {
				labels = append(labels, m.askOptions[m.askCursor].Label)
			}
			cmd := m.submitAsk(strings.Join(labels, ", "))
			return m, cmd
		}
		cmd := m.submitAsk(m.askOptions[m.askCursor].Label)
		return m, cmd
	case "esc":
		cmd := m.submitAsk("")
		return m, cmd
	}
	return m, nil
}

// submitAsk sends the answer back to the waiting tool, resets ask state, and
// returns a command echoing the answer to the transcript.
func (m *Model) submitAsk(answer string) tea.Cmd {
	if m.askResponseCh != nil {
		m.askResponseCh <- answer
		m.askResponseCh = nil
	}
	m.textarea.Reset()
	m.textarea.Placeholder = "Type a message (or /help for commands)..."
	m.askOptions = nil
	m.askSelected = nil
	m.askOther = false
	m.state = stateToolExec
	echo := answer
	if echo == "" {
		echo = "(dismissed)"
	}
	return tea.Println(userPrefixStyle.Render("you") + " " + echo)
}

// askModalView renders the AskUserQuestion prompt and its options.
func (m Model) askModalView() string {
	var b strings.Builder
	header := m.askHeader
	if header == "" {
		header = "Question"
	}
	b.WriteString(toolNameStyle.Render(header) + "\n")
	b.WriteString(m.askQuestion + "\n\n")

	if m.askOther {
		b.WriteString(m.inputView())
		return b.String()
	}

	for i, opt := range m.askOptions {
		b.WriteString(m.askRow(i, opt.Label, m.askMultiSelect && m.askSelected[i], opt.Description))
	}
	b.WriteString(m.askRow(len(m.askOptions), "Write my own answer…", false, ""))
	return b.String()
}

func (m Model) askRow(i int, label string, checked bool, desc string) string {
	cursor := "  "
	if i == m.askCursor {
		cursor = "> "
	}
	box := ""
	if m.askMultiSelect && i < len(m.askOptions) {
		if checked {
			box = "[x] "
		} else {
			box = "[ ] "
		}
	}
	line := cursor + box + label
	if i == m.askCursor {
		line = boldStyle.Render(line)
	} else if i == len(m.askOptions) {
		line = dimStyle.Render(line)
	}
	if desc != "" {
		line += dimStyle.Render("  — " + desc)
	}
	return line + "\n"
}
