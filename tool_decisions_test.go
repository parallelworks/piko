package code

import (
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// A delegated task's turn has no stream, so its reviews reach the windows through the main session.
func TestDelegatedTaskDecisionsTravelThroughTheMainSession(t *testing.T) {
	root := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
	var got []AgentStreamEvent
	root.subagentEmit = func(ev AgentStreamEvent) bool {
		got = append(got, ev)
		return true
	}
	child := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
	child.parentRoot, child.taskId = root, "task-1"

	child.recordDecision(withToolCall(t.Context(), "call_1"), serverapi.ToolDecision{By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionReviewing})
	if len(got) != 1 || got[0].Type != "subagent_decision" || got[0].ID != "task-1" || got[0].Decision == nil || got[0].Decision.CallId != "call_1" {
		t.Fatalf("the review reaches the main session's stream as the task's: %+v", got)
	}

	var own []serverapi.ToolDecision
	sink := func(d serverapi.ToolDecision) { own = append(own, d) }
	child.decisionSink.Store(&sink)
	child.recordDecision(withToolCall(t.Context(), "call_2"), serverapi.ToolDecision{By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionApproved})
	if len(own) != 1 || len(got) != 1 {
		t.Errorf("a turn the task streams itself carries its verdict once, on its own stream: own %+v, main %+v", own, got)
	}
}

func TestACutShortReviewIsNotRecorded(t *testing.T) {
	agent := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
	agent.recordDecision(withToolCall(t.Context(), "call_1"), serverapi.ToolDecision{By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionAborted})
	if got := agent.decisions.snapshot(); len(got) != 0 {
		t.Errorf("nothing was decided, so nothing is kept: %+v", got)
	}
}
