package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

func (m Model) handleSessionSelectKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.state = stateReady
		m.sessionList = nil
		m.sessionCursor = 0
		m.textarea.Focus()
		return m.drainQueue(nil)
	case "up", "k":
		if m.sessionCursor > 0 {
			m.sessionCursor--
		}
		return m, nil
	case "down", "j":
		if m.sessionCursor < len(m.sessionList)-1 {
			m.sessionCursor++
		}
		return m, nil
	case "enter":
		if len(m.sessionList) == 0 {
			m.state = stateReady
			m.textarea.Focus()
			return m.drainQueue(nil)
		}
		sel := m.sessionList[m.sessionCursor]
		m.sessionList = nil
		m.sessionCursor = 0
		m.state = stateReady
		m.textarea.Focus()
		if err := m.agent.ResumeSession(sel.Id); err != nil {
			return m.drainQueue([]tea.Cmd{printMessage(errorStyle.Render("Failed to resume session: " + err.Error()))})
		}
		m.inputHistory = seedFromConversation(m.inputHistory, m.agent.ConversationHistory())
		m.historyIdx = len(m.inputHistory)
		// Pending pastes belong to the previous session; drop them so recalled
		// prompts can't attach them into this one.
		m.resetImages()
		m.seedImageCounter(m.agent.ConversationHistory())
		banner := dimStyle.Render("⏷ Resumed session — ") + sel.Title
		if history := m.renderHistory(m.agent.ConversationHistory()); history != "" {
			return m.drainQueue([]tea.Cmd{printMessage(banner + "\n\n" + history)})
		}
		return m.drainQueue([]tea.Cmd{printMessage(banner)})
	}
	return m, nil
}

// sessionPickerView renders the resume picker, one line per session, windowed to
// fit the terminal height.
func (m Model) sessionPickerView() string {
	out := boldStyle.Render("Resume a session") + "\n\n"
	if len(m.sessionList) == 0 {
		return out + dimStyle.Render("  No saved sessions. Press esc to go back.") + "\n"
	}

	maxVisible := max(m.height-5, 1)
	start := max(m.sessionCursor-maxVisible/2, 0)
	end := start + maxVisible
	if end > len(m.sessionList) {
		end = len(m.sessionList)
		start = max(end-maxVisible, 0)
	}

	if start > 0 {
		out += dimStyle.Render("  ↑ more above") + "\n"
	}
	for i := start; i < end; i++ {
		s := m.sessionList[i]
		line := s.Title + dimStyle.Render("  ·  "+s.Subtitle)
		if i == m.sessionCursor {
			out += boldStyle.Render("> "+s.Title) + dimStyle.Render("  ·  "+s.Subtitle) + "\n"
		} else {
			out += "  " + line + "\n"
		}
	}
	if end < len(m.sessionList) {
		out += dimStyle.Render("  ↓ more below") + "\n"
	}
	return out
}

// renderHistory formats a resumed conversation for printing into the transcript.
// Each message is separated by a blank line, except a tool result, which hugs
// its preceding tool call — matching the live transcript's spacing.
func (m Model) renderHistory(items []HistoryItem) string {
	var b strings.Builder
	for _, it := range items {
		var part string
		switch it.Kind {
		case "user":
			part = userPrefixStyle.Render("you") + "\n" + it.Text
		case "assistant":
			part = aiPrefixStyle.Render(m.agent.Model()) + "\n" + RenderMarkdown(it.Text, m.contentWidth())
		case "tool_call":
			part = "  " + toolDotStyle.Render("●") + " " + toolNameStyle.Render(it.ToolName)
			if s := summarizeToolArgs(it.ToolArgs); s != "" {
				part += toolArgsStyle.Render("(" + s + ")")
			}
			if diff := renderEditDiff(it.ToolName, it.ToolArgs, m.lineW(), 0); diff != "" {
				part += "\n" + diff
			}
		case "tool_result":
			part = "    " + toolGutterStyle.Render("⎿") + " " + toolResultStyle.Render(summarizeToolResult(it.Text))
		default:
			continue
		}
		if b.Len() > 0 {
			if it.Kind == "tool_result" {
				b.WriteString("\n")
			} else {
				b.WriteString("\n\n")
			}
		}
		b.WriteString(part)
	}
	return b.String()
}
