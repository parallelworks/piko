package tui

import (
	"cmp"
	"strconv"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
)

// agentDecisionMsg is who answered a tool call's approval, or a review of it starting.
type agentDecisionMsg struct {
	Decision serverapi.ToolDecision
	Session  string
}

// decisionLabel says who decided what on an approval; render it with plainStyle. A rebuilt transcript has no
// warning beside it, so it carries the reviewer's rationale itself.
func decisionLabel(d serverapi.ToolDecision, withRationale bool) string {
	who := "Auto-reviewer"
	if d.By == serverapi.DecisionByUser {
		who = cmp.Or(d.Username, "You")
	}
	var verdict string
	mark, markStyle := "✗", dimStyle
	switch d.Status {
	case serverapi.DecisionApproved:
		verdict, mark, markStyle = who+" approved", "✓", successStyle
	case serverapi.DecisionDenied:
		verdict = who + " denied"
	case serverapi.DecisionTimedOut:
		verdict = "Auto-review timed out"
	default:
		verdict = "Auto-review failed"
	}
	label := markStyle.Render(mark) + " " + verdict
	if d.Note != "" {
		label += " (" + d.Note + ")"
	}
	// A multi-line command would render its later lines flush-left, outside the gutter.
	label += "\n" + resultGutter() + dimStyle.Render(textutil.Clip(sanitizeLabel(d.Action), 70))
	if withRationale && d.By == serverapi.DecisionByAutoReviewer && d.Status != serverapi.DecisionApproved && d.Rationale != "" {
		label += "\n" + resultIndent + dimStyle.Render(sanitizeLabel(d.Rationale))
	}
	return label
}

// applyDecision tracks s's running reviews and draws a reviewer's verdict in its transcript.
func (m *FSModel) applyDecision(s *agentSession, d serverapi.ToolDecision) {
	if d.Status == serverapi.DecisionReviewing {
		// A start can arrive after its verdict: a task's verdict goes out at once, its start may wait in the turn's buffer.
		if s.decided[d.CallId] {
			return
		}
		if s.reviewing == nil {
			s.reviewing = map[string]bool{}
		}
		s.reviewing[d.CallId] = true
		return
	}
	delete(s.reviewing, d.CallId)
	if s.decided == nil {
		s.decided = map[string]bool{}
	}
	s.decided[d.CallId] = true
	// Nothing was settled; the review just stops running.
	if d.Status == serverapi.DecisionAborted {
		return
	}
	// The window that answered a person's prompt already says so, naming the agent it was for.
	if d.By == serverapi.DecisionByUser {
		return
	}
	// Not local: the session's history records the verdict, so a reseed draws it under its call instead.
	s.items = appendDecision(s.items, s.runningCall(d.CallId, ""), d, false)
	if m.isActive(s.id) {
		m.rebuild()
	}
}

// appendDecision files a verdict under its call; only a plain approval folds into the call's run.
func appendDecision(items []transcriptItem, call *toolItem, d serverapi.ToolDecision, withRationale bool) []transcriptItem {
	plain := d.Status == serverapi.DecisionApproved && d.Note == ""
	if call != nil && d.By == serverapi.DecisionByAutoReviewer && plain {
		call.approved = true
		return items
	}
	line := &noticeItem{text: decisionLabel(d, withRationale), style: plainStyle}
	if call != nil {
		if filed, ok := fileUnderCall(items, call, line, !plain); ok {
			return filed
		}
	}
	if plain {
		return appendApproval(items, line)
	}
	return append(items, line)
}

// reviewingWord is the activity line while reviews run, as Codex's footer reads.
func reviewingWord(n int) string {
	if n == 1 {
		return "Reviewing approval request"
	}
	return "Reviewing " + strconv.Itoa(n) + " approval requests"
}
