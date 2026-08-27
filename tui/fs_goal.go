package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// GoalStatus is the session's /goal state as the marker above the composer
// reads it.
type GoalStatus struct {
	Active   bool
	Paused   bool
	Checking bool // an evaluation is in flight session-side
	Elapsed  time.Duration
}

type goalCommandResultMsg struct {
	args   string
	output string
	err    error
}

// handleGoalCommand reports what the command said and nothing more: the session
// owns the loop, so the turn a set or resumed goal starts arrives on the event
// feed like any other turn, including one another client started.
func (m FSModel) handleGoalCommand(args string) (tea.Model, tea.Cmd) {
	agent := m.sessions[0].agent
	m.follow = true
	return m, func() tea.Msg {
		output, err := agent.GoalCommand(args)
		return goalCommandResultMsg{args: args, output: output, err: err}
	}
}

// applyGoalCommandResult files the invocation and its answer under it, so a goal
// never appears in the transcript without the command that asked for it. Both go
// to the root whichever window typed it: the goal is the session's.
func (m FSModel) applyGoalCommandResult(msg goalCommandResultMsg) (tea.Model, tea.Cmd) {
	root := m.sessions[0]
	// /goal is the one command that runs mid-turn, and an echo appended behind an
	// open streaming block would draw above the rest of the response it interrupted.
	m.finalizeStreamingFor(root)
	root.items = append(root.items, &userItem{text: slashInvocationText("goal", msg.args), who: m.agent.Username()})
	root.assistantOpen = false
	if msg.err != nil {
		root.items = append(root.items, &commandAnswerItem{text: "Error: " + msg.err.Error(), style: errorStyle})
	} else {
		root.items = append(root.items, &commandAnswerItem{text: msg.output, style: lipgloss.NewStyle()})
	}
	m.follow = true
	m.rebuild()
	return m, nil
}

// goalProgressItem is one step of the session's loop. The line stays quiet and
// carries what it judged behind the same fold a tool call uses.
type goalProgressItem struct {
	msg       GoalProgressMsg
	collapsed bool
}

func (g *goalProgressItem) setCollapsed(v bool) { g.collapsed = v }
func (g *goalProgressItem) isCollapsed() bool   { return g.collapsed }

// Only a continuing step has anything folded away; a finish and a failure say
// everything on the line, and offering a fold that reveals nothing reads as a
// block that failed to open.
func (g *goalProgressItem) canCollapse(int) bool {
	return !g.msg.Achieved && g.msg.Err == "" && strings.TrimSpace(g.msg.Reason) != ""
}

func (g *goalProgressItem) render(width int) []string {
	w := max(width, 1)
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
	lines := styledLines(dimStyle, "", ansi.Wrap("○ Goal not yet met… continuing", w, ""))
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

// applyGoalProgress files a step of the loop, which belongs to the root session
// whichever window is being viewed. A stopped loop with nothing to report says
// so by filing nothing: it is the signal that unblocks a run following the loop.
func (m FSModel) applyGoalProgress(msg GoalProgressMsg) (tea.Model, tea.Cmd) {
	if msg.Stopped && msg.Err == "" {
		return m, nil
	}
	root := m.sessions[0]
	m.finalizeStreamingFor(root)
	root.items = append(root.items, &goalProgressItem{msg: msg, collapsed: !m.verbose})
	root.assistantOpen = false
	m.rebuild()
	return m, nil
}

// goalIndicatorRow is the marker on its own right-aligned line above the
// composer. A second indicator turns this into a parts slice; one does not.
func (m FSModel) goalIndicatorRow(width int) string {
	goal, style := m.goalIndicator()
	if goal == "" {
		return ""
	}
	return strings.Repeat(" ", max(width-lipgloss.Width(goal), 0)) + style.Render(goal)
}

// goalIndicator is the marker's text and its colour: lit while the loop is
// working, dim once it is paused. The status line takes the text alone, since
// it styles its whole line at once and a nested reset there would strip the
// colour from every badge after this one.
func (m FSModel) goalIndicator() (string, lipgloss.Style) {
	status := m.sessions[0].agent.GoalStatus()
	switch {
	case status.Paused:
		return "◎ /goal paused", dimStyle
	case status.Active:
		return "◎ /goal active (" + status.Elapsed.Truncate(time.Second).String() + ")", goalStyle
	}
	return "", dimStyle
}
