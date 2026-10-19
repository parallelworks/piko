package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// PlanOpenArg is the /plan argument for an editor; planOpenInvocation derives from it so the two can't drift.
const PlanOpenArg = "open"

var planOpenInvocation = slashInvocationText("plan", PlanOpenArg)

// planFromChildHint: every form of /plan moves the session's mode, which isn't a child's to move.
const planFromChildHint = "/plan works from the main session: press ↓, select main, then /plan."

type planCommandResultMsg struct {
	args   string
	result PlanResult
	err    error
}

func (m FSModel) runPlanCommand(args string) (tea.Model, tea.Cmd) {
	args = strings.TrimSpace(args)
	root := m.session(rootSessionID)
	// The mode is the root's: SetMode on a child would narrow that subagent and leave the session as it was.
	if m.cur() != root {
		m.echoPlan(m.cur(), args)
		answerPlan(m.cur(), planFromChildHint, dimStyle)
		m.transcript.setFollow(true)
		m.rebuild()
		return m, nil
	}
	agent := root.agent
	return m, func() tea.Msg {
		res, err := agent.PlanCommand(args)
		return planCommandResultMsg{args: args, result: res, err: err}
	}
}

// applyPlanCommandResult files to the root whatever window is on screen: the plan is the session's.
func (m FSModel) applyPlanCommandResult(msg planCommandResultMsg) (tea.Model, tea.Cmd) {
	root := m.session(rootSessionID)
	if msg.err != nil {
		m.echoPlan(root, msg.args)
		answerPlan(root, "Error: "+msg.err.Error(), errorStyle)
		m.transcript.setFollow(true)
		m.rebuild()
		return m, nil
	}
	res := msg.result
	switch res.Action {
	case PlanQuiet:
		return m, nil
	case PlanTurn:
		// The request runs as a typed prompt, in the root's window, wherever the user has moved since.
		if root.turnInFlight() || m.pendingPrompt.text != "" {
			// Starting now would orphan the running turn's cancel; queue the request, as /plan as a message is refused.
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
		// The answer waits for the editor; the echo above says the command was taken.
		cmd, _ = editPlanCmd(res.Path, func(e planEditedMsg) tea.Msg {
			e.opened = res.Path
			return e
		})
	case res.Action == PlanShow:
		m.answerPlanLine(root, msg.args, res.Path)
		root.items = append(root.items, &planItem{plan: res.Body})
	default:
		// PlanAnswer, and whatever a session newer than this window answers with.
		answerPlan(root, res.Output, dimStyle)
	}
	m.transcript.setFollow(true)
	m.rebuild()
	return m, cmd
}

// planCommandEdited doesn't reprint the plan: the file is the record, and a bare /plan shows it.
func (m FSModel) planCommandEdited(msg planEditedMsg) (tea.Model, tea.Cmd) {
	path := msg.opened
	if path == "" {
		return m, nil
	}
	root := m.session(rootSessionID)
	if msg.err != nil {
		answerPlan(root, "Error: "+msg.err.Error(), errorStyle)
	} else {
		m.answerPlanLine(root, PlanOpenArg, path)
		// Filed here, as the session can't know the editor exited; recorded, a resume keeps this block.
		root.agent.RecordCommandOutput("plan", PlanOpenArg, path)
	}
	m.transcript.setFollow(true)
	m.rebuild()
	return m, nil
}

func (m *FSModel) replacePlanItem(body string) {
	items := m.session(rootSessionID).items
	for _, item := range slices.Backward(items) {
		if p, ok := item.(*planItem); ok {
			p.plan, p.lines = body, nil
			return
		}
	}
}

// echoPlan finalizes a streaming block first: another window's turn may be mid-response when the answer lands.
func (m *FSModel) echoPlan(s *agentSession, args string) {
	m.finalizeStreamingFor(s)
	s.items = append(s.items, &userItem{text: slashInvocationText("plan", args), who: s.agent.Username()})
}

func answerPlan(s *agentSession, text string, style lipgloss.Style) {
	s.items = append(s.items, &commandAnswerItem{text: text, style: style})
}

func (m *FSModel) answerPlanLine(s *agentSession, args, path string) {
	answerPlan(s, planAnswerLine(slashInvocationText("plan", args), path, m.contentWidth()), dimStyle)
}

// planAnswerLine serves live display and resume alike, so a record reads the same either way.
func planAnswerLine(invocation, path string, width int) string {
	prefix := ""
	if invocation == planOpenInvocation {
		prefix = "Opened plan in editor: "
	}
	return prefix + planPathHint(path, width-commandAnswerIndent-len(prefix))
}

// planRemoteHint uses pathTail, not planPathHint: a "~" would claim the path is local.
func planRemoteHint(path string, width int) string {
	const prefix = "Plan file is on the machine hosting this session: "
	return prefix + pathTail(path, width-len(prefix))
}
