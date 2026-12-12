package code

import (
	"context"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

// Two goroutines reaching deliver for one turn, which the pump and a submit
// flushing parked events both do: a send must not race the terminal close.
func TestTurnChannelSurvivesConcurrentDelivery(t *testing.T) {
	p := &eventPump{turns: map[string]*boundTurn{}}
	turn := newBoundTurn(make(chan any, 4), "")
	p.turns["turn-1"] = turn

	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for range turn.ch {
		}
	}()

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			p.deliver("turn-1", turn, serverapi.StreamEvent{Type: "delta", TurnId: "turn-1"})
		})
	}
	wg.Go(func() {
		p.deliver("turn-1", turn, serverapi.StreamEvent{Type: "done", TurnId: "turn-1"})
	})
	wg.Wait()
	<-drained
}

// stop closes turns a submit may still be flushing into.
func TestStopRacesASendIntoATurn(t *testing.T) {
	p := &eventPump{turns: map[string]*boundTurn{}, donech: make(chan struct{}), cancel: func() {}}
	close(p.donech)
	turn := newBoundTurn(make(chan any, 4), "")
	p.turns["turn-1"] = turn

	go func() {
		for range turn.ch {
		}
	}()

	var wg sync.WaitGroup
	wg.Go(func() {
		for range 8 {
			turn.send(serverapi.StreamEvent{Type: "delta"})
		}
	})
	wg.Go(p.stop)
	wg.Wait()
}

// A TUI that quit mid-turn no longer reads the turn's channel when the runner closes.
func TestStopReturnsWhileTheRunLoopSendsToAnUnreadTurn(t *testing.T) {
	p := &eventPump{turns: map[string]*boundTurn{}, donech: make(chan struct{}), cancel: func() {}}
	turn := newBoundTurn(make(chan any), "")
	p.turns["turn-1"] = turn
	go func() {
		defer close(p.donech)
		p.deliver("turn-1", turn, serverapi.StreamEvent{Type: "delta", TurnId: "turn-1"})
	}()
	p.stop()
}

// An exit can stop a queued message just before the runner closes, and the withdraw must not crash then.
func TestWithdrawingAStoppedMessageAfterCloseDoesNotPanic(t *testing.T) {
	srv, _ := stopOnRequest(t, "Once upon")
	rig := newClientTestRigWithModel(t, srv.URL)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	ls := rig.server.get(id)

	runner.RunTurnStreaming(t.Context(), "write a story", nil)
	runner.RunTurnStreaming(t.Context(), "write a poem", nil)
	ls.mu.Lock()
	if len(ls.queued) != 1 {
		ls.mu.Unlock()
		t.Fatalf("%d messages queued behind the running turn, want 1", len(ls.queued))
	}
	turnId := ls.queued[0].turnId
	ls.mu.Unlock()

	runner.Close()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	runner.relayInterrupt(stopped, id, "", turnId, true)

	ls.mu.Lock()
	waiting := len(ls.queued)
	ls.mu.Unlock()
	if waiting != 0 {
		t.Fatalf("%d messages still queued after the stop", waiting)
	}
}

// With a stopped turn and its resend both held, a confirm goes on the turn that asked.
func TestAConfirmGoesOnTheTurnThatAsked(t *testing.T) {
	p, _ := newTestPump(t)
	stopped, resent := make(chan any, 1), make(chan any, 1)
	p.turns["tn-stopped"] = newBoundTurn(stopped, "")
	p.turns["tn-resent"] = newBoundTurn(resent, "")

	p.dispatch(serverapi.StreamEvent{Seq: 1, Type: serverapi.EventApprovalRequest, TurnId: "tn-resent", Approval: &serverapi.ApprovalRequest{Id: "ap-1", Kind: serverapi.ApprovalKindConfirm, Command: "git push"}})

	if len(stopped) != 0 || len(resent) != 1 {
		t.Fatalf("the confirm went on the stopped turn (%d) and the resent one (%d), want only the resent", len(stopped), len(resent))
	}
}

// Only a history that ends in a thought was read while the turn streamed it, so only then does the window continue it.
func TestAdoptedTurnSaysItsHistoryEndsMidThought(t *testing.T) {
	for _, last := range []string{"thinking", "assistant", "tool_result"} {
		p, runner := newTestPump(t)
		p.opened = make(chan struct{})
		p.start(&serverapi.SessionDetail{TurnId: "turn", History: []serverapi.HistoryItem{{Kind: "user"}, {Kind: last}}})
		if started := awaitUI[tui.TurnStartedMsg](t, runner); started.Thinking != (last == "thinking") {
			t.Errorf("history ending in %s: Thinking = %v", last, started.Thinking)
		}
	}
}

func newTestPump(t *testing.T) (*eventPump, *ClientRunner) {
	t.Helper()
	r := &ClientRunner{ctx: t.Context(), ui: make(chan any, 16)}
	return &eventPump{runner: r, turns: map[string]*boundTurn{}, approvals: map[string]*clientApproval{}}, r
}

// An idle session gets a child's report or message through a turn the daemon starts, the delivery its first event.
func TestAutoWakeDeliveryReachesTheTUI(t *testing.T) {
	const message = "Halfway through.\nThe config loader has no tests."
	tests := []struct {
		name   string
		notice string
	}{
		{name: "report", notice: "[Background subagent task-1 (audit) completed after 2m59s]\n" + message + "\n(pass task-1 as task_id for follow-up work in the same context)"},
		{name: "message", notice: "[Message from subagent task-1 (audit) — it is still working]\n" + message + "\n(pass task-1 as task_id to send it direction)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, r := newTestPump(t)
			p.dispatch(serverapi.StreamEvent{Seq: 1, TurnId: "wake", Type: "subagent_delivered", Id: "task-1", Notice: tt.notice})
			p.dispatch(serverapi.StreamEvent{Seq: 2, TurnId: "wake", Type: "chunk", Content: "Noted."})
			p.dispatch(serverapi.StreamEvent{Seq: 3, TurnId: "wake", Type: "done"})

			var started tui.TurnStartedMsg
			select {
			case msg := <-r.UIEvents():
				var ok bool
				if started, ok = msg.(tui.TurnStartedMsg); !ok || started.Session != tui.RootSessionID {
					t.Fatalf("the wake turn reached the UI as %#v", msg)
				}
			default:
				t.Fatal("the wake turn never reached the UI")
			}
			var types []string
			var d tui.AgentEvent
			for evt := range started.Events {
				ev := evt.(tui.AgentEvent)
				if d == nil {
					d = ev
				}
				types = append(types, ev.GetType())
			}
			if want := []string{"subagent_delivered", "chunk", "done"}; !slices.Equal(types, want) {
				t.Fatalf("the wake turn streamed %v, want %v", types, want)
			}
			if d.GetID() != "task-1" || d.GetNotice() != tt.notice {
				t.Errorf("delivery = id %q notice %q", d.GetID(), d.GetNotice())
			}
		})
	}
}

// This window reloads a child from its history, so another client's turn on that child must not become a root turn.
func TestChildTurnFromAnotherClientIsNotAdopted(t *testing.T) {
	p, r := newTestPump(t)
	for i, typ := range []string{"chunk", "reasoning", "notice", "tool_start", "tool_end", "done"} {
		p.dispatch(serverapi.StreamEvent{Seq: int64(i + 1), TurnId: "child-turn", Id: "task-1", Type: typ, Content: "x"})
	}
	select {
	case msg := <-r.UIEvents():
		t.Fatalf("a child's own stream reached the UI as %#v", msg)
	default:
	}
}

// Another window's dismissal reaches the TUI with the subagent it names, outside any turn.
func TestSubagentDismissalReachesTheTUI(t *testing.T) {
	p, r := newTestPump(t)
	p.dispatch(serverapi.StreamEvent{Seq: 1, Type: serverapi.EventSubagentDismissed, Id: "task-1"})
	select {
	case msg := <-r.UIEvents():
		if got, ok := msg.(tui.SubagentEventMsg); !ok || got.Type != serverapi.EventSubagentDismissed || got.ID != "task-1" {
			t.Fatalf("the dismissal reached the UI as %#v", msg)
		}
	default:
		t.Fatal("the dismissal never reached the UI")
	}
}

// A turn's recorded notice streams with the turn and a session's warning apart from it; both drop the cached history.
func TestRecordedNoticesReachTheWindowWhereTheSessionFiledThem(t *testing.T) {
	p, r := newTestPump(t)
	r.mu.Lock()
	r.history = []serverapi.HistoryItem{{Kind: "user", Text: "stale"}}
	r.mu.Unlock()
	p.dispatch(serverapi.StreamEvent{Seq: 1, TurnId: "t1", Type: "chunk", Content: "Partial"})
	p.dispatch(serverapi.StreamEvent{Seq: 2, TurnId: "t1", Type: "notice", Content: "Retrying", Recorded: true})
	p.dispatch(serverapi.StreamEvent{Seq: 3, TurnId: "t1", Type: "done"})
	p.dispatch(serverapi.StreamEvent{Seq: 4, Type: "warning", Content: "hooks: bad matcher", Recorded: true})

	started, ok := (<-r.UIEvents()).(tui.TurnStartedMsg)
	if !ok {
		t.Fatal("the turn never reached the UI")
	}
	var streamed []string
	for evt := range started.Events {
		ev := evt.(tui.AgentEvent)
		streamed = append(streamed, ev.GetType())
		if ev.GetType() == "notice" && !ev.GetRecorded() {
			t.Error("the turn's notice lost its recorded mark, so the window would keep a copy of its own")
		}
	}
	if want := []string{"chunk", "notice", "done"}; !slices.Equal(streamed, want) {
		t.Errorf("the turn streamed %v, want %v", streamed, want)
	}
	if n := awaitUI[tui.SessionNoticeMsg](t, r); n.Text != "hooks: bad matcher" || !n.Warn {
		t.Errorf("the session's warning reached the window as %+v", n)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.history != nil {
		t.Error("the cached history still lacks the recorded lines")
	}
}

// A setting one window picks reaches every window as the session's line, and the history holds it.
func TestSettingChangeReachesEveryWindowAsTheSessionsNotice(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	author, peer := rig.runner(t, id), rig.runner(t, id)

	author.SetModel("o:p/next")
	for _, w := range []*ClientRunner{author, peer} {
		if n := awaitUI[tui.SessionNoticeMsg](t, w); n.Text != "Model: o:p/next" {
			t.Fatalf("notice = %q, want the session's line for the new model", n.Text)
		}
	}
	if hist := peer.ConversationHistory(); len(hist) == 0 || hist[len(hist)-1].Kind != "notice" || hist[len(hist)-1].Text != "Model: o:p/next" {
		t.Fatalf("the peer's history is %+v, want it to end with the session's notice", hist)
	}
}

// A turn waiting on a daemon that is tearing down ends within half a second of it exiting, however long the teardown ran.
func TestStoppedDaemonTurnEndsSoonAfterTheDaemonExits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var probes atomic.Int32
		r := &ClientRunner{
			ctx:  t.Context(),
			conn: newDaemonConn(func(context.Context) (net.Conn, error) { return nil, noDaemonSocket }),
			ui:   make(chan any, 16),
			// Four probes find it tearing down; a backoff doubling from 0.5s would wait until 7.5s for the fifth.
			daemonStopped: func(context.Context) bool { return probes.Add(1) > 4 },
		}
		p := newEventPump(r, "session", 1)
		defer p.stop()
		p.start(&serverapi.SessionDetail{TurnId: "turn"})
		started := (<-r.ui).(tui.TurnStartedMsg)

		synctest.Sleep(2500 * time.Millisecond)
		select {
		case ev := <-started.Events:
			if e, ok := ev.(tui.AgentEvent); !ok || e.GetType() != "error" || e.GetContent() != msgDaemonStopped {
				t.Fatalf("turn ended with %#v, want the stopped daemon's error", ev)
			}
		default:
			t.Fatalf("turn still open at 2.5s, after %d probe(s)", probes.Load())
		}
	})
}
