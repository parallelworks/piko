package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// PlanOpenArg is the /plan argument that hands the plan file to an editor, and
// planOpenInvocation is that form as it is displayed and recorded. Derived from
// the one literal so the argument the user types and the record it leaves cannot
// drift apart.
const PlanOpenArg = "open"

var planOpenInvocation = slashInvocationText("plan", PlanOpenArg)

// planFromChildHint refuses a /plan raised from a child's window. Every form of
// the command moves the session's mode, which is not a child's to move.
const planFromChildHint = "/plan works from the main session: press ↓, select main, then /plan."

type planCommandResultMsg struct {
	args   string
	result PlanResult
	err    error
}

// runPlanCommand handles /plan: the session enters plan mode, files what the
// command answered, and reports it back for this window to draw.
func (m FSModel) runPlanCommand(args string) (tea.Model, tea.Cmd) {
	args = strings.TrimSpace(args)
	root := m.session(rootSessionID)
	// The mode is the session's, so it is the root's: Engine.SetMode on a child
	// sets that child's ceiling instead, narrowing the subagent and leaving the
	// session where it was.
	if m.cur() != root {
		m.echoPlan(m.cur(), args)
		answerPlan(m.cur(), planFromChildHint, dimStyle)
		m.follow = true
		m.rebuild()
		return m, nil
	}
	agent := root.agent
	return m, func() tea.Msg {
		res, err := agent.PlanCommand(args)
		return planCommandResultMsg{args: args, result: res, err: err}
	}
}

// applyPlanCommandResult draws what the session answered. It files to the root
// whichever window is on screen by the time the answer lands: the plan is the
// session's, and the command was raised there.
func (m FSModel) applyPlanCommandResult(msg planCommandResultMsg) (tea.Model, tea.Cmd) {
	root := m.session(rootSessionID)
	if msg.err != nil {
		m.echoPlan(root, msg.args)
		answerPlan(root, "Error: "+msg.err.Error(), errorStyle)
		m.follow = true
		m.rebuild()
		return m, nil
	}
	res := msg.result
	switch res.Action {
	case PlanQuiet:
		return m, nil
	case PlanTurn:
		// The request is a prompt the user typed, so it goes the way every other
		// prompt does. The window may have moved while the session answered, and
		// the turn belongs to the conversation that asked for it.
		if root.turnInFlight() {
			// Starting it here would open a second turn and orphan the first one's
			// cancel. The request queues, not the invocation: a background queue
			// sends its text as a prompt, and /plan as a message is refused.
			root.queued = append(root.queued, msg.args)
			return m, nil
		}
		m.switchSession(0)
		return m.startTurn(slashInvocationText("plan", msg.args), promptSpec{text: msg.args}, nil)
	}
	m.echoPlan(root, msg.args)
	var cmd tea.Cmd
	switch {
	case res.Action == PlanOpen && root.agent.Remote():
		answerPlan(root, planRemoteHint(res.Path, m.contentWidth()-commandAnswerIndent), dimStyle)
	case res.Action == PlanOpen:
		// The answer waits for the editor to exit; the row above is what says the
		// command was taken.
		m.planOpening = res.Path
		cmd, _ = editPlanCmd(res.Path)
	case res.Action == PlanShow:
		m.answerPlanLine(root, msg.args, res.Path)
		root.items = append(root.items, &planItem{plan: res.Body})
	default:
		// PlanAnswer, and whatever a session newer than this window answers with.
		answerPlan(root, res.Output, dimStyle)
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
	root := m.session(rootSessionID)
	if msg.err != nil {
		answerPlan(root, "Error: "+msg.err.Error(), errorStyle)
	} else {
		m.answerPlanLine(root, PlanOpenArg, path)
		// Filed here rather than by the session, which cannot know the editor has
		// exited. Sharing it with the conversation is what carries the record into
		// the session file, so a resume comes back with this block intact.
		root.agent.RecordCommandOutput("plan", PlanOpenArg, path)
	}
	m.follow = true
	m.rebuild()
	return m, nil
}

// echoPlan files the invocation, so an answer never appears in the transcript
// without the command that asked for it. The answer travels back over the wire,
// so a turn another window started can be streaming by the time it lands; an
// echo appended behind an open block would draw above the response it landed in
// the middle of.
func (m *FSModel) echoPlan(s *agentSession, args string) {
	m.finalizeStreamingFor(s)
	s.items = append(s.items, &userItem{text: slashInvocationText("plan", args), who: s.agent.Username()})
	s.assistantOpen = false
}

// answerPlan files one gutter-marked line under the invocation above it.
func answerPlan(s *agentSession, text string, style lipgloss.Style) {
	s.items = append(s.items, &commandAnswerItem{text: text, style: style})
}

func (m *FSModel) answerPlanLine(s *agentSession, args, path string) {
	answerPlan(s, planAnswerLine(slashInvocationText("plan", args), path, m.contentWidth()), dimStyle)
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

// planRemoteHint says where a plan file this machine cannot reach actually
// lives, fitted into width columns. pathTail, not planPathHint: a "~" would
// claim the path is local.
func planRemoteHint(path string, width int) string {
	const prefix = "Plan file is on the machine hosting this session: "
	return prefix + pathTail(path, width-len(prefix))
}
