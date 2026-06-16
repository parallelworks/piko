package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

func (m Model) handleSessionSelectKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.state = stateReady
		m.sessionList = nil
		m.sessionCursor = 0
		m.textarea.Focus()
		return m, nil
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
			return m, nil
		}
		sel := m.sessionList[m.sessionCursor]
		m.sessionList = nil
		m.sessionCursor = 0
		m.state = stateReady
		m.textarea.Focus()
		if err := m.agent.ResumeSession(sel.Id); err != nil {
			return m, tea.Println(errorStyle.Render("Failed to resume session: " + err.Error()))
		}
		banner := dimStyle.Render("⏷ Resumed session — ") + sel.Title
		if history := m.renderHistory(m.agent.ConversationHistory()); history != "" {
			return m, tea.Println(banner + "\n\n" + history)
		}
		return m, tea.Println(banner)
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

	maxVisible := m.height - 5
	if maxVisible < 1 {
		maxVisible = 1
	}
	start := m.sessionCursor - maxVisible/2
	if start < 0 {
		start = 0
	}
	end := start + maxVisible
	if end > len(m.sessionList) {
		end = len(m.sessionList)
		start = end - maxVisible
		if start < 0 {
			start = 0
		}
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
func (m Model) renderHistory(items []HistoryItem) string {
	var parts []string
	for _, it := range items {
		switch it.Kind {
		case "user":
			parts = append(parts, userPrefixStyle.Render("you")+"\n"+it.Text)
		case "assistant":
			parts = append(parts, aiPrefixStyle.Render(m.agent.Model())+"\n"+RenderMarkdown(it.Text, m.contentWidth()))
		case "tool_call":
			line := "  " + toolDotStyle.Render("●") + " " + toolNameStyle.Render(it.ToolName)
			if s := summarizeToolArgs(it.ToolArgs); s != "" {
				line += toolArgsStyle.Render("(" + s + ")")
			}
			if diff := renderEditDiff(it.ToolName, it.ToolArgs, m.lineW()); diff != "" {
				line += "\n" + diff
			}
			parts = append(parts, line)
		case "tool_result":
			parts = append(parts, "    "+toolGutterStyle.Render("⎿")+" "+toolResultStyle.Render(summarizeToolResult(it.Text)))
		}
	}
	return strings.Join(parts, "\n")
}
