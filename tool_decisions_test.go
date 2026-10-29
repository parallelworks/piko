package code

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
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

func TestADecisionNamesWhoAnswered(t *testing.T) {
	agent := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
	agent.username = "owner"
	agent.recordDecision(withToolCall(t.Context(), "call_1"), personDecision("go test ./...", ConfirmResult{Allowed: true}, false))
	agent.recordDecision(withToolCall(t.Context(), "call_2"), personDecision("go test ./...", ConfirmResult{Allowed: true, AnsweredBy: "ana"}, false))
	got := agent.decisions.snapshot()
	if got["call_1"].Username != "owner" {
		t.Errorf("an answer from the session's own machine names its owner, got %q", got["call_1"].Username)
	}
	if got["call_2"].Username != "ana" {
		t.Errorf("a remote answer names who gave it, got %q", got["call_2"].Username)
	}
}

func TestAnAutomaticDenialIsNobodysDecision(t *testing.T) {
	t.Run("the session's", func(t *testing.T) {
		agent := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
		agent.username = "owner"
		agent.applyConfirmAnswer(withToolCall(t.Context(), "call_1"), "rm -rf build", permissions.ShellConfirmReason, ConfirmResult{Unattended: true})
		if got := agent.decisions.snapshot(); len(got) != 0 {
			t.Errorf("an automatic denial was recorded as a decision: %+v", got)
		}
	})
	t.Run("a subagent's", func(t *testing.T) {
		parent := &Agent{}
		parent.uiSend = func(msg any) bool {
			msg.(confirmRequestMsg).Result <- ConfirmResult{Unattended: true}
			return true
		}
		child := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
		child.username = "owner"
		confirm := parent.subagentConfirmFunc(t.Context(), SubagentRequest{ID: "task-1"}, child)
		if r := confirm(withToolCall(t.Context(), "call_1"), "Bash", "rm -rf build", permissions.ShellConfirmReason); r.Allowed || !r.Unattended {
			t.Errorf("confirm = %+v, want denied as unattended", r)
		}
		if got := child.decisions.snapshot(); len(got) != 0 {
			t.Errorf("an automatic denial was recorded as a decision: %+v", got)
		}
	})
}

func TestHistoryToolCallsCarryTheirId(t *testing.T) {
	msgs := []parallelworks.ChatMessage{{
		Role:      "assistant",
		ToolCalls: []parallelworks.ToolCall{{ID: new("call_1"), Function: parallelworks.FunctionCall{Name: "Bash", Arguments: `{}`}}},
	}}
	items := messagesToHistory(msgs, nil)
	if len(items) != 1 || items[0].CallId != "call_1" {
		t.Errorf("a tool_call names its call, got %+v", items)
	}
}

func TestAnAnswerIsKeptOnItsCall(t *testing.T) {
	answers := []serverapi.AskQuestionAnswer{{Question: "Which auth method?", Picked: []string{"OAuth"}}, {Question: "Which regions?", Text: "apac"}}
	for _, tc := range []struct {
		name   string
		answer AskAnswer
		want   *serverapi.ToolDecision
	}{
		{"answered from the browser", AskAnswer{Answers: answers, AnsweredBy: "ana"},
			&serverapi.ToolDecision{CallId: "call_1", By: serverapi.DecisionByUser, Username: "ana", Status: serverapi.DecisionApproved, Answers: answers}},
		{"chat", AskAnswer{Answers: answers, Chat: true},
			&serverapi.ToolDecision{CallId: "call_1", By: serverapi.DecisionByUser, Username: "owner", Status: serverapi.DecisionDenied, Answers: answers}},
		{"dismissed", AskAnswer{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir()})
			agent.username = "owner"
			ask := agent.recordingAskUser(func(context.Context, []serverapi.AskQuestion) (AskAnswer, error) { return tc.answer, nil })
			if _, err := ask(withToolCall(t.Context(), "call_1"), []serverapi.AskQuestion{{Question: "Which auth method?"}, {Question: "Which regions?"}}); err != nil {
				t.Fatal(err)
			}
			got, ok := agent.decisions.snapshot()["call_1"]
			got.At = time.Time{}
			if tc.want == nil && ok || tc.want != nil && !reflect.DeepEqual(got, *tc.want) {
				t.Errorf("decision = %+v (kept %v), want %+v", got, ok, tc.want)
			}
		})
	}
}
