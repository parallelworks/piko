package piko

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// newShellsTestSession is a live session whose background commands are killed when the test ends.
func newShellsTestSession(t *testing.T) (ls *liveSession, base string) {
	t.Helper()
	s, srv := newTestServer(t)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ls.agent.shellTasks.KillAllAndWait(t.Context()) })
	return ls, srv.URL + "/v1/sessions/" + id
}

func startBackgroundShell(t *testing.T, ls *liveSession, command string) *shellTask {
	t.Helper()
	task, err := ls.agent.shellTasks.Start(t.Context(), ls.agent.workspace, command, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestShellsListsOnlyTheRunningCommands(t *testing.T) {
	ls, base := newShellsTestSession(t)
	server := startBackgroundShell(t, ls, "sleep 30")
	stopped := startBackgroundShell(t, ls, "sleep 31")
	ls.agent.StopShell(stopped.id)

	got := getJSON[[]serverapi.Shell](t, base+"/shells")
	if len(got) != 1 || got[0].ID != server.id || got[0].Command != "sleep 30" {
		t.Fatalf("shells = %+v, want only %s running sleep 30", got, server.id)
	}
}

// The panel shows a command's output without taking it from the model, which reads only what's new.
func TestShellOutputLeavesBashOutputsNextRead(t *testing.T) {
	ls, base := newShellsTestSession(t)
	task := startBackgroundShell(t, ls, "printf 'one\\ntwo\\n'; sleep 30")
	testwait.Within(t, 5*time.Second, "the command's output", func() bool {
		_, written := task.output().tail(0)
		return written == len("one\ntwo\n")
	})

	got := getJSON[serverapi.ShellOutput](t, base+"/shells/"+task.id+"/output")
	if got.Content != "one\ntwo\n" || got.Bytes != len("one\ntwo\n") {
		t.Fatalf("output = %+v, want both lines and their size", got)
	}
	read, err := (&BashOutputTool{shells: ls.agent.shellTasks}).Execute(t.Context(), json.RawMessage(`{"bash_id":"`+task.id+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read, "New output:\none\ntwo\n") {
		t.Errorf("BashOutput after the panel's read = %q, want both lines still new", read)
	}
}

// A stop is the user's own decision, so it waits for the next turn rather than starting one, as a stopped subagent's does.
func TestStoppingAShellTellsTheModelAtItsNextTurn(t *testing.T) {
	ls, base := newShellsTestSession(t)
	task := startBackgroundShell(t, ls, "sleep 30")

	if status, body := postJSON(t, base+"/shells/"+task.id+"/stop", nil); status != http.StatusNoContent {
		t.Fatalf("stop = %d %s, want 204", status, body)
	}
	if status, _ := task.snapshot(); status != shellKilled {
		t.Fatalf("status after the stop = %s, want killed", status)
	}
	if ls.agent.PendingSubagentWork() {
		t.Error("the user's stop would wake the session")
	}
	ls.agent.deliverPendingSubagentResults()
	msgs := ls.agent.Messages()
	want := "[Background command " + task.id + " (sleep 30) was stopped by the user]"
	if got := chatcontent.Text(msgs[len(msgs)-1].Content); !strings.HasPrefix(got, want) {
		t.Errorf("model reads %q, want it to start %q", got, want)
	}
}

// Every window's status line counts the running commands from the state the daemon pushes.
func TestStateCountsTheRunningShells(t *testing.T) {
	ls, _ := newShellsTestSession(t)
	events, _, unwatch := ls.watch(0, false)
	defer unwatch()

	task := startBackgroundShell(t, ls, "sleep 30")
	awaitShellCount(t, events, 1)
	ls.agent.StopShell(task.id)
	awaitShellCount(t, events, 0)
}

func awaitShellCount(t *testing.T, events <-chan serverapi.StreamEvent, want int) {
	t.Helper()
	for {
		if awaitState(t, events).BackgroundShells == want {
			return
		}
	}
}

// A shell starting pushes its count without rebuilding the settings in the state.
func TestAShellChangeRereadsNoSettings(t *testing.T) {
	ls, _ := newShellsTestSession(t)
	events, _, unwatch := ls.watch(0, false)
	defer unwatch()
	ls.maybeEmitState()
	path, err := settings.FilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"subagentModel":"o:p/changed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	startBackgroundShell(t, ls, "sleep 30")
	for {
		state := awaitState(t, events)
		if state.BackgroundShells != 1 {
			continue
		}
		if state.SubagentModel != "" {
			t.Errorf("a shell change re-read the settings: subagent model = %q", state.SubagentModel)
		}
		return
	}
}

// A shell change patches the snapshot a reader last fetched, so it never pushes state older than what GET returned.
func TestAShellChangeBuildsOnTheStateLastRead(t *testing.T) {
	ls, base := newShellsTestSession(t)
	events, _, unwatch := ls.watch(0, false)
	defer unwatch()
	ls.maybeEmitState()
	path, err := settings.FilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"subagentModel":"o:p/changed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := getJSON[serverapi.SessionState](t, base+"/state"); got.SubagentModel != "o:p/changed" {
		t.Fatalf("GET state subagent model = %q, want the changed one", got.SubagentModel)
	}
	startBackgroundShell(t, ls, "sleep 30")
	for {
		state := awaitState(t, events)
		if state.BackgroundShells != 1 {
			continue
		}
		if state.SubagentModel != "o:p/changed" {
			t.Errorf("a shell change pushed subagent model %q, older than GET returned", state.SubagentModel)
		}
		return
	}
}

// A background command keeps the machine up only until the session has been quiet for sessionIdleTimeout.
func TestDaemonStopsCountingABackgroundCommandOnceTheSessionIsQuiet(t *testing.T) {
	ls, _ := newShellsTestSession(t)
	startBackgroundShell(t, ls, "sleep 30")
	if !ls.server.daemonStatus().Busy {
		t.Fatal("a background command left the daemon idle")
	}
	ls.mu.Lock()
	ls.lastActive = time.Now().Add(-sessionIdleTimeout)
	ls.mu.Unlock()
	if ls.server.daemonStatus().Busy {
		t.Fatal("a background command in a quiet session kept the daemon busy")
	}
}

func TestIdleSweepKeepsASessionWhileItsCommandRuns(t *testing.T) {
	ls, _ := newShellsTestSession(t)
	s, id := ls.server, ls.currentId()
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "run the tests"}, ""); err != nil {
		t.Fatal(err)
	}
	task := startBackgroundShell(t, ls, "sleep 300")

	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	if s.get(id) != ls {
		t.Fatal("the sweep unloaded a session whose command was still running")
	}
	if status, _ := task.snapshot(); status != shellRunning {
		t.Fatalf("the command is %v after the sweep, want it still running", status)
	}

	ls.agent.StopShell(task.id)
	<-task.done
	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	if s.get(id) != nil {
		t.Fatal("the sweep kept an idle session after its command ended")
	}
}

func TestAKilledCommandThatCannotExitDoesNotHoldItsSession(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir()})
	stuck, _ := fakeBackgroundCommand(a, "cat /dead/mount/file")
	if a.readyForHandoff() {
		t.Fatal("a session moved while its command was still running")
	}
	a.StopShell(stuck.id)
	if !a.readyForHandoff() {
		t.Fatal("a killed command whose process never exits kept its session from moving")
	}
}

func TestIdleSweepStopsAndReportsACommandTiedToTheDaemon(t *testing.T) {
	ls, _ := newShellsTestSession(t)
	s, id := ls.server, ls.currentId()
	ls.agent.shellTasks.folder = nil
	task := startBackgroundShell(t, ls, "sleep 300")

	s.sweepIdle(time.Now().Add(commandIdleTimeout + time.Minute))
	if s.get(id) != nil {
		t.Fatal("a command nobody came back to kept its session loaded for good")
	}
	if status, _ := task.snapshot(); status != shellKilled {
		t.Fatalf("the unloaded session left its command %v, want it killed", status)
	}
	_, messages, _, err := LoadSession(id)
	if err != nil {
		t.Fatal(err)
	}
	want := "[Background command " + task.id + " (sleep 300) was stopped because its session sat idle for 24 hours]"
	if len(messages) != 1 || !strings.HasPrefix(chatcontent.Text(messages[0].Content), want) {
		t.Fatalf("the conversation holds %+v, want one notice starting %q", messages, want)
	}
}

// A command the turn left running is work the session still does: its row reads running for as long as the command
// runs, and the list hears each change, so no window keeps showing a session as done while its shell runs.
func TestARowReadsRunningWhileABackgroundCommandDoes(t *testing.T) {
	s, srv := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ls.agent.shellTasks.KillAllAndWait(t.Context()) })
	if row := s.wireSession(ls.summary(), ls, nil); row.Status != serverapi.SessionStatusIdle {
		t.Fatalf("a session doing nothing reads %q, want idle", row.Status)
	}
	conn := dialListFeed(t, srv.URL, nil)
	waitForListSubs(t, s, 1)

	task := startBackgroundShell(t, ls, "sleep 30")
	if row := s.wireSession(ls.summary(), ls, nil); row.Status != serverapi.SessionStatusRunning || row.TurnStartedAt != nil {
		t.Fatalf("with a command running the row reads %q dated %v, want running with no turn to date", row.Status, row.TurnStartedAt)
	}
	awaitListedStatus(t, conn, ls.id, serverapi.SessionStatusRunning)

	ls.agent.StopShell(task.id)
	if row := s.wireSession(ls.summary(), ls, nil); row.Status != serverapi.SessionStatusIdle {
		t.Fatalf("with the command stopped the row reads %q, want idle", row.Status)
	}
	awaitListedStatus(t, conn, ls.id, serverapi.SessionStatusIdle)
}

// awaitListedStatus reads the feed until an event names id with its row at want; an idle session nothing was said in
// is named with no row at all.
func awaitListedStatus(t *testing.T, conn *websocket.Conn, id, want string) {
	t.Helper()
	for {
		ev := nextListEvent(t, conn)
		if !slices.Contains(ev.Ids, id) {
			continue
		}
		i := slices.IndexFunc(ev.Sessions, func(row serverapi.Session) bool { return row.Id == id })
		if i < 0 && want == serverapi.SessionStatusIdle {
			return
		}
		if i < 0 {
			t.Fatalf("the event names %s with no row, want one reading %s", id, want)
		}
		if got := ev.Sessions[i].Status; got != want {
			t.Fatalf("the event's row for %s reads %q, want %q", id, got, want)
		}
		return
	}
}
