package piko

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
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

	child.recordDecision(approval.WithToolCall(t.Context(), "call_1"), serverapi.ToolDecision{By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionReviewing})
	if len(got) != 1 || got[0].Type != "subagent_decision" || got[0].ID != "task-1" || got[0].Decision == nil || got[0].Decision.CallId != "call_1" {
		t.Fatalf("the review reaches the main session's stream as the task's: %+v", got)
	}

	var own []serverapi.ToolDecision
	sink := func(d serverapi.ToolDecision) { own = append(own, d) }
	child.decisionSink.Store(&sink)
	child.recordDecision(approval.WithToolCall(t.Context(), "call_2"), serverapi.ToolDecision{By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionApproved})
	if len(own) != 1 || len(got) != 1 {
		t.Errorf("a turn the task streams itself carries its verdict once, on its own stream: own %+v, main %+v", own, got)
	}
}

func TestACutShortReviewIsNotRecorded(t *testing.T) {
	agent := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
	agent.recordDecision(approval.WithToolCall(t.Context(), "call_1"), serverapi.ToolDecision{By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionAborted})
	if got := agent.decisions.snapshot(); len(got) != 0 {
		t.Errorf("nothing was decided, so nothing is kept: %+v", got)
	}
}

func TestADecisionNamesWhoAnswered(t *testing.T) {
	agent := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
	agent.username = "owner"
	agent.recordDecision(approval.WithToolCall(t.Context(), "call_1"), approval.PersonDecision("go test ./...", approval.Answer{Allowed: true}, false))
	agent.recordDecision(approval.WithToolCall(t.Context(), "call_2"), approval.PersonDecision("go test ./...", approval.Answer{Allowed: true, AnsweredBy: "ana"}, false))
	got := agent.decisions.snapshot()
	if got["call_1"].Username != "owner" {
		t.Errorf("an answer from the session's own machine names its owner, got %q", got["call_1"].Username)
	}
	if got["call_2"].Username != "ana" {
		t.Errorf("a remote answer names who gave it, got %q", got["call_2"].Username)
	}
}

// The call already holds its input, so the decision kept for it doesn't hold a long command again.
func TestADecisionClipsALongCommand(t *testing.T) {
	agent := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	agent.recordDecision(approval.WithToolCall(t.Context(), "call_1"), approval.PersonDecision(strings.Repeat("x", 2*approval.MaxActionRunes), approval.Answer{Allowed: true}, false))
	if got := agent.decisions.snapshot()["call_1"].Action; len(got) != approval.MaxActionRunes || !strings.HasSuffix(got, "x...") {
		t.Errorf("the decision holds %d characters of the command, want it clipped to %d", len(got), approval.MaxActionRunes)
	}
}

func TestAnAutomaticDenialIsNobodysDecision(t *testing.T) {
	t.Run("the session's", func(t *testing.T) {
		agent := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
		agent.username = "owner"
		agent.applyConfirmAnswer(approval.WithToolCall(t.Context(), "call_1"), "rm -rf build", permissions.ShellConfirmReason, approval.Answer{Unattended: true})
		if got := agent.decisions.snapshot(); len(got) != 0 {
			t.Errorf("an automatic denial was recorded as a decision: %+v", got)
		}
	})
	t.Run("a subagent's", func(t *testing.T) {
		parent := &Agent{}
		parent.uiSend = func(msg any) bool {
			msg.(confirmRequestMsg).Result <- approval.Answer{Unattended: true}
			return true
		}
		child := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
		child.username = "owner"
		confirm := parent.subagentConfirmFunc(t.Context(), SubagentRequest{ID: "task-1"}, child)
		if r := confirm(approval.WithToolCall(t.Context(), "call_1"), "Bash", "rm -rf build", permissions.ShellConfirmReason); r.Allowed || !r.Unattended {
			t.Errorf("confirm = %+v, want denied as unattended", r)
		}
		if got := child.decisions.snapshot(); len(got) != 0 {
			t.Errorf("an automatic denial was recorded as a decision: %+v", got)
		}
	})
}

var promptAskers = []string{"the main turn", "a subagent", "a call no turn streams"}

// A prompt the daemon takes down as it stops is cut short, not declined: its own answer is no one's decision, and it
// names the stop though the asker, here never stopped, can't.
func TestTheDaemonsShutdownAnswerIsNoPersonsDecision(t *testing.T) {
	for _, asker := range promptAskers {
		t.Run(asker, func(t *testing.T) {
			ls := decisionTestSession(t)
			p := askTheDaemon(t, ls, asker, t.Context())

			ls.cancelTurn(errDaemonStopped)

			if r := <-p.answer; r.Allowed || !r.Withdrawn || r.Stopped != string(errDaemonStopped) {
				t.Errorf("the prompt's answer = %+v, want the daemon's, naming its stop", r)
			}
			want := []serverapi.ToolDecision{{CallId: "call_1", By: serverapi.DecisionByUser, Status: serverapi.DecisionAborted, Action: "rm -rf build"}}
			if !reflect.DeepEqual(*p.streamed, want) {
				t.Errorf("streamed %+v, want the prompt cut short", *p.streamed)
			}
			if kept, ok := p.agent.decisions.snapshot()["call_1"]; ok {
				t.Errorf("the session kept %+v for a prompt nobody answered", kept)
			}
		})
	}
}

// A person's no that the daemon took before its stop stays theirs.
func TestAPersonsAnswerBeforeTheStopStaysTheirs(t *testing.T) {
	for _, asker := range promptAskers {
		t.Run(asker, func(t *testing.T) {
			ls := decisionTestSession(t)
			turn, stop := context.WithCancelCause(t.Context())
			ls.mu.Lock()
			ls.turnCancel = stop
			ls.mu.Unlock()
			p := askTheDaemon(t, ls, asker, turn)

			if _, err := ls.answerApproval(p.id, serverapi.ApprovalAnswer{DenyMessage: "not now"}); err != nil {
				t.Fatal(err)
			}
			ls.cancelTurn(errDaemonStopped)

			if r := <-p.answer; r.Allowed || r.Withdrawn || r.DenyMessage != "not now" {
				t.Errorf("the prompt's answer = %+v, want the person's no", r)
			}
			if kept := p.agent.decisions.snapshot()["call_1"]; kept.By != serverapi.DecisionByUser || kept.Status != serverapi.DecisionDenied {
				t.Errorf("the session kept %+v, want the person's denial", kept)
			}
			if slices.ContainsFunc(*p.streamed, func(d serverapi.ToolDecision) bool { return d.Status == serverapi.DecisionAborted }) {
				t.Errorf("streamed %+v, which calls the answered prompt cut short", *p.streamed)
			}
		})
	}
}

// A prompt names the call it asks about, which is where a window shows it.
func TestAPromptNamesItsCall(t *testing.T) {
	for _, asker := range []string{"the main turn", "a subagent"} {
		t.Run(asker, func(t *testing.T) {
			if p := askTheDaemon(t, decisionTestSession(t), asker, t.Context()); p.callID != "call_1" {
				t.Errorf("the prompt names the call %q, want call_1", p.callID)
			}
		})
	}
}

func decisionTestSession(t *testing.T) *liveSession {
	t.Helper()
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	return ls
}

// shownPrompt is a prompt the daemon shows: its approval and the call it names, the asking agent and the decisions it streams, and the answer the prompt gets.
type shownPrompt struct {
	id       string
	callID   string
	agent    *Agent
	streamed *[]serverapi.ToolDecision
	answer   chan approval.Answer
}

// askTheDaemon asks ls's daemon whether to run rm -rf build, as a call in turn does, and returns once the prompt shows.
func askTheDaemon(t *testing.T, ls *liveSession, asker string, turn context.Context) shownPrompt {
	t.Helper()
	p := shownPrompt{agent: ls.agent, streamed: &[]serverapi.ToolDecision{}, answer: make(chan approval.Answer, 1)}
	events := make(chan any, 1)
	confirm := turnConfirmFunc(turn, events, ls.agent.applyConfirmAnswer)
	switch asker {
	case "a subagent":
		p.agent = ls.agent.newChildAgent(ls.agent, childSpec{taskId: "task-1", description: "Check the build", model: "o:p/m", workspace: ls.agent.workspace, mode: ls.agent.engine.Mode(), ceiling: childModeCeiling(agentdef.Def{})})
		confirm = ls.agent.subagentConfirmFunc(turn, SubagentRequest{ID: "task-1", Description: "Check the build"}, p.agent)
	case "a call no turn streams":
		confirm = ls.agent.confirm
	default:
		// The turn's pump: its prompts reach the daemon through its events, where a subagent's go on their own.
		go func() { ls.handleTurnMessage(<-events, "") }()
	}
	sink := func(d serverapi.ToolDecision) {
		d.At = time.Time{}
		*p.streamed = append(*p.streamed, d)
	}
	p.agent.decisionSink.Store(&sink)
	feed, _, unwatch := ls.watch(0, false)
	defer unwatch()
	go func() {
		p.answer <- confirm(approval.WithToolCall(turn, "call_1"), "Bash", "rm -rf build", permissions.ShellConfirmReason)
	}()
	for ev := range feed {
		if ev.Type == serverapi.EventApprovalRequest {
			p.id, p.callID = ev.Approval.Id, ev.Approval.CallId
			return p
		}
	}
	t.Fatal("the session closed before the prompt showed")
	return p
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
			if _, err := ask(approval.WithToolCall(t.Context(), "call_1"), []serverapi.AskQuestion{{Question: "Which auth method?"}, {Question: "Which regions?"}}); err != nil {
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
