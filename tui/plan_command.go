package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// planModeName is the permission mode /plan switches into, crossing as a string
// for the same reason the approval modes do: tui does not import permissions.
const planModeName = "plan"

// planOpenArg is the /plan argument that hands the plan file to an editor, and
// planOpenInvocation is that form as it is displayed and recorded. Derived from
// the one literal so the argument the user types and the record it leaves cannot
// drift apart.
const planOpenArg = "open"

var planOpenInvocation = slashInvocationText("plan", planOpenArg)

// planFromChildHint refuses a /plan raised from a child's window. Every form of
// the command moves the session's mode, which is not a child's to move.
const planFromChildHint = "/plan works from the main session: press ↓, select main, then /plan."

// runPlanCommand handles /plan: it puts the session in plan mode, then answers
// with the plan it has — shown for a bare invocation, handed to an editor for
// `open`, or planned afresh from a request given as the argument.
//
// The switch files nothing of its own; the status line carries the mode, as it
// does for the shift+tab that lands in the same place. Only what /plan answers is
// filed, gutter-marked under the invocation that asked for it.
func (m FSModel) runPlanCommand(args string) (tea.Model, tea.Cmd) {
	args = strings.TrimSpace(args)
	root := m.session(rootSessionID)
	// The mode is the session's, so it is the root's: Engine.SetMode on a child
	// sets that child's ceiling instead, narrowing the subagent and leaving the
	// session where it was.
	if m.cur() != root {
		m.echoPlan(args)
		m.answerPlan(planFromChildHint, dimStyle)
		m.follow = true
		m.rebuild()
		return m, nil
	}
	switched := root.agent.PermissionModeString() != planModeName
	root.agent.SetPermissionModeByName(m.ctx, planModeName)
	if args != "" && args != planOpenArg {
		// The request names the plan file as well as opening it: namePlanFile slugs
		// the turn's prompt.
		return m.startTurn(slashInvocationText("plan", args), promptSpec{text: args}, nil)
	}

	body, path := root.agent.SavedPlan()
	// A switch is its own answer, so a bare /plan with nothing to show stays quiet
	// when it just made one. `open` named a file, so it always reports.
	if path == "" && switched && args != planOpenArg {
		return m, nil
	}
	m.echoPlan(args)
	var cmd tea.Cmd
	switch {
	case path == "":
		// Nothing to record: a session with no plan has nothing for a resumed
		// transcript to rebuild, and the line is stale the moment one is written.
		m.answerPlan(planNothingYet(switched), dimStyle)
	case args == planOpenArg:
		// The answer waits for the editor to exit; the row above is what says the
		// command was taken.
		m.planOpening = path
		cmd, _ = editPlanCmd(path)
	default:
		m.answerPlanFile(args, path)
		m.cur().items = append(m.cur().items, &planItem{plan: body})
	}
	m.follow = true
	m.rebuild()
	return m, cmd
}

// planCommandEdited answers a /plan open once the editor exits. The plan is not
// reprinted: the file is the record, and a bare /plan shows it on demand.
func (m FSModel) planCommandEdited(msg planEditedMsg) (tea.Model, tea.Cmd) {
	path := m.planOpening
	if path == "" {
		return m, nil // the approval pane's edit, or nobody's
	}
	m.planOpening = ""
	if msg.err != nil {
		m.answerPlan("Error: "+msg.err.Error(), errorStyle)
	} else {
		m.answerPlanFile(planOpenArg, path)
	}
	m.follow = true
	m.rebuild()
	return m, nil
}

// echoPlan files the invocation, so an answer never appears in the transcript
// without the command that asked for it.
func (m *FSModel) echoPlan(args string) {
	s := m.cur()
	s.items = append(s.items, &userItem{text: slashInvocationText("plan", args), who: m.agent.Username()})
	s.assistantOpen = false
}

// answerPlan files one gutter-marked line under the invocation above it.
func (m *FSModel) answerPlan(text string, style lipgloss.Style) {
	m.cur().items = append(m.cur().items, &commandAnswerItem{text: text, style: style})
}

// answerPlanFile files an answer naming the plan file and shares it with the
// conversation, which is what carries the record into the session file: the
// session sorts to the top of the resume picker and comes back with this block
// intact. The two go together — a record filed without being shared would not
// survive the session it was filed in.
func (m *FSModel) answerPlanFile(args, path string) {
	m.answerPlan(planAnswerLine(slashInvocationText("plan", args), path, m.contentWidth()), dimStyle)
	m.session(rootSessionID).agent.RecordCommandOutput("plan", args, path)
}

// planAnswerLine renders a plan record's answer: the plan file it named, prefixed
// when the invocation handed that file to an editor. Live display and a resumed
// transcript both come through here, so a record reads the same either way.
func planAnswerLine(invocation, path string, width int) string {
	prefix := ""
	if invocation == planOpenInvocation {
		prefix = "Opened plan in editor: "
	}
	return prefix + planPathHint(path, width-commandAnswerIndent-len(prefix))
}

// planNothingYet says the session has not planned. The mode clause holds only
// where /plan found the session already there, and is dropped where it just
// moved it.
func planNothingYet(switched bool) string {
	if switched {
		return "No plan written yet."
	}
	return "Already in plan mode. No plan written yet."
}
