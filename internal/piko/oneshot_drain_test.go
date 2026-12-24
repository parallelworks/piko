package piko

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/piko/internal/oneshot"
	"github.com/parallelworks/piko/serverapi"
)

// drainFeed runs a -p drain following turnId over a feed that sends events, and returns its stdout and stderr.
func drainFeed(t *testing.T, turnId string, followingGoal bool, events ...serverapi.StreamEvent) (stdout, stderr string) {
	t.Helper()
	prevFormat := flagOutputFormat
	flagOutputFormat = "text"
	t.Cleanup(func() { flagOutputFormat = prevFormat })

	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for _, ev := range events {
			if c.WriteJSON(ev) != nil {
				return
			}
		}
		// Held open until the client leaves, so only the events can end the run.
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	ws, resp, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	if err := ws.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}

	out := &oneShotProgress{}
	outBuf, errBuf, _ := onBuffers(t, out)
	goal := &goalFollower{}
	goal.following.Store(followingGoal)
	wait := oneshot.NewWait(oneshot.WaitOptions{Minutes: -1}, oneshot.WaitActions{})
	stop := make(chan struct{})
	defer close(stop)
	if _, err := drainOneShot(t.Context(), nil, readStreamEvents(ws, stop), "session-1", turnId, goal, wait, out); err != nil {
		t.Fatalf("drainOneShot: %v", err)
	}
	return outBuf.String(), errBuf.String()
}

// A subagent keeps the name its first start gave it, on one line: a task_id follow-up with no
// description of its own heads and attributes its steps as the same task.
func TestOneShotNamesASubagentByItsFirstStart(t *testing.T) {
	_, stderr := drainFeed(t, "turn-1", false,
		serverapi.StreamEvent{Type: "subagent_start", Id: "c1", TurnId: "turn-1", Name: "find\nconfig", AgentType: "scout", Args: "look at the loader"},
		serverapi.StreamEvent{Type: "subagent_action", Id: "c1", TurnId: "turn-1", Content: "reading"},
		serverapi.StreamEvent{Type: "subagent_end", Id: "c1", TurnId: "turn-1", Result: "1 tool use"},
		serverapi.StreamEvent{Type: "subagent_start", Id: "c1", TurnId: "turn-1", AgentType: "scout", Args: "now check the tests too"},
		serverapi.StreamEvent{Type: "subagent_action", Id: "c1", TurnId: "turn-1", Content: "testing"},
		serverapi.StreamEvent{Type: "subagent_end", Id: "c1", TurnId: "turn-1", Result: "2 tool uses"},
		serverapi.StreamEvent{Type: "subagent_start", Id: "c2", TurnId: "turn-1", Args: "look for\nthe config loader in the cmd tree"},
		serverapi.StreamEvent{Type: "subagent_action", Id: "c2", TurnId: "turn-1", Content: "searching"},
		serverapi.StreamEvent{Type: "done", TurnId: "turn-1"},
	)
	want := "\n● scout(find config)\n  find config → reading\n  ⎿ find config: 1 tool use\n" +
		"\n● scout(find config)\n  find config → testing\n  ⎿ find config: 2 tool uses\n" +
		"\n● Task(look for the config loader in the cmd...)\n  look for the config loader in the cmd... → searching\n"
	if stderr != want {
		t.Fatalf("stderr = %q\nwant     %q", stderr, want)
	}
}

// Following a goal, a background child that ends between the loop's turns reports with no turn id,
// and the run still shows its last steps and its end; no other turn's or earlier run's child shows.
func TestOneShotFollowsItsBackgroundSubagentPastItsTurn(t *testing.T) {
	_, stderr := drainFeed(t, "turn-1", true,
		serverapi.StreamEvent{Type: "subagent_start", Id: "c1", TurnId: "turn-1", Name: "scan logs", Background: true},
		serverapi.StreamEvent{Type: "done", TurnId: "turn-1"},
		serverapi.StreamEvent{Type: "subagent_action", Id: "c1", Content: "still reading"},
		serverapi.StreamEvent{Type: "subagent_end", Id: "c1", Result: "3 tool uses"},
		serverapi.StreamEvent{Type: "subagent_end", Id: "earlier-run", Result: "an earlier run's child"},
		serverapi.StreamEvent{Type: "subagent_start", Id: "c9", TurnId: "turn-elsewhere", Name: "another client's task"},
		serverapi.StreamEvent{Type: "subagent_end", Id: "c9", TurnId: "turn-elsewhere", Result: "1 tool use"},
		serverapi.StreamEvent{Type: serverapi.EventGoal, Goal: &serverapi.GoalProgress{Outcome: serverapi.GoalOutcomeStopped}},
	)
	want := "\n● Task(scan logs)\n  scan logs → still reading\n  ⎿ scan logs: 3 tool uses\n"
	if stderr != want {
		t.Fatalf("stderr = %q\nwant     %q", stderr, want)
	}
}

// A background child's step after its turn ended reaches the session's feed with no turn id, and
// still carries its tool's arguments, so -p heads it as the tool call rather than a bare tool name.
func TestOutOfBandSubagentStepKeepsItsToolArgs(t *testing.T) {
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	ls.agent.emitSubagent(AgentStreamEvent{Type: "subagent_action", ID: "task-1", Content: "ReadFile", Args: `{"path":"notes.txt"}`})

	var step serverapi.StreamEvent
	ls.mu.Lock()
	for _, ev := range ls.events {
		if ev.Type == "subagent_action" && ev.Id == "task-1" {
			step = ev
		}
	}
	ls.mu.Unlock()
	if step.Id == "" || step.TurnId != "" {
		t.Fatalf("feed step = %+v, want task-1's step with no turn id", step)
	}
	prevColor := oneShotColor
	oneShotColor = false
	t.Cleanup(func() { oneShotColor = prevColor })
	useRegistryToolHeaders(t)
	if got := oneShotSubagentStep("count files", step); got != "  count files → Read(notes.txt)" {
		t.Fatalf("step = %q from %+v", got, step)
	}
}

// Waiting on a standing goal's next turn, the run has no turn of its own yet, so a child it never
// saw start stays out even with no turn id; the goal's turn and its children then show.
func TestOneShotAwaitingAGoalTurnShowsNoOtherSubagent(t *testing.T) {
	stdout, stderr := drainFeed(t, "", true,
		serverapi.StreamEvent{Type: "subagent_end", Id: "earlier-run", Result: "1 tool use"},
		serverapi.StreamEvent{Type: "chunk", TurnId: "turn-2", Content: "checking"},
		serverapi.StreamEvent{Type: "subagent_start", Id: "c1", TurnId: "turn-2", Name: "check"},
		serverapi.StreamEvent{Type: "done", TurnId: "turn-2"},
		serverapi.StreamEvent{Type: serverapi.EventGoal, Goal: &serverapi.GoalProgress{Outcome: serverapi.GoalOutcomeStopped}},
	)
	if stdout != "checking" {
		t.Errorf("stdout = %q, want the goal turn's answer", stdout)
	}
	if want := "\n● Task(check)\n"; stderr != want {
		t.Fatalf("stderr = %q\nwant     %q", stderr, want)
	}
}

// Calls that end out of order each print their header right above their own result.
func TestOneShotPrintsEachResultUnderItsHeader(t *testing.T) {
	_, stderr := drainFeed(t, "turn-1", false,
		serverapi.StreamEvent{Type: "tool_start", TurnId: "turn-1", Name: "GrepSearch", Args: `{"pattern":"slow"}`, CallId: "a"},
		serverapi.StreamEvent{Type: "tool_start", TurnId: "turn-1", Name: "GlobSearch", Args: `{"pattern":"*.md"}`, CallId: "b"},
		serverapi.StreamEvent{Type: "tool_end", TurnId: "turn-1", Name: "GlobSearch", Result: "notes.md", CallId: "b"},
		serverapi.StreamEvent{Type: "tool_end", TurnId: "turn-1", Name: "GrepSearch", Result: "a.go", CallId: "a"},
		serverapi.StreamEvent{Type: "done", TurnId: "turn-1"},
	)
	glob := strings.Index(stderr, "*.md")
	globResult := glob + strings.Index(stderr[glob:], "Found")
	grepAgain := strings.LastIndex(stderr, "slow")
	grepResult := strings.LastIndex(stderr, "Found")
	if glob < 0 || globResult < glob || grepAgain < globResult || grepResult < grepAgain || strings.Count(stderr, "Found") != 2 {
		t.Errorf("a result isn't right under its header:\n%s", stderr)
	}
}
