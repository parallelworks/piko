package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestReviewerDecisionsShowInTheTranscript(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "auto"}})
	m = sizedFS(t, m, 80, 24)
	s := m.cur()
	s.events = make(chan any, 1)

	next, _ := m.Update(agentDecisionMsg{Session: s.id, Decision: serverapi.ToolDecision{CallId: "c1", By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionReviewing, Action: "git push"}})
	m = next.(FSModel)
	if !strings.Contains(ansi.Strip(m.activityView()), "Reviewing approval request") {
		t.Errorf("a running review shows on the activity line: %q", ansi.Strip(m.activityView()))
	}
	next, _ = m.Update(agentDecisionMsg{Session: s.id, Decision: serverapi.ToolDecision{CallId: "c1", By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionApproved, Action: "git push"}})
	m = next.(FSModel)
	if strings.Contains(ansi.Strip(m.activityView()), "Reviewing") {
		t.Error("a finished review leaves the activity line")
	}
	if got := ansi.Strip(itemTexts(m, m.cur())); !strings.Contains(got, "✓ Auto-reviewer approved") || !strings.Contains(got, "⎿ git push") {
		t.Errorf("the transcript says the reviewer approved the command:\n%s", got)
	}
}

func TestRebuiltTranscriptSaysWhoDecided(t *testing.T) {
	items := buildTranscriptItems([]HistoryItem{
		{Kind: "user", Text: "deploy"},
		{Kind: "tool_call", ToolName: "Bash", ToolArgs: `{"command":"git push"}`, Decision: &serverapi.ToolDecision{By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionDenied, Action: "git push", Rationale: "Pushes to main."}},
		{Kind: "tool_result", Text: "rejected"},
		{Kind: "tool_call", ToolName: "Bash", ToolArgs: `{"command":"rm -rf build"}`, Decision: &serverapi.ToolDecision{By: serverapi.DecisionByUser, Username: "erin", Status: serverapi.DecisionApproved, Action: "rm -rf build"}},
		{Kind: "tool_result", Text: ""},
	}, "me:test/model", "erin", 80, "", nil)
	var labels []string
	for _, it := range items {
		if n, ok := it.(*noticeItem); ok {
			labels = append(labels, ansi.Strip(n.text))
		}
	}
	got := strings.Join(labels, "\n")
	for _, want := range []string{"✗ Auto-reviewer denied", "Pushes to main.", "✓ erin approved", "⎿ rm -rf build"} {
		if !strings.Contains(got, want) {
			t.Errorf("rebuilt transcript missing %q:\n%s", want, got)
		}
	}
}

func TestAReviewTheTurnCutShortLeavesTheActivityLine(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "auto"}})
	m = sizedFS(t, m, 80, 24)
	s := m.cur()
	s.events = make(chan any, 1)
	next, _ := m.Update(agentDecisionMsg{Session: s.id, Decision: serverapi.ToolDecision{CallId: "c1", By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionReviewing, Action: "git push"}})
	m = next.(FSModel)
	next, _ = m.Update(agentErrorMsg{Session: s.id, Err: context.Canceled, Interrupted: true})
	m = next.(FSModel)
	if n := len(m.cur().reviewing); n != 0 {
		t.Errorf("an interrupted review sends no verdict, yet %d reviews still show as running", n)
	}
}

func TestAReseedDrawsEachVerdictOnce(t *testing.T) {
	approved := serverapi.ToolDecision{CallId: "c1", By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionApproved, Action: "git push"}
	agent := &stubAgent{mode: "auto", convHistory: []HistoryItem{
		{Kind: "user", Text: "push it"},
		{Kind: "tool_call", ToolName: "Bash", ToolArgs: `{"command":"git push"}`, Decision: &approved},
		{Kind: "tool_result", Text: ""},
	}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)
	s := m.cur()
	s.events = make(chan any, 1)
	next, _ := m.Update(agentDecisionMsg{Session: s.id, Decision: approved})
	m = next.(FSModel)
	next, _ = m.Update(confirmDecisionMsg{approved: true, command: "rm -rf build"})
	m = next.(FSModel)
	s = m.cur()
	s.endTurn()
	m.reseedFromHistory(s)
	got := itemTexts(m, s)
	if n := strings.Count(got, "Auto-reviewer approved"); n != 1 {
		t.Errorf("the history records the verdict, so a reseed draws it once, not %d times:\n%s", n, got)
	}
	if strings.Contains(got, "rm -rf build") {
		t.Errorf("a person's answer to the main session's prompt comes back from its history, not as a leftover line:\n%s", got)
	}
}

func TestDelegatedTaskReviewsShowLive(t *testing.T) {
	m, _ := viewedChildFS(t)
	m.applySubagentAction("task-1", "Bash")
	block := m.subBlocks["task-1"]
	blockText := func() string {
		var lines []string
		for _, collapsed := range []bool{true, false} {
			block.collapsed = collapsed
			lines = append(lines, block.render(80)...)
		}
		return ansi.Strip(strings.Join(lines, "\n"))
	}
	review := serverapi.ToolDecision{CallId: "c1", By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionReviewing, Action: "git push"}
	u, _ := m.Update(SubagentEventMsg{Type: "subagent_decision", ID: "task-1", Decision: &review})
	m = u.(FSModel)
	if !strings.Contains(ansi.Strip(m.activityView()), "Reviewing approval request") {
		t.Errorf("the viewed task's activity line shows its review: %q", ansi.Strip(m.activityView()))
	}
	if got := blockText(); strings.Count(got, "Reviewing approval request") != 2 {
		t.Errorf("the task's block in the main transcript names the review, collapsed and open:\n%s", got)
	}
	if row := ansi.Strip(agentRow(m.cur(), true, " ", m.runningDot())); !strings.Contains(row, "Reviewing approval request") {
		t.Errorf("the task's switcher row names the review: %q", row)
	}

	verdict := review
	verdict.Status = serverapi.DecisionApproved
	u, _ = m.Update(SubagentEventMsg{Type: "subagent_decision", ID: "task-1", Decision: &verdict})
	m = u.(FSModel)
	if strings.Contains(ansi.Strip(m.activityView()), "Reviewing") {
		t.Error("a verdict ends the task's review")
	}
	if got := blockText(); strings.Contains(got, "Reviewing") || !strings.Contains(got, "Bash") {
		t.Errorf("an approved call runs under its own name, not the finished review:\n%s", got)
	}
	if row := ansi.Strip(agentRow(m.cur(), true, " ", m.runningDot())); strings.Contains(row, "Reviewing") {
		t.Errorf("a verdict ends the switcher row's review: %q", row)
	}
	if got := ansi.Strip(itemTexts(m, m.cur())); !strings.Contains(got, "✓ Auto-reviewer approved") {
		t.Errorf("the task's transcript shows the verdict:\n%s", got)
	}
}

func TestARootInterruptEndsATasksReview(t *testing.T) {
	m, _ := viewedChildFS(t)
	review := serverapi.ToolDecision{CallId: "c1", By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionReviewing, Action: "git push"}
	u, _ := m.Update(SubagentEventMsg{Type: "subagent_decision", ID: "task-1", Decision: &review})
	m = u.(FSModel)
	m.markSubagentsInterrupted(false)
	if n := len(m.cur().reviewing); n != 0 {
		t.Errorf("an interrupted task sends no verdict, yet %d reviews still show as running", n)
	}
	if n := m.subBlocks["task-1"].reviewing; n != 0 {
		t.Errorf("an interrupted task's block still shows %d reviews", n)
	}
}

func TestReviewsEndWhenCutShortOrAnsweredFirst(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "auto"}})
	m = sizedFS(t, m, 80, 24)
	s := m.cur()
	review := func(call, status string) {
		m.applyDecision(s, serverapi.ToolDecision{CallId: call, By: serverapi.DecisionByAutoReviewer, Status: status, Action: "git push"})
	}

	review("c1", serverapi.DecisionReviewing)
	review("c1", serverapi.DecisionAborted)
	if len(s.reviewing) != 0 {
		t.Error("a review the turn cut short stops running")
	}
	if got := ansi.Strip(itemTexts(m, s)); strings.Contains(got, "Auto-review") {
		t.Errorf("a cut-short review draws no verdict:\n%s", got)
	}

	review("c2", serverapi.DecisionApproved)
	review("c2", serverapi.DecisionReviewing)
	if len(s.reviewing) != 0 {
		t.Error("a review's start arriving after its verdict doesn't start it again")
	}
}
