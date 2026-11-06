package code

import (
	"context"
	"runtime"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

func newUsageLimitTestSession(t *testing.T) *liveSession {
	t.Helper()
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	ls.mu.Lock()
	ls.turnActive = true
	ls.turnId = "root-turn"
	ls.mu.Unlock()
	return ls
}

func TestUsageLimitWaitSessionDetail(t *testing.T) {
	for _, terminal := range []string{"done", "error"} {
		t.Run(terminal, func(t *testing.T) {
			ls := newUsageLimitTestSession(t)
			detail, err := ls.server.sessionDetail(ls.id)
			if err != nil {
				t.Fatal(err)
			}
			if detail.WaitingForUsageLimit {
				t.Fatal("a new turn is waiting for a usage limit")
			}
			seq := detail.LastSeq
			steps := []struct {
				name    string
				event   serverapi.StreamEvent
				waiting bool
				turnId  string
			}{
				{name: "stale turn starts waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "old-turn", Content: "waiting"}, turnId: "root-turn"},
				{name: "child starts waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Id: "task-1", Content: "waiting"}, turnId: "root-turn"},
				{name: "root starts waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: "waiting"}, waiting: true, turnId: "root-turn"},
				{name: "unrelated root event", event: serverapi.StreamEvent{Type: "chunk", TurnId: "root-turn"}, waiting: true, turnId: "root-turn"},
				{name: "stale turn stops waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "old-turn"}, waiting: true, turnId: "root-turn"},
				{name: "unscoped event", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait}, waiting: true, turnId: "root-turn"},
				{name: "child stops waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Id: "task-1"}, waiting: true, turnId: "root-turn"},
				{name: "child finishes", event: serverapi.StreamEvent{Type: terminal, TurnId: "root-turn", Id: "task-1"}, waiting: true, turnId: "root-turn"},
				{name: "stale turn finishes", event: serverapi.StreamEvent{Type: terminal, TurnId: "old-turn"}, waiting: true, turnId: "root-turn"},
				{name: "root stops waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn"}, turnId: "root-turn"},
				{name: "root waits again", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: "waiting again"}, waiting: true, turnId: "root-turn"},
				{name: "root finishes", event: serverapi.StreamEvent{Type: terminal, TurnId: "root-turn"}},
				{name: "finished turn starts waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: "late event"}},
			}
			for _, step := range steps {
				ls.emit(step.event)
				seq++
				detail, err := ls.server.sessionDetail(ls.id)
				if err != nil {
					t.Fatal(err)
				}
				if detail.LastSeq != seq || detail.WaitingForUsageLimit != step.waiting || detail.TurnId != step.turnId {
					t.Fatalf("%s: snapshot = (seq %d, waiting %t, turn %q), want (%d, %t, %q)", step.name, detail.LastSeq, detail.WaitingForUsageLimit, detail.TurnId, seq, step.waiting, step.turnId)
				}
			}
		})
	}
}

func TestUsageLimitWaitSnapshotMatchesCursor(t *testing.T) {
	ls := newUsageLimitTestSession(t)
	detail, err := ls.server.sessionDetail(ls.id)
	if err != nil {
		t.Fatal(err)
	}
	baseSeq := detail.LastSeq
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
	})
	go func() {
		defer close(done)
		waiting := false
		for ctx.Err() == nil {
			waiting = !waiting
			content := ""
			if waiting {
				content = "waiting"
			}
			ls.emit(serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: content})
			runtime.Gosched()
		}
	}()
	for range 128 {
		detail, err := ls.server.sessionDetail(ls.id)
		if err != nil {
			t.Fatal(err)
		}
		waiting := (detail.LastSeq-baseSeq)%2 == 1
		if detail.WaitingForUsageLimit != waiting || detail.TurnId != "root-turn" {
			t.Fatalf("snapshot at cursor %d = (waiting %t, turn %q), want (waiting %t, root-turn)", detail.LastSeq, detail.WaitingForUsageLimit, detail.TurnId, waiting)
		}
	}
}

func TestUsageLimitWaitEventPump(t *testing.T) {
	for _, initial := range []struct {
		name    string
		waiting bool
	}{
		{name: "running"},
		{name: "waiting", waiting: true},
	} {
		t.Run(initial.name, func(t *testing.T) {
			p, runner := newTestPump(t)
			p.opened = make(chan struct{})
			p.cursor = 10
			p.start(&serverapi.SessionDetail{LastSeq: 10, TurnId: "root-turn", WaitingForUsageLimit: initial.waiting})
			started := awaitUI[tui.TurnStartedMsg](t, runner)
			if started.Session != tui.RootSessionID || started.WaitingForUsageLimit != initial.waiting {
				t.Fatalf("started turn = (session %q, waiting %t), want (%q, %t)", started.Session, started.WaitingForUsageLimit, tui.RootSessionID, initial.waiting)
			}
			for i, content := range []string{"waiting", ""} {
				p.dispatch(serverapi.StreamEvent{Seq: int64(11 + i), Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: content})
				select {
				case msg := <-started.Events:
					event, ok := msg.(tui.AgentEvent)
					if !ok || event.GetType() != serverapi.EventUsageLimitWait || event.GetContent() != content {
						t.Fatalf("live wait event = %#v, want usage_limit_wait with content %q", msg, content)
					}
				default:
					t.Fatalf("usage_limit_wait with content %q did not reach the adopted turn", content)
				}
			}
			select {
			case msg := <-runner.UIEvents():
				t.Fatalf("live wait events unexpectedly posted another UI message: %#v", msg)
			default:
			}
		})
	}
}
