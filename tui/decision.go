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
	label := "  " + markStyle.Render(mark) + " " + verdict
	if d.Note != "" {
		label += " (" + d.Note + ")"
	}
	// A multi-line command would render its later lines flush-left, outside the gutter.
	label += "\n    " + toolGutterStyle.Render("⎿") + " " + dimStyle.Render(textutil.Clip(sanitizeLabel(d.Action), 70))
	if withRationale && d.By == serverapi.DecisionByAutoReviewer && d.Status != serverapi.DecisionApproved && d.Rationale != "" {
		label += "\n      " + dimStyle.Render(sanitizeLabel(d.Rationale))
	}
	return label
}

// reviewingWord is the activity line while reviews run, as Codex's footer reads.
func reviewingWord(n int) string {
	if n == 1 {
		return "Reviewing approval request"
	}
	return "Reviewing " + strconv.Itoa(n) + " approval requests"
}
