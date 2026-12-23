package tui

import (
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/internal/textutil"
)

type goalCommandResultMsg struct {
	args   string
	output string
	err    error
}

// handleGoalCommand starts no turn: the session owns the loop, whose turns arrive as events.
func (m FSModel) handleGoalCommand(args string) (tea.Model, tea.Cmd) {
	agent := m.sessions[0].agent
	if strings.EqualFold(strings.TrimSpace(args), "edit") {
		return m, func() tea.Msg {
			condition, err := agent.GoalCondition()
			return goalConditionMsg{condition: condition, err: err}
		}
	}
	m.transcript.setFollow(true)
	return m, func() tea.Msg {
		output, err := agent.GoalCommand(args)
		return goalCommandResultMsg{args: args, output: output, err: err}
	}
}

type goalConditionMsg struct {
	condition string
	err       error
}

// applyGoalCondition loads a bare /goal edit's condition into the input to rewrite.
func (m FSModel) applyGoalCondition(msg goalConditionMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.err != nil:
		m.addNotice("Error: "+msg.err.Error(), errorStyle)
	case msg.condition == "":
		m.addNotice("No goal set", dimStyle)
	default:
		m.composer.setValue("/goal edit " + msg.condition)
	}
	m.rebuild()
	return m, nil
}

// applyGoalCommandResult files the invocation and answer on the root, whichever window typed it.
func (m FSModel) applyGoalCommandResult(msg goalCommandResultMsg) (tea.Model, tea.Cmd) {
	root := m.sessions[0]
	m.echoCommand(root, "goal", msg.args)
	root.items = append(root.items, commandAnswer(msg.output, msg.err))
	m.transcript.setFollow(true)
	m.rebuild()
	return m, nil
}

const goalContinuingLine = "○ Goal not yet met… continuing"

// goalProgressItem keeps what the check judged behind the same fold a tool call uses.
type goalProgressItem struct {
	msg       GoalProgressMsg
	collapsed bool
}

func (g *goalProgressItem) setCollapsed(v bool) { g.collapsed = v }
func (g *goalProgressItem) isCollapsed() bool   { return g.collapsed }

// A fold that reveals nothing reads as a failed block, so only a continuing step offers one.
func (g *goalProgressItem) canCollapse(int) bool {
	return !g.msg.Achieved && g.msg.Err == "" && g.msg.ResumeAt.IsZero() && g.msg.Waited == 0 && strings.TrimSpace(g.msg.Reason) != ""
}

func (g *goalProgressItem) headerRows(width int) int {
	return strings.Count(ansi.Wrap(g.line(), max(width, 1), ""), "\n") + 1
}

// line is a continuing step's, or a check-in's, which starts a turn without a check behind it.
func (g *goalProgressItem) line() string {
	if g.msg.Waited > 0 {
		// Whole minutes, as the web draws it: check-ins come on the minute, so seconds would only ever read 0s.
		waited := g.msg.Waited.Truncate(time.Minute)
		label := textutil.FormatDuration(waited)
		if waited < time.Hour {
			label = strconv.Itoa(int(waited.Minutes())) + "m"
		}
		return "○ Goal check-in: background work still running (" + label + ")"
	}
	return goalContinuingLine
}

func (g *goalProgressItem) render(width int) []string {
	w := max(width, 1)
	if !g.msg.ResumeAt.IsZero() {
		text := "◎ Usage limit reached. The goal is checked again at " + g.msg.ResumeAt.Local().Format("Jan 2 15:04") + "."
		if g.msg.Err != "" {
			text = "◎ Goal check failed: " + g.msg.Err +
				"\n   The goal is checked again at " + g.msg.ResumeAt.Local().Format("Jan 2 15:04") + "."
		}
		return styledLines(warnStyle, "", ansi.Wrap(text, w, ""))
	}
	if g.msg.Err != "" {
		text := "◎ Goal check failed: " + g.msg.Err +
			"\n   The goal is still set and is checked again after the next turn."
		return styledLines(warnStyle, "", ansi.Wrap(text, w, ""))
	}
	if g.msg.Achieved {
		meta := " (" + g.msg.Elapsed.Truncate(time.Second).String() +
			" · " + plural(g.msg.Turns, "turn") +
			" · " + compactCount(g.msg.Tokens) + " tokens)"
		return []string{successStyle.Render("✓") + " " + boldStyle.Render("Goal achieved") + dimStyle.Render(meta)}
	}
	lines := styledLines(dimStyle, "", ansi.Wrap(g.line(), w, ""))
	if g.collapsed || !g.canCollapse(width) {
		return lines
	}
	for _, row := range []struct{ label, body string }{
		{"Goal: ", g.msg.Condition},
		{"Reason: ", g.msg.Reason},
	} {
		if strings.TrimSpace(row.body) == "" {
			continue
		}
		wrapped := ansi.Wrap(row.label+row.body, max(w-goalDetailIndent, 4), "")
		lines = append(lines, styledLines(dimStyle, strings.Repeat(" ", goalDetailIndent), wrapped)...)
	}
	return lines
}

// goalDetailIndent aligns the expanded rows under the line's glyph.
const goalDetailIndent = 2

// applyGoalProgress files each step on the root, whichever window is viewed.
func (m FSModel) applyGoalProgress(msg GoalProgressMsg) (tea.Model, tea.Cmd) {
	// A clean stop shows nothing: it only signals the end, unblocking a run following the loop.
	if msg.Stopped && msg.Err == "" {
		return m, nil
	}
	root := m.sessions[0]
	m.finalizeStreamingFor(root)
	root.items = append(root.items, &goalProgressItem{msg: msg, collapsed: !m.transcript.verbose})
	m.rebuild()
	return m, nil
}

// goalIndicatorRow is the marker, right-aligned on its own line above the composer.
func (m FSModel) goalIndicatorRow(width int) string {
	goal, style := m.goalIndicator()
	if goal == "" {
		return ""
	}
	return strings.Repeat(" ", max(width-lipgloss.Width(goal), 0)) + style.Render(goal)
}

// goalIndicator returns the style apart: a nested reset would strip later status-line badges.
func (m FSModel) goalIndicator() (string, lipgloss.Style) {
	status := m.sessions[0].agent.GoalStatus()
	switch {
	case status.Paused:
		return "◎ /goal paused", dimStyle
	case status.Active:
		elapsed := time.Duration(status.ElapsedMs) * time.Millisecond
		return "◎ /goal active (" + elapsed.Truncate(time.Second).String() + ")", goalStyle
	}
	return "", dimStyle
}
