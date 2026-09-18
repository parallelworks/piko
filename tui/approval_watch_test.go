package tui

import (
	"slices"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// approvalFS builds a window with no live turn, which is what a fresh attach
// looks like: a replayed approval lands before any turn event can set root.events.
func approvalFS(t *testing.T) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "plan"}})
	return sizedFS(t, m, 80, 24)
}

// awaitApprovalResolved returns the resolution the watch a prompt armed reports.
// Run concurrently, not in order: a prompt can pair the watch with a command that
// tails an event channel and blocks.
func awaitApprovalResolved(t *testing.T, cmd tea.Cmd) approvalResolvedMsg {
	t.Helper()
	if cmd == nil {
		t.Fatal("the prompt armed no command, so nothing watches for a peer's answer")
	}
	// Run once, then fan out: calling cmd a second time to classify it would run
	// a lone watch here and block on it.
	msg := cmd()
	armed := []tea.Cmd{func() tea.Msg { return msg }}
	if batch, ok := msg.(tea.BatchMsg); ok {
		armed = batch
	}
	found := make(chan approvalResolvedMsg, len(armed))
	for _, c := range armed {
		go func() {
			if resolved, ok := c().(approvalResolvedMsg); ok {
				found <- resolved
			}
		}()
	}
	select {
	case resolved := <-found:
		return resolved
	case <-time.After(10 * time.Second):
		t.Fatal("the prompt armed no resolution watch")
		return approvalResolvedMsg{}
	}
}

// Attaching to a session parked on an approval must not answer it. The daemon
// replays only pending requests and reports resolution itself, so a window with
// no turn yet has nothing to fail closed about.
func TestReplayedApprovalIsNotAnsweredOnAttach(t *testing.T) {
	t.Run("plan", func(t *testing.T) {
		ch := make(chan PlanDecision, 1)
		model, _ := approvalFS(t).Update(PlanRequestMsg{Plan: "# Plan", Path: "/plans/p.md", Response: ch, Done: make(chan struct{})})
		if got := model.(FSModel).state; got != statePlanApprove {
			t.Errorf("state = %v, want the plan prompt to open", got)
		}
		select {
		case d := <-ch:
			t.Fatalf("the plan was answered on attach: %+v", d)
		default:
		}
	})

	t.Run("ask", func(t *testing.T) {
		ch := make(chan AskAnswer, 1)
		model, _ := approvalFS(t).Update(AskUserRequestMsg{Question: "which?", Response: ch, Done: make(chan struct{})})
		if got := model.(FSModel).state; got != stateAskUser {
			t.Errorf("state = %v, want the question to open", got)
		}
		select {
		case a := <-ch:
			t.Fatalf("the question was answered on attach: %+v", a)
		default:
		}
	})

	// A root confirm names neither an agent nor a session, so nothing about it
	// identifies a turn to check for liveness.
	t.Run("root confirm", func(t *testing.T) {
		ch := make(chan ConfirmResult, 1)
		model, _ := approvalFS(t).Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Result: ch, Done: make(chan struct{})})
		if got := model.(FSModel).state; got != stateConfirm {
			t.Errorf("state = %v, want the permission dialog to open", got)
		}
		select {
		case r := <-ch:
			t.Fatalf("the permission prompt was answered on attach: %+v", r)
		default:
		}
	})
}

// The first answer wins across attached clients, so a window that did not answer
// must close its prompt rather than collect a selection nobody reads.
func TestPromptClosesWhenAnotherWindowAnswers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		open  func(done chan struct{}) tea.Msg
		state agentState
	}{
		{
			name: "plan",
			open: func(done chan struct{}) tea.Msg {
				return PlanRequestMsg{Plan: "# Plan", Response: make(chan PlanDecision, 1), Done: done}
			},
			state: statePlanApprove,
		},
		{
			name: "ask",
			open: func(done chan struct{}) tea.Msg {
				return AskUserRequestMsg{Question: "which?", Response: make(chan AskAnswer, 1), Done: done}
			},
			state: stateAskUser,
		},
		{
			name: "confirm",
			open: func(done chan struct{}) tea.Msg {
				return ConfirmRequestMsg{Command: "rm -rf build", Result: make(chan ConfirmResult, 1), Done: done}
			},
			state: stateConfirm,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan struct{})
			model, cmd := approvalFS(t).Update(tc.open(done))
			if got := model.(FSModel).state; got != tc.state {
				t.Fatalf("state = %v, want %v", got, tc.state)
			}
			close(done)
			resolved := awaitApprovalResolved(t, cmd)

			model, _ = model.(FSModel).Update(resolved)
			m := model.(FSModel)
			if m.state == tc.state {
				t.Errorf("state = %v, want the prompt dismissed", m.state)
			}
			if m.confirm.ch != nil || m.askResponseCh != nil || m.plan.response != nil {
				t.Error("a resolved prompt left its answer channel behind")
			}
		})
	}
}

// A prompt resolved while it waited behind a dialog must not open when the
// footer frees up: it would be a pane on a channel nobody reads.
func TestQueuedPromptResolvedElsewhereNeverOpens(t *testing.T) {
	m := approvalFS(t)
	dialog := make(chan ConfirmResult, 1)
	model, _ := m.Update(ConfirmRequestMsg{Command: "make deploy", Result: dialog, Done: make(chan struct{})})
	m = model.(FSModel)
	if m.state != stateConfirm {
		t.Fatalf("state = %v, want the dialog to own the footer", m.state)
	}

	done := make(chan struct{})
	planned := make(chan PlanDecision, 1)
	model, _ = m.Update(PlanRequestMsg{Plan: "# Plan", Response: planned, Done: done})
	if m = model.(FSModel); m.pendingPlan == nil {
		t.Fatal("the plan was dropped instead of queued behind the dialog")
	}
	close(done)

	m.confirmPicker.cursor = 0
	m.confirm.shownAt = time.Now().Add(-time.Second)
	model, _ = m.confirmSelection()
	if m = model.(FSModel); m.state == statePlanApprove {
		t.Error("the resolved plan opened its pane once the dialog closed")
	}
}

// Denying with feedback leaves the request unanswered until the note is typed,
// so a peer answering in that window still has to close this prompt — otherwise
// the feedback lands in a channel whose reader is gone.
func TestDenyFeedbackPromptClosesWhenAnotherWindowAnswers(t *testing.T) {
	done := make(chan struct{})
	model, cmd := approvalFS(t).Update(ConfirmRequestMsg{Command: "rm -rf build", Result: make(chan ConfirmResult, 1), Done: done})
	m := model.(FSModel)
	m.confirmPicker.cursor = slices.Index(m.confirmRows(), confirmFeedback)
	model, _ = m.confirmSelection()
	if m = model.(FSModel); m.state != stateAskUser || !m.askFeedback {
		t.Fatalf("state = %v (feedback %v), want the feedback prompt", m.state, m.askFeedback)
	}

	close(done)
	model, _ = m.Update(awaitApprovalResolved(t, cmd))
	if m = model.(FSModel); m.state == stateAskUser {
		t.Error("the feedback prompt stayed open after another window answered")
	}
}
