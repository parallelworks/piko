package piko

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestTurnLineLeavesOutApprovalWaits(t *testing.T) {
	t0 := time.Now()
	var timing turnTiming
	timing.begin(t0, 0, false)
	timing.approvalsWaiting(true, t0.Add(10*time.Second))
	timing.approvalsWaiting(true, t0.Add(15*time.Second))
	timing.approvalsWaiting(false, t0.Add(40*time.Second))
	got := timing.end(t0, t0.Add(time.Minute), 0)
	if got == nil || got.DurationMs != 30_000 || !got.EndedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("line = %+v, want 30s ending a minute in", got)
	}
}

func TestTurnLinesAcrossAWaitOnBackgroundAgents(t *testing.T) {
	t0 := time.Now()
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	var timing turnTiming
	for _, turn := range []struct {
		name                  string
		start, end            int
		startPending, pending int
		wake                  bool
		want                  *serverapi.TurnEnd
	}{
		{name: "the turn that starts the wait", start: 0, end: 5, pending: 2, want: &serverapi.TurnEnd{DurationMs: 5_000, EndedAt: at(5), PendingAgents: 2}},
		{name: "a prompt while the same two run ends on the wait again", start: 10, end: 12, startPending: 2, pending: 2, want: &serverapi.TurnEnd{DurationMs: 2_000, EndedAt: at(12), PendingAgents: 2}},
		{name: "a wake for a message from one of them repeats nothing", start: 15, end: 16, startPending: 2, pending: 2, wake: true},
		{name: "one delivered", start: 20, end: 21, startPending: 2, pending: 1, wake: true, want: &serverapi.TurnEnd{DurationMs: 1_000, EndedAt: at(21), PendingAgents: 1}},
		{name: "the last delivered counts from the wait's start", start: 30, end: 33, startPending: 1, pending: 0, wake: true, want: &serverapi.TurnEnd{DurationMs: 33_000, EndedAt: at(33)}},
		{name: "the next turn counts alone", start: 40, end: 42, want: &serverapi.TurnEnd{DurationMs: 2_000, EndedAt: at(42)}},
		{name: "a turn that leaves one running", start: 50, end: 51, pending: 1, want: &serverapi.TurnEnd{DurationMs: 1_000, EndedAt: at(51), PendingAgents: 1}},
		{name: "after it was stopped, a wake that starts another is a new wait", start: 60, end: 61, pending: 1, wake: true, want: &serverapi.TurnEnd{DurationMs: 1_000, EndedAt: at(61), PendingAgents: 1}},
		{name: "after that one was stopped too, the next turn counts alone", start: 70, end: 72, want: &serverapi.TurnEnd{DurationMs: 2_000, EndedAt: at(72)}},
	} {
		timing.begin(at(turn.start), turn.startPending, turn.wake)
		got := timing.end(at(turn.start), at(turn.end), turn.pending)
		if (got == nil) != (turn.want == nil) || got != nil && *got != *turn.want {
			t.Fatalf("%s: line = %+v, want %+v", turn.name, got, turn.want)
		}
	}
}

func TestPendingBackgroundAgentsCountsWhatMainWillHearFrom(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir()})
	for _, id := range []string{"task-running", "task-done", "task-stopped"} {
		a.registerBackgroundRun(id, func() {}, 0)
	}
	// A child mid-turn on a prompt the user typed into it reports to no one.
	a.subagents = map[string]*Agent{"task-prompted": {turnDone: make(chan struct{})}}
	exit := 0
	for _, r := range []subagentOutcome{
		{id: "task-running", content: "progress", interim: true},
		{id: "task-done", content: "report"},
		{id: "task-stopped", err: context.Canceled},
		{id: "shell-1", shellExit: &exit},
		{id: "call-1", detached: true},
		{id: "task-failed", err: errors.New("boom")},
	} {
		a.queueSubagentOutcome(r, 0)
	}
	if got := a.pendingBackgroundAgents(); got != 3 {
		t.Fatalf("pending = %d, want the running task, the finished one and the failed one", got)
	}
	a.takePendingSubagentResults()
	if got := a.pendingBackgroundAgents(); got != 1 {
		t.Fatalf("pending after delivery = %d, want the running task alone", got)
	}
	a.ClearSubagents(t.Context())
	if got := a.pendingBackgroundAgents(); got != 0 {
		t.Fatalf("pending after /clear = %d, want none: a cleared task's outcome never queues", got)
	}
}

func TestMainTurnEndsWithItsLine(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ev       AgentStreamEvent
		child    bool
		wantLine bool
	}{
		{name: "done", ev: AgentStreamEvent{Type: "done"}, wantLine: true},
		{name: "a failed turn", ev: AgentStreamEvent{Type: "error", Content: "model unavailable"}, wantLine: true},
		{name: "a stopped turn", ev: AgentStreamEvent{Type: "error", Content: "interrupted", Interrupted: true}},
		{name: "a prompt a hook blocked", ev: AgentStreamEvent{Type: "done", Blocked: "not allowed"}},
		{name: "a subagent's turn", ev: AgentStreamEvent{Type: "done"}, child: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestServer(t)
			ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			ls.agent.SetMessages([]parallelworks.ChatMessage{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}}, nil)
			ls.mu.Lock()
			ls.turnActive = true
			ls.turnStartedAt = time.Now().Add(-3 * time.Second)
			ls.mu.Unlock()

			agent := ls.agent
			if tc.child {
				agent = ls.agent.newChildAgent(ls.agent, childSpec{taskId: "task-1", model: "o:p/m", workspace: ls.agent.workspace})
			}
			line := agent.withTurnEnd(tc.ev).TurnEnd
			if (line != nil) != tc.wantLine {
				t.Fatalf("line = %+v, want one: %v", line, tc.wantLine)
			}
			if line != nil && (line.DurationMs < 3_000 || line.PendingAgents != 0) {
				t.Fatalf("line = %+v, want at least the 3s the turn ran and nothing pending", line)
			}
		})
	}
}

func TestSessionDetailKeepsEachTurnLineAfterItsTurn(t *testing.T) {
	user := func(text string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "user", Content: text}
	}
	assistant := func(text string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "assistant", Content: text}
	}
	line := func(ms int64) serverapi.TurnEnd {
		return serverapi.TurnEnd{DurationMs: ms, EndedAt: time.Now().Truncate(time.Second)}
	}
	ended := func(msg parallelworks.ChatMessage, te serverapi.TurnEnd) parallelworks.ChatMessage {
		markTurnEnd(&msg, te)
		return msg
	}
	turn := func(t *testing.T, id string, te serverapi.TurnEnd, msgs ...parallelworks.ChatMessage) {
		t.Helper()
		for _, msg := range msgs {
			if err := AppendMessageAs(id, msg, ""); err != nil {
				t.Fatalf("AppendMessageAs: %v", err)
			}
		}
		if err := appendTurnEnd(id, te); err != nil {
			t.Fatalf("appendTurnEnd: %v", err)
		}
	}
	summary := user(compactSummaryMarker + "\n\nsummary")

	for _, tc := range []struct {
		name  string
		write func(t *testing.T, id string)
		want  []string
	}{
		{
			name: "two turns",
			write: func(t *testing.T, id string) {
				turn(t, id, line(1_000), user("one"), assistant("two"))
				turn(t, id, line(2_000), user("three"), assistant("four"))
			},
			want: []string{"user:one", "assistant:two", "turn_end:1000", "user:three", "assistant:four", "turn_end:2000"},
		},
		{
			name: "a compaction keeps the line of a turn it keeps",
			write: func(t *testing.T, id string) {
				turn(t, id, line(1_000), user("one"), assistant("two"))
				turn(t, id, line(2_000), user("three"), assistant("four"))
				PersistCompaction(id, []parallelworks.ChatMessage{{Role: "system", Content: "sys"}, summary, user("three"), ended(assistant("four"), line(2_000))}, SessionCompaction{Summary: "summary", OriginalCount: 4}, nil)
			},
			want: []string{"user:one", "assistant:two", "turn_end:1000", "user:three", "assistant:four", "turn_end:2000", "compaction:summary"},
		},
		{
			name: "a compaction at a turn's end keeps the line written after it",
			write: func(t *testing.T, id string) {
				turn(t, id, line(1_000), user("one"), assistant("two"))
				for _, msg := range []parallelworks.ChatMessage{user("three"), assistant("four")} {
					if err := AppendMessageAs(id, msg, ""); err != nil {
						t.Fatalf("AppendMessageAs: %v", err)
					}
				}
				PersistCompaction(id, []parallelworks.ChatMessage{{Role: "system", Content: "sys"}, summary, user("three"), assistant("four")}, SessionCompaction{Summary: "summary", OriginalCount: 4}, nil)
				if err := appendTurnEnd(id, line(2_000)); err != nil {
					t.Fatalf("appendTurnEnd: %v", err)
				}
			},
			want: []string{"user:one", "assistant:two", "turn_end:1000", "user:three", "assistant:four", "turn_end:2000", "compaction:summary"},
		},
		{
			name: "a rewind drops the line of a turn it cut",
			write: func(t *testing.T, id string) {
				turn(t, id, line(1_000), user("one"), assistant("two"))
				turn(t, id, line(2_000), user("three"), assistant("four"))
				PersistCompaction(id, []parallelworks.ChatMessage{user("one"), ended(assistant("two"), line(1_000))}, SessionCompaction{Summary: rewindCompaction, OriginalCount: 4}, nil)
			},
			want: []string{"user:one", "assistant:two", "turn_end:1000"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			id := NewSessionId()
			if err := SaveSession(&Session{Id: id, Model: "test", UpdatedAt: time.Now()}); err != nil {
				t.Fatalf("SaveSession: %v", err)
			}
			tc.write(t, id)

			_, messages, _, err := LoadSession(id)
			if err != nil {
				t.Fatalf("LoadSession: %v", err)
			}
			agent := NewAgent(AgentConfig{Workspace: t.TempDir()})
			agent.SetMessages(messages, nil)
			hosted := &appServer{sessions: map[string]*liveSession{id: {id: id, agent: agent, approvals: map[string]*pendingApproval{}}}}
			for name, s := range map[string]*appServer{"saved": {}, "hosted": hosted} {
				detail, err := s.sessionDetail(id)
				if err != nil {
					t.Fatalf("%s sessionDetail: %v", name, err)
				}
				var got []string
				for _, item := range detail.History {
					if item.TurnEnd != nil {
						got = append(got, fmt.Sprintf("%s:%d", item.Kind, item.TurnEnd.DurationMs))
						continue
					}
					got = append(got, item.Kind+":"+item.Text)
				}
				if !slices.Equal(got, tc.want) {
					t.Fatalf("%s history = %q, want %q", name, got, tc.want)
				}
			}
		})
	}
}

func TestTurnLineStaysOnTheReplyWhenARecordArrivesAtTheTurnsEnd(t *testing.T) {
	s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
	ls := newRemoteShellSession(t, s, t.TempDir())
	// A recorded command typed while a turn runs waits for the turn's end.
	ls.agent.queueCommandRecord(commandRecord{session: ls.id, message: parallelworks.ChatMessage{Role: "user", Content: "<command-input>/cost</command-input>\n<command-stdout>$0.01</command-stdout>"}})
	if _, err := ls.submit(turnPrompt{text: "hello", turnId: newTurnId()}); err != nil {
		t.Fatal(err)
	}
	testwait.Within(t, 10*time.Second, "the turn to end", func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return !ls.turnActive
	})

	if turnEndSent(t, ls) == nil {
		t.Fatal("the turn ended without its line")
	}
	_, saved, _, err := LoadSession(ls.agent.sessionId)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	for _, conversation := range map[string][]parallelworks.ChatMessage{"live": ls.agent.snapshotMessages(), "saved": saved} {
		var marked []string
		for _, msg := range conversation {
			if messageTurnEnd(msg) != nil {
				marked = append(marked, msg.Role+":"+chatcontent.Text(msg.Content))
			}
		}
		if !slices.Equal(marked, []string{"assistant:on it"}) {
			t.Fatalf("line on %q, want the reply alone", marked)
		}
	}
}

func TestTurnThatKeptNoMessageGetsNoLine(t *testing.T) {
	reply := parallelworks.ChatMessage{Role: "assistant", Content: "done"}
	markTurnEnd(&reply, serverapi.TurnEnd{DurationMs: 16_000, EndedAt: time.Now()})
	for _, tc := range []struct {
		name    string
		last    parallelworks.ChatMessage
		dropped bool
		ev      AgentStreamEvent
	}{
		{name: "a wake that delivered nothing", last: reply, ev: AgentStreamEvent{Type: "done"}},
		// A stopped turn ends on a message with no line, which the refused prompt's must not take.
		{name: "a prompt refused after a stopped turn", last: parallelworks.ChatMessage{Role: "assistant", Content: "[Request interrupted by the user.]"}, dropped: true, ev: AgentStreamEvent{Type: "error", Content: "request body is too large"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestServer(t)
			ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			ls.agent.SetMessages([]parallelworks.ChatMessage{{Role: "system", Content: "sys"}, tc.last}, nil)
			ls.agent.promptDropped = tc.dropped
			ls.mu.Lock()
			ls.turnActive = true
			ls.turnStartedAt = time.Now().Add(-time.Second)
			ls.mu.Unlock()

			if line := ls.agent.withTurnEnd(tc.ev).TurnEnd; line != nil {
				t.Fatalf("sent %+v, a line no resume could show", line)
			}
			var got *serverapi.TurnEnd
			history := ls.agent.ConversationHistory()
			if last := history[len(history)-1]; last.Kind == "turn_end" {
				got = last.TurnEnd
			}
			if want := messageTurnEnd(tc.last); (got == nil) != (want == nil) || got != nil && *got != *want {
				t.Fatalf("history ends on line %+v, want the earlier turn's %+v", got, want)
			}
		})
	}
}

func TestOnlyTheMainConversationsApprovalsPauseItsClock(t *testing.T) {
	for _, tc := range []struct {
		name      string
		approvals []string
		want      bool
	}{
		{name: "none"},
		{name: "a subagent's", approvals: []string{"task-1"}},
		{name: "main's", approvals: []string{""}, want: true},
		{name: "both", approvals: []string{"task-1", ""}, want: true},
	} {
		ls := &liveSession{approvals: map[string]*pendingApproval{}}
		for i, sub := range tc.approvals {
			ls.approvals[strconv.Itoa(i)] = &pendingApproval{req: serverapi.ApprovalRequest{SubagentId: sub}}
		}
		if got := ls.mainApprovalWaitingLocked(); got != tc.want {
			t.Errorf("%s: main waiting = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// turnEndSent is the line on the turn's last event; a state event can follow it.
func turnEndSent(t *testing.T, ls *liveSession) *serverapi.TurnEnd {
	t.Helper()
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for _, ev := range slices.Backward(ls.events) {
		if terminalTurnEvent(ev) {
			return ev.TurnEnd
		}
	}
	t.Fatal("no event ended the turn")
	return nil
}
