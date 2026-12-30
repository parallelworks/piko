//go:build !windows

package piko

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/hostkey"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func setHandoffTimings(t *testing.T) {
	t.Helper()
	check, release, drain := handoffCheckInterval, handoffReleaseInterval, handoffDrainWait
	handoffCheckInterval, handoffReleaseInterval, handoffDrainWait = 20*time.Millisecond, 10*time.Millisecond, 5*time.Second
	t.Cleanup(func() { handoffCheckInterval, handoffReleaseInterval, handoffDrainWait = check, release, drain })
}

// unixServer closes its listener itself: Close on an http.Server leaves one
// open that Serve hasn't registered yet. Shutdown still does.
type unixServer struct {
	*http.Server
	ln net.Listener
}

func (s unixServer) Close() error {
	err := s.Server.Close()
	_ = s.ln.Close()
	return err
}

// serveUnix serves handler on a unix socket at path for the test's life.
func serveUnix(t *testing.T, path string, handler http.Handler) unixServer {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := unixServer{&http.Server{Handler: handler}, ln}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	return server
}

// holdLease records another live process on this machine as running id.
func holdLease(t *testing.T, id string, pid int) {
	t.Helper()
	holdLeaseAs(t, id, SessionLease{Host: currentHostname(), Machine: hostkey.Current(), Pid: pid})
}

// holdLeaseAs records lease's holder as running id, freshly.
func holdLeaseAs(t *testing.T, id string, lease SessionLease) {
	t.Helper()
	path, err := leaseFilePath(id)
	if err != nil {
		t.Fatal(err)
	}
	lease.Proc, lease.Token, lease.AcquiredAt, lease.HeartbeatAt = "another-daemon", "t", time.Now(), time.Now()
	data, _ := json.Marshal(lease)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The daemon handing over keeps a session only while it can't move: open
// windows don't hold one, a turn or a command tied to the daemon does. A window's feed
// closes once the lease is gone, so its redial lands on the successor, and the
// daemon exits when nothing is left.
func TestHandoffReleasesEachSessionOnceItSettles(t *testing.T) {
	setTestHome(t)
	setHandoffTimings(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	shutdown, requestShutdown := context.WithCancel(t.Context())
	s.requestShutdown = requestShutdown
	t.Cleanup(func() { s.shutdownAll(reasonOther) })

	idle := hostedSession(t, s)
	busy := hostedSession(t, s)
	setTurnActive(busy, true)
	shell := hostedSession(t, s)
	shell.agent.shellTasks.folder = nil
	task, err := shell.agent.shellTasks.Start(t.Context(), t.TempDir(), "sleep 30", "sleep", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	feed, _, unwatch := s.watchSession(idle.id, 0)
	defer unwatch()
	parked, _, unpark := s.watchSession(NewSessionId(), 0)
	defer unpark()
	list, unlist := s.lists.subscribe(false, false)
	defer unlist()

	h := &daemonHandoff{mainSocket: filepath.Join(t.TempDir(), "unused.sock")}
	s.handoff.Store(h)
	go s.drainForHandoff(t.Context(), h)

	// Only the successor will ever run a session this daemon does not host.
	select {
	case _, open := <-parked:
		if open {
			t.Fatal("a viewer parked on a session not hosted here got an event")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a viewer parked on a session not hosted here stayed attached")
	}
	select {
	case <-list.gone:
	case <-time.After(10 * time.Second):
		t.Fatal("a list feed stayed on the daemon handing over")
	}

	deadline := time.After(10 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-feed:
		case <-deadline:
			t.Fatal("the open window's feed never closed")
		}
	}
	if lease, ok := ReadSessionLease(idle.id); ok {
		t.Fatalf("the feed closed while the session's lease was still held: %+v", lease)
	}
	if s.get(idle.id) != nil {
		t.Fatal("the idle session is still hosted")
	}
	testwait.Never(t, 10*handoffReleaseInterval, "a session mid-turn or running a command tied to the daemon released, or the daemon exiting", func() bool {
		return s.get(busy.id) == nil || s.get(shell.id) == nil || shutdown.Err() != nil
	})

	setTurnActive(busy, false)
	shell.agent.shellTasks.Kill(task)
	select {
	case <-shutdown.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("the daemon did not exit after its last session settled")
	}
	if !h.complete.Load() || s.get(busy.id) != nil || s.get(shell.id) != nil {
		t.Fatalf("complete=%v busy hosted=%v shell hosted=%v", h.complete.Load(), s.get(busy.id) != nil, s.get(shell.id) != nil)
	}
}

// A session running schedules moves too. The successor gets its unload record,
// self-paced loop included, while the lease still keeps it from adopting the
// session, then adopts it at once so the schedules keep firing.
func TestHandoffMovesAScheduledSessionToTheSuccessor(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	main, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	type call struct {
		action string
		leased bool
		record handedOverSession
	}
	calls := make(chan call, 4)
	serveUnix(t, main, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/")
		c := call{action: action}
		_, c.leased = ReadSessionLease(id)
		if action == "handoff" {
			_ = json.NewDecoder(r.Body).Decode(&c.record)
		}
		calls <- c
		w.WriteHeader(http.StatusNoContent)
	}))

	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll(reasonOther) })
	ls := hostedSession(t, s)
	ls.agent.terminalEnv.Set(map[string]string{"TERM_PROGRAM": "WezTerm"})
	if _, err := ls.schedules.wakeup("check the build", 10*time.Minute, false); err != nil {
		t.Fatal(err)
	}
	h := &daemonHandoff{mainSocket: main}
	s.handoff.Store(h)
	if s.releaseSettled(t.Context(), h) {
		t.Fatal("a session with only schedules running stayed on the daemon handing over")
	}

	next := func() call {
		t.Helper()
		select {
		case c := <-calls:
			return c
		case <-time.After(10 * time.Second):
			t.Fatal("the successor heard nothing")
			return call{}
		}
	}
	record := next()
	if record.action != "handoff" || !record.leased {
		t.Fatalf("first call %q with the lease held %v, want the record before the lease goes", record.action, record.leased)
	}
	if got := record.record; got.TerminalEnv["TERM_PROGRAM"] != "WezTerm" || got.SelfWake == nil || got.SelfWake.Prompt != "check the build" || got.Mode == "" {
		t.Fatalf("record = %+v", got)
	}
	if adopt := next(); adopt.action != "adopt" || adopt.leased {
		t.Fatalf("second call %q with the lease held %v, want an adoption once it is free", adopt.action, adopt.leased)
	}
}

func TestHandoffMovesASessionWhileItsCommandRuns(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	main, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	actions := make(chan string, 4)
	records := make(chan handedOverSession, 1)
	serveUnix(t, main, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/")
		if action == "handoff" {
			var record handedOverSession
			_ = json.NewDecoder(r.Body).Decode(&record)
			records <- record
		}
		actions <- action
		w.WriteHeader(http.StatusNoContent)
	}))
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll(reasonOther) })
	ls := hostedSession(t, s)
	ls.mu.Lock()
	ls.lastRemote = true
	ls.mu.Unlock()
	task := startBackgroundShell(t, ls, "sleep 300")
	t.Cleanup(task.saved.stop)

	h := &daemonHandoff{mainSocket: main}
	s.handoff.Store(h)
	if s.releaseSettled(t.Context(), h) {
		t.Fatal("a session stayed on the daemon handing over because a command that outlives it was running")
	}
	if first, second := <-actions, <-actions; first != "handoff" || second != "adopt" {
		t.Fatalf("the successor was asked to %s then %s, want the record and then an adoption", first, second)
	}
	if record := <-records; record.LastLocal {
		t.Error("the successor was not told the session was last driven remotely")
	}
	if state, _, err := savedCommandStatus(task.saved.folder); err != nil || state != savedCommandRunning {
		t.Fatalf("the handover left the command %v (%v), want it running", state, err)
	}
}

func TestASessionItsSuccessorFailsToLoadIsTriedAgain(t *testing.T) {
	for name, leaveWork := range map[string]func(t *testing.T, ls *liveSession){
		"a running command": func(t *testing.T, ls *liveSession) {
			t.Cleanup(startBackgroundShell(t, ls, "sleep 300").saved.stop)
		},
		"a schedule": func(t *testing.T, ls *liveSession) {
			_, err := ls.schedules.wakeup("check the build", 10*time.Minute, false)
			require.NoError(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			setTestHome(t)
			setShortStateDir(t)
			main, err := DaemonSocketPath()
			if err != nil {
				t.Skipf("socket path unusable in this environment: %v", err)
			}
			successor := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
			t.Cleanup(func() { successor.shutdownAll(reasonOther) })
			serveUnix(t, main, successor.handler())
			s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
			t.Cleanup(func() { s.shutdownAll(reasonOther) })
			ls := hostedSession(t, s)
			require.NoError(t, AppendMessageAs(ls.id, parallelworks.ChatMessage{Role: "user", Content: "watch the build"}, ""))
			leaveWork(t, ls)

			putBack := moveWorkspaceAway(t, ls.agent.workspace)
			h := &daemonHandoff{mainSocket: main}
			s.handoff.Store(h)
			require.False(t, s.releaseSettled(t.Context(), h))
			require.Nil(t, successor.get(ls.id))
			putBack()
			successor.loadForEndedCommands(t.Context())
			loaded := successor.get(ls.id)
			require.NotNil(t, loaded, "one failed load left the session's work with nothing to go on with it")
			require.True(t, loaded.schedules.active() || loaded.agent.shellTasks.Running() == 1, "the session came back without its work")
		})
	}
}

// The daemon handing over can die between telling its successor of a session and asking it to load that session.
func TestASessionHandedOverWithNoLoadAskedForStillReportsItsCommand(t *testing.T) {
	_, id := unloadWithEndedCommand(t)
	successor := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	srv := startTestServer(t, successor)
	require.Equal(t, http.StatusNoContent, postHandoff(t, srv.URL+"/v1/sessions/"+id+"/handoff", handedOverSession{Mode: "auto"}, http.Header{daemonForwardedHeader: {"1"}}))
	successor.loadForEndedCommands(t.Context())
	require.NotNil(t, successor.get(id), "the successor never learned that the session left a command")
}

// A turn that is only waiting at a usage limit doesn't keep its session on the
// daemon handing over: the wait ends, and the session moves with when it
// resumes in its record, for the successor to adopt at once and wait on. A
// session doing anything else besides stays until it settles.
func TestHandoffMovesATurnWaitingAtAUsageLimit(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	main, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	type call struct {
		action string
		record handedOverSession
	}
	calls := make(chan call, 4)
	serveUnix(t, main, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/")
		c := call{action: action}
		if action == "handoff" {
			_ = json.NewDecoder(r.Body).Decode(&c.record)
		}
		calls <- c
		w.WriteHeader(http.StatusNoContent)
	}))

	url, _, _ := usageLimitedModel(t)
	s := newAppServer(t.Context(), parallelworks.NewClient(url), "test")
	t.Cleanup(func() { s.shutdownAll(reasonOther) })
	ls := hostedSession(t, s)
	skipModelMetadata(ls.agent)
	suppressAutoName(ls.agent)
	busy := hostedSession(t, s)
	setTurnActive(busy, true)
	defer setTurnActive(busy, false)
	waits := stubUsageLimitWait(t)
	stub := waitForUsageLimit
	waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
		testwait.Within(t, 10*time.Second, "the handoff to end the wait", func() bool { return !keepWaiting() })
		return stub(ctx, at, keepWaiting)
	}
	if _, err := s.sendMessage(t.Context(), ls.id, serverapi.MessageRequest{Text: "summarize the build log"}, false); err != nil {
		t.Fatal(err)
	}
	awaitShownWait(t, ls)

	h := &daemonHandoff{mainSocket: main}
	s.handoff.Store(h)
	testwait.Within(t, 10*time.Second, "the waiting session to move", func() bool {
		s.releaseSettled(t.Context(), h)
		return s.get(ls.id) == nil
	})
	if s.get(busy.id) == nil {
		t.Fatal("a session mid-turn and not waiting moved")
	}
	next := func() call {
		t.Helper()
		select {
		case c := <-calls:
			return c
		case <-time.After(10 * time.Second):
			t.Fatal("the successor heard nothing")
			return call{}
		}
	}
	record := next()
	if record.action != "handoff" || record.record.LimitWait == nil || !record.record.LimitWait.ResumeAt.Equal(waits.at[0]) {
		t.Fatalf("first call %q with record %+v, want the record of a wait until %v", record.action, record.record, waits.at[0])
	}
	if adopt := next(); adopt.action != "adopt" {
		t.Fatalf("second call %q, want the successor to adopt the session at once", adopt.action)
	}
}

// A turn waiting at a usage limit keeps waiting through a handoff while a background agent runs in its session.
func TestHandoffLeavesAUsageLimitWaitBesideBackgroundWork(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll(reasonOther) })
	ls := hostedSession(t, s)
	ls.mu.Lock()
	ls.turnActive, ls.waitingForUsageLimit = true, true
	ls.mu.Unlock()
	defer setTurnActive(ls, false)
	setBackgroundRuns := func(runs map[string]bool) {
		ls.agent.subagentsMu.Lock()
		ls.agent.backgroundRuns = runs
		ls.agent.subagentsMu.Unlock()
	}
	setBackgroundRuns(map[string]bool{"task-1": true})
	defer setBackgroundRuns(nil)

	ls.handOffLimitWait()
	if ls.agent.limitWaitHandoff.Load() {
		t.Fatal("the handoff ended the wait of a session running a background agent")
	}
	setBackgroundRuns(nil)
	ls.handOffLimitWait()
	if !ls.agent.limitWaitHandoff.Load() {
		t.Fatal("the handoff left the wait of a session doing nothing else")
	}
}

// A turn waiting out an outage is ended for a handoff like one waiting at a usage limit, and the wait it hands over
// tells the successor to resume it as an outage.
func TestHandoffEndsAnOutageWait(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll(reasonOther) })
	ls := hostedSession(t, s)
	setTurnActive(ls, true)
	defer setTurnActive(ls, false)

	ls.handOffLimitWait()
	if ls.agent.limitWaitHandoff.Load() {
		t.Fatal("the handoff ended a turn that was not waiting")
	}
	ls.agent.outageWaiting.Store(true)
	defer ls.agent.outageWaiting.Store(false)
	ls.handOffLimitWait()
	if !ls.agent.limitWaitHandoff.Load() {
		t.Fatal("the handoff left a turn waiting out an outage")
	}

	resumeAt := time.Now().Add(time.Minute).Truncate(time.Second)
	ls.agent.handedOffWait.Store(&waitHandoff{resumeAt: resumeAt, outage: true})
	if wait := ls.unloadRecord().limitWait; wait == nil || !wait.Outage || !wait.ResumeAt.Equal(resumeAt) {
		t.Fatalf("handed over %+v, want an outage wait until %v", wait, resumeAt)
	}
}

// A daemon handing its sessions over ends a Claude turn waiting out an outage and sends the wait over the socket to its
// successor, which adopts the session at once, waits on until the same next try as an outage, and goes on with the task.
func TestHandoffMovesAClaudeOutageWaitToTheSuccessor(t *testing.T) {
	rig := newClientTestRig(t)
	setShortStateDir(t)
	main, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	installClaudeTestBinary(t)
	_, err = claudecode.CreateAccountConfig(t.Context(), "work")
	require.NoError(t, err)
	successor := newAppServer(t.Context(), rig.sdk, "test")
	t.Cleanup(func() { successor.shutdownAll(reasonOther) })
	serveUnix(t, main, successor.handler())

	old := rig.server
	ls, err := old.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet", ClaudeAccount: "work"}, false, false)
	require.NoError(t, err)
	suppressAutoName(ls.agent)
	exchanges := failClaudeOnce(t, claudeRetried(529))
	usageWaits := stubUsageLimitWait(t)
	waits := stubOutageWait(t, func(n int, keepWaiting func() bool) {
		if n == 1 {
			testwait.Within(t, 10*time.Second, "the handoff to end the wait", func() bool { return !keepWaiting() })
		}
	})

	_, err = old.sendMessage(t.Context(), ls.id, serverapi.MessageRequest{Text: "summarize the build log"}, false)
	require.NoError(t, err)
	testwait.Within(t, 10*time.Second, "the turn to wait out the outage", ls.agent.outageWaiting.Load)
	h := &daemonHandoff{mainSocket: main}
	old.handoff.Store(h)
	testwait.Within(t, 10*time.Second, "the waiting session to move", func() bool {
		old.releaseSettled(t.Context(), h)
		return old.get(ls.id) == nil
	})

	var moved *liveSession
	testwait.Within(t, 10*time.Second, "the successor to adopt the session", func() bool {
		moved = successor.get(ls.id)
		return moved != nil
	})
	var end *serverapi.StreamEvent
	testwait.Within(t, 10*time.Second, "the resumed turn to finish", func() bool {
		end = endOfTurn(moved, "!")
		return end != nil
	})
	require.Equal(t, "done", end.Type, "the resumed turn ended with %q", end.Content)
	require.Len(t, *waits, 2, "the successor did not wait on")
	require.True(t, (*waits)[1].Equal((*waits)[0]), "the successor waited until %v, want the old daemon's %v", (*waits)[1], (*waits)[0])
	require.Empty(t, usageWaits.at, "the successor resumed the outage as a usage limit")
	lines := exchangeLog(t, exchanges)
	require.Len(t, lines, 2, "the successor did not go on with the task after the wait")
	require.Contains(t, lines[1], "PW waited for Claude's API to recover")
	require.Equal(t, 1, promptCount(moved.agent, "summarize the build log"), "the move lost or repeated the prompt")
	for _, ev := range sessionEvents(moved) {
		if ev.TurnId == end.TurnId && ev.Type == "warning" {
			t.Fatalf("the successor warned of the outage again: %q", ev.Content)
		}
	}
}

// A daemon handing its sessions over ends a platform-model turn waiting out an outage and sends the wait over the
// socket to its successor, which adopts the session at once, waits on until the same next try as an outage, and
// finishes the turn.
func TestHandoffMovesAPlatformOutageWaitToTheSuccessor(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	main, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	withoutRetryDelay(t)
	url, failing, requests := failingModel(t, http.StatusServiceUnavailable, providerOverloaded.Body)
	successor := newAppServer(t.Context(), parallelworks.NewClient(url), "test")
	t.Cleanup(func() { successor.shutdownAll(reasonOther) })
	serveUnix(t, main, successor.handler())

	old := newAppServer(t.Context(), parallelworks.NewClient(url), "test")
	t.Cleanup(func() { old.shutdownAll(reasonOther) })
	ls := hostedSession(t, old)
	skipModelMetadata(ls.agent)
	suppressAutoName(ls.agent)
	usageWaits := stubUsageLimitWait(t)
	waits := stubOutageWait(t, func(n int, keepWaiting func() bool) {
		if n == 1 {
			testwait.Within(t, 10*time.Second, "the handoff to end the wait", func() bool { return !keepWaiting() })
			return
		}
		failing.Store(false)
	})

	_, err = old.sendMessage(t.Context(), ls.id, serverapi.MessageRequest{Text: "summarize the build log"}, false)
	require.NoError(t, err)
	testwait.Within(t, 10*time.Second, "the turn to wait out the outage", ls.agent.outageWaiting.Load)
	h := &daemonHandoff{mainSocket: main}
	old.handoff.Store(h)
	testwait.Within(t, 10*time.Second, "the waiting session to move", func() bool {
		old.releaseSettled(t.Context(), h)
		return old.get(ls.id) == nil
	})

	var moved *liveSession
	testwait.Within(t, 10*time.Second, "the successor to adopt the session", func() bool {
		moved = successor.get(ls.id)
		return moved != nil
	})
	var end *serverapi.StreamEvent
	testwait.Within(t, 10*time.Second, "the resumed turn to finish", func() bool {
		end = endOfTurn(moved, "!")
		return end != nil
	})
	require.Equal(t, "done", end.Type, "the resumed turn ended with %q", end.Content)
	require.Len(t, *waits, 2, "the successor did not wait on")
	require.True(t, (*waits)[1].Equal((*waits)[0]), "the successor waited until %v, want the old daemon's %v", (*waits)[1], (*waits)[0])
	require.Empty(t, usageWaits.at, "the successor resumed the outage as a usage limit")
	// Adoption names the untitled session too, which isn't the turn's request.
	turns := slices.DeleteFunc(requests(), func(body string) bool { return strings.Contains(body, "Give this coding session a title") })
	require.Len(t, turns, maxStreamRetries+2, "want the old daemon's request and its retries, then one from the successor after the wait")
	require.Contains(t, turns[len(turns)-1], "summarize the build log")
	require.Equal(t, 1, promptCount(moved.agent, "summarize the build log"), "the move lost or repeated the prompt")
	for _, ev := range sessionEvents(moved) {
		if ev.TurnId == end.TurnId && ev.Type == "warning" {
			t.Fatalf("the successor warned of the outage again: %q", ev.Content)
		}
	}
}

// backgroundTaskModel plays a model whose session delegates "check the build" to one background task, which a usage
// limit refuses while limited is set, and records the bodies of the task's requests.
func backgroundTaskModel(t *testing.T) (url string, limited *atomic.Bool, taskRequests func() []string) {
	t.Helper()
	limited = &atomic.Bool{}
	limited.Store(true)
	var mu sync.Mutex
	var task []string
	var sessionTurns int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			_, _ = io.WriteString(w, `{"input_tokens":10}`)
			return
		}
		data, _ := io.ReadAll(r.Body)
		body := string(data)
		isTask := strings.Contains(body, "You are a subagent handling one delegated task.")
		mu.Lock()
		if isTask {
			task = append(task, body)
		} else if !strings.Contains(body, "Give this coding session a title") {
			sessionTurns++
		}
		turn := sessionTurns
		mu.Unlock()
		switch {
		case isTask && limited.Load():
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write(codexUsageLimit.Body)
			return
		case isTask:
			streamModelText(w, "the build passes")
		case turn == 1:
			call := map[string]any{"index": 0, "id": "delegate", "type": "function", "function": map[string]string{"name": "Task", "arguments": `{"description":"Check the build","prompt":"check the build","background":true}`}}
			chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{call}}}}})
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+string(chunk)+"\n\n")
		default:
			streamModelText(w, "noted")
		}
		_, _ = io.WriteString(w, modelStreamEnd)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, limited, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(task)
	}
}

// backgroundReports are the reports of background tasks the session's model was given.
func backgroundReports(a *Agent) []string {
	var reports []string
	for _, message := range a.snapshotMessages() {
		if text := chatcontent.Text(message.Content); message.Role == "user" && strings.HasPrefix(text, "[Background subagent ") {
			reports = append(reports, text)
		}
	}
	return reports
}

// taskWaitingAtALimit starts a session on a daemon handing over whose background task waits at a usage limit until the
// handoff ends its wait, calling ended then if set; the task's next wait lifts the limit and returns at once.
func taskWaitingAtALimit(t *testing.T, ended func(*liveSession)) (ls *liveSession, waits func() []time.Time, taskRequests func() []string) {
	t.Helper()
	url, limited, taskRequests := backgroundTaskModel(t)
	rig := newClientTestRigWithModel(t, url)
	id := rig.newSession(t)
	ls = rig.server.get(id)
	suppressAutoName(ls.agent)
	rig.server.handoff.Store(&daemonHandoff{mainSocket: filepath.Join(t.TempDir(), "unused.sock")})
	var mu sync.Mutex
	var at []time.Time
	stub := waitForUsageLimit
	t.Cleanup(func() { waitForUsageLimit = stub })
	waitForUsageLimit = func(_ context.Context, resumeAt time.Time, keepWaiting func() bool) error {
		mu.Lock()
		at = append(at, resumeAt)
		first := len(at) == 1
		mu.Unlock()
		if !first {
			limited.Store(false)
			return nil
		}
		testwait.Within(t, 10*time.Second, "the handoff to end the task's wait", func() bool { return !keepWaiting() })
		if ended != nil {
			ended(ls)
		}
		return nil
	}
	waits = func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(at)
	}
	sent, err := rig.server.sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "delegate a build check"}, false)
	require.NoError(t, err)
	testwait.Within(t, 10*time.Second, "the turn to end with its task waiting at the limit", func() bool {
		ls.mu.Lock()
		settled := !ls.turnActive
		ls.mu.Unlock()
		return settled && endOfTurn(ls, sent.TurnId) != nil && len(waits()) == 1
	})
	return ls, waits, taskRequests
}

// awaitFiledTaskWait waits until the session's task has ended its run, keeping its wait for the handoff.
func awaitFiledTaskWait(t *testing.T, ls *liveSession) {
	t.Helper()
	testwait.Within(t, 10*time.Second, "the task to keep its wait for the handoff", func() bool {
		return len(ls.agent.handedOffTaskWaits()) == 1 && ls.agent.readyForHandoff()
	})
}

// fakeBackgroundTask registers a background task in root's session whose subagent is mid-turn until the test ends.
func fakeBackgroundTask(t *testing.T, root *Agent, id string) *Agent {
	t.Helper()
	c := root.newChildAgent(root, childSpec{taskId: id, model: root.Model(), workspace: root.workspace, mode: root.engine.Mode()})
	require.True(t, root.registerSubagent(t.Context(), id, c, func() {}, root.currentSubagentEpoch()))
	root.registerBackgroundRun(id, func() {}, root.currentSubagentEpoch())
	_, finish := c.beginTurn()
	t.Cleanup(finish)
	return c
}

func setHoldGrace(t *testing.T, grace time.Duration) {
	t.Helper()
	was := handoffHoldGrace
	handoffHoldGrace = grace
	t.Cleanup(func() { handoffHoldGrace = was })
}

// A background task doing nothing but waiting out a usage limit doesn't keep its session on the daemon handing over: the
// wait ends, and the session moves with it in its record for the successor to adopt at once. The successor waits on
// in a run of the task's own until the same reset, goes on with the task, and delivers its result to the session.
func TestHandoffMovesABackgroundTaskWaitingAtAUsageLimit(t *testing.T) {
	url, limited, taskRequests := backgroundTaskModel(t)
	rig := newClientTestRigWithModel(t, url)
	setShortStateDir(t)
	main, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	successor := newAppServer(t.Context(), rig.sdk, "test")
	t.Cleanup(func() { successor.shutdownAll(reasonOther) })
	serveUnix(t, main, successor.handler())

	old := rig.server
	id := rig.newSession(t)
	ls := old.get(id)
	suppressAutoName(ls.agent)
	var mu sync.Mutex
	var waits []time.Time
	stub := waitForUsageLimit
	t.Cleanup(func() { waitForUsageLimit = stub })
	waitForUsageLimit = func(_ context.Context, at time.Time, keepWaiting func() bool) error {
		mu.Lock()
		waits = append(waits, at)
		first := len(waits) == 1
		mu.Unlock()
		if first {
			testwait.Within(t, 10*time.Second, "the handoff to end the task's wait", func() bool { return !keepWaiting() })
		} else {
			limited.Store(false)
		}
		return nil
	}

	sent, err := old.sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "delegate a build check"}, false)
	require.NoError(t, err)
	testwait.Within(t, 10*time.Second, "the turn to end with its task waiting at the limit", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return endOfTurn(ls, sent.TurnId) != nil && len(waits) == 1
	})
	children := ls.agent.liveSubagents()
	require.Len(t, children, 1)
	task := children[0].taskId

	h := &daemonHandoff{mainSocket: main}
	old.handoff.Store(h)
	testwait.Within(t, 10*time.Second, "the session to move", func() bool {
		old.releaseSettled(t.Context(), h)
		return old.get(id) == nil
	})
	var moved *liveSession
	testwait.Within(t, 10*time.Second, "the successor to adopt the session", func() bool {
		moved = successor.get(id)
		return moved != nil
	})
	testwait.Within(t, 10*time.Second, "the task's result to reach the session", func() bool { return len(backgroundReports(moved.agent)) > 0 })

	mu.Lock()
	require.Len(t, waits, 2, "the successor did not wait on")
	require.True(t, waits[1].Equal(waits[0]), "the successor waited until %v, want the old daemon's %v", waits[1], waits[0])
	mu.Unlock()
	reports := backgroundReports(moved.agent)
	require.Len(t, reports, 1, "the task reported %d times", len(reports))
	require.Contains(t, reports[0], "[Background subagent "+task+" (Check the build) completed")
	require.Contains(t, reports[0], "the build passes")
	requests := taskRequests()
	require.Len(t, requests, 2, "want the request the limit refused, then one from the successor after the wait")
	require.Contains(t, requests[1], "check the build")
	_, saved, _, err := LoadSession(SubagentSessionId(id, task))
	require.NoError(t, err)
	require.Equal(t, 1, promptCountIn(saved, "check the build"), "the move lost or repeated the task's prompt")
}

// A background task on Claude Code waiting out its account's usage limit moves with its session too: the successor
// waits on until the same reset, then goes on with the task's conversation and delivers its result to the session.
func TestHandoffMovesABackgroundClaudeTaskWaitingAtAUsageLimit(t *testing.T) {
	rig := newClientTestRig(t)
	setShortStateDir(t)
	main, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	installClaudeTestBinary(t)
	_, err = claudecode.CreateAccountConfig(t.Context(), "work")
	require.NoError(t, err)
	successor := newAppServer(t.Context(), rig.sdk, "test")
	t.Cleanup(func() { successor.shutdownAll(reasonOther) })
	serveUnix(t, main, successor.handler())

	old := rig.server
	ls, err := old.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet", ClaudeAccount: "work", PermissionMode: "bypass-permissions"}, false, false)
	require.NoError(t, err)
	suppressAutoName(ls.agent)
	t.Setenv("PW_DELEGATED_USAGE_HELPER", "1")
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Task","input":{"description":"Check the build","prompt":"check the build","background":true}}]`)
	t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(t.TempDir(), "task-once"))
	exchanges := filepath.Join(t.TempDir(), "exchanges.jsonl")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchanges)
	var mu sync.Mutex
	var waits []time.Time
	reset := make(chan struct{})
	stub := waitForUsageLimit
	t.Cleanup(func() { waitForUsageLimit = stub })
	waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
		mu.Lock()
		waits = append(waits, at)
		first := len(waits) == 1
		mu.Unlock()
		if first {
			testwait.Within(t, 10*time.Second, "the handoff to end the task's wait", func() bool { return !keepWaiting() })
			return nil
		}
		select {
		case <-reset:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	sent, err := old.sendMessage(t.Context(), ls.id, serverapi.MessageRequest{Text: "delegate a build check"}, false)
	require.NoError(t, err)
	testwait.Within(t, 15*time.Second, "the turn to end with its task waiting at the limit", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return endOfTurn(ls, sent.TurnId) != nil && len(waits) == 1
	})
	children := ls.agent.liveSubagents()
	require.Len(t, children, 1)
	task := children[0].taskId

	h := &daemonHandoff{mainSocket: main}
	old.handoff.Store(h)
	testwait.Within(t, 10*time.Second, "the session to move", func() bool {
		old.releaseSettled(t.Context(), h)
		return old.get(ls.id) == nil
	})
	var moved *liveSession
	testwait.Within(t, 10*time.Second, "the successor to adopt the session", func() bool {
		moved = successor.get(ls.id)
		return moved != nil
	})
	testwait.Within(t, 10*time.Second, "the successor to wait on", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(waits) == 2
	})
	t.Setenv("PW_DELEGATED_USAGE_HELPER", "")
	close(reset)
	testwait.Within(t, 15*time.Second, "the task's result to reach the session", func() bool { return len(backgroundReports(moved.agent)) > 0 })

	mu.Lock()
	require.True(t, waits[1].Equal(waits[0]), "the successor waited until %v, want the old daemon's %v", waits[1], waits[0])
	mu.Unlock()
	reports := backgroundReports(moved.agent)
	require.Len(t, reports, 1, "the task reported %d times", len(reports))
	require.Contains(t, reports[0], "[Background subagent "+task+" (Check the build) completed")
	require.True(t, slices.ContainsFunc(exchangeLog(t, exchanges), func(line string) bool {
		return strings.Contains(line, "PW waited for the Claude usage limit to reset")
	}), "the task did not go on after the wait")
	_, saved, _, err := LoadSession(SubagentSessionId(ls.id, task))
	require.NoError(t, err)
	require.Equal(t, 1, promptCountIn(saved, "check the build"), "the move lost or repeated the task's prompt")
}

// A background task that ended its wait for a handoff that then fell through waits on in the daemon that kept its
// session, until the same reset, and delivers its result there.
func TestBackgroundTaskWaitResumesWhereAnAbandonedHandoffLeftIt(t *testing.T) {
	ls, waits, taskRequests := taskWaitingAtALimit(t, nil)
	ls.handOffLimitWait()
	awaitFiledTaskWait(t, ls)
	require.Empty(t, backgroundReports(ls.agent), "a task whose wait moved reported")

	// The successor exited, so this daemon serves the session again.
	ls.server.handoff.Store(nil)
	ls.keepLimitWait()
	testwait.Within(t, 10*time.Second, "the task's result to reach the session", func() bool { return len(backgroundReports(ls.agent)) > 0 })
	at := waits()
	require.Len(t, at, 2, "the task did not wait on")
	require.True(t, at[1].Equal(at[0]), "the task waited on until %v, want %v", at[1], at[0])
	reports := backgroundReports(ls.agent)
	require.Len(t, reports, 1, "the task reported %d times", len(reports))
	require.Contains(t, reports[0], "the build passes")
	require.Len(t, taskRequests(), 2, "want the request the limit refused, then one after the wait")
	require.Empty(t, ls.agent.handedOffTaskWaits())
}

func TestHandoffFiledTaskSurvivesIdleEviction(t *testing.T) {
	ls, _, _ := taskWaitingAtALimit(t, nil)
	ls.handOffLimitWait()
	awaitFiledTaskWait(t, ls)
	ls.server.evictIfIdle(ls, time.Now().Add(2*sessionIdleTimeout))
	require.Same(t, ls, ls.server.get(ls.id))
	require.Equal(t, serverapi.SessionStatusRunning, ls.status())
	require.True(t, ls.handoffMovable())
}

func TestHandoffStopsAWaitingTask(t *testing.T) {
	for _, stop := range []string{"one", "all", "TaskStop", "winding down", "about to resume"} {
		t.Run(stop, func(t *testing.T) {
			ls, _, _ := taskWaitingAtALimit(t, func(ls *liveSession) {
				if stop == "winding down" {
					ls.agent.StopAllSubagents()
				}
			})
			root := ls.agent
			id := root.liveSubagents()[0].taskId
			ls.handOffLimitWait()
			if stop == "winding down" {
				testwait.Within(t, 10*time.Second, "the stopped task to end", func() bool { return root.pendingBackgroundAgents() == 0 })
			} else {
				awaitFiledTaskWait(t, ls)
			}
			switch stop {
			case "one":
				root.StopSubagent(id)
			case "all":
				root.StopAllSubagents()
			case "TaskStop":
				require.Contains(t, root.stopTaskForModel(id), "Stopped "+id)
			case "about to resume":
				waits, epoch := root.takeTaskWaits()
				root.StopSubagent(id)
				root.resumeTaskWaits(ls.ctx, waits, epoch)
			}
			require.Empty(t, root.handedOffTaskWaits())
			require.Zero(t, root.pendingBackgroundAgents())
			require.False(t, root.PendingSubagentWork())
		})
	}
}

func TestHandoffFollowUpDirectsTheFiledTask(t *testing.T) {
	ls, _, requests := taskWaitingAtALimit(t, nil)
	ls.handOffLimitWait()
	awaitFiledTaskWait(t, ls)
	id := ls.agent.liveSubagents()[0].taskId
	out, detached, err := ls.agent.runSubagent(t.Context(), SubagentRequest{ID: id, Background: true, Resume: true, Prompt: "check the tests too"})
	require.NoError(t, err)
	require.False(t, detached, "follow-up launched a second run: %s", out)
	require.Contains(t, out, "course correction")
	require.False(t, ls.handoffMovable())
	ls.keepHandedOffWaits()
	testwait.Within(t, 10*time.Second, "the directed task to report", func() bool { return len(backgroundReports(ls.agent)) > 0 })
	require.Contains(t, requests()[1], "check the tests too")
	require.Len(t, backgroundReports(ls.agent), 1)
}

func TestHandoffKeepsTaskWhenSuccessorMissesItsWait(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusNoContent} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			ls, _, requests := taskWaitingAtALimit(t, nil)
			ls.handOffLimitWait()
			awaitFiledTaskWait(t, ls)
			setShortStateDir(t)
			socket, err := DaemonSocketPath()
			require.NoError(t, err)
			// An older daemon on the same socket accepts the record but ignores unknown fields.
			serveUnix(t, socket, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
			h := &daemonHandoff{mainSocket: socket}
			ls.server.handoff.Store(h)
			ls.server.releaseForHandoff(t.Context(), h, ls)
			require.Same(t, ls, ls.server.get(ls.id))
			testwait.Within(t, 10*time.Second, "the old daemon to finish the task", func() bool { return len(backgroundReports(ls.agent)) > 0 })
			require.Len(t, requests(), 2)
		})
	}
}

// A main turn that starts after a background task ended its wait for a handoff keeps the session on the daemon handing
// over, so the task waits on there, though not at once: a main turn ending its own handed-off wait is at work briefly too.
func TestBackgroundTaskWaitResumesWhileTheSessionCannotMove(t *testing.T) {
	setHoldGrace(t, 100*time.Millisecond)
	ls, waits, taskRequests := taskWaitingAtALimit(t, nil)
	ls.handOffLimitWait()
	awaitFiledTaskWait(t, ls)

	setTurnActive(ls, true)
	defer setTurnActive(ls, false)
	ls.handOffLimitWait()
	require.Len(t, ls.agent.handedOffTaskWaits(), 1, "a main turn at work for a moment took the task's wait back")
	testwait.Within(t, 10*time.Second, "the task to wait on beside the main turn", func() bool {
		ls.handOffLimitWait()
		return len(taskRequests()) == 2
	})
	at := waits()
	require.Len(t, at, 2, "the task did not wait on")
	require.True(t, at[1].Equal(at[0]), "the task waited on until %v, want %v", at[1], at[0])
	require.Empty(t, ls.agent.handedOffTaskWaits(), "the wait stayed filed for a session that cannot move")
}

// A task's wait that ended for a handoff waits on here once another task keeps the session here by going back to work
// rather than handing its own wait over.
func TestBackgroundTaskWaitResumesBesideATaskAtWork(t *testing.T) {
	setHoldGrace(t, 100*time.Millisecond)
	ls, waits, taskRequests := taskWaitingAtALimit(t, nil)
	ls.handOffLimitWait()
	awaitFiledTaskWait(t, ls)

	fakeBackgroundTask(t, ls.agent, "task-working")
	ls.handOffLimitWait()
	require.Len(t, ls.agent.handedOffTaskWaits(), 1, "a task at work for a moment took the wait back")
	testwait.Within(t, 10*time.Second, "the task to wait on beside the task at work", func() bool {
		ls.handOffLimitWait()
		return len(taskRequests()) == 2
	})
	at := waits()
	require.Len(t, at, 2, "the task did not wait on")
	require.True(t, at[1].Equal(at[0]), "the task waited on until %v, want %v", at[1], at[0])
	require.Empty(t, ls.agent.handedOffTaskWaits(), "the wait stayed filed beside a task at work")
}

// The main turn's wait, ended for a handoff beside a waiting task, waits on here once that task keeps the session here
// by going back to work.
func TestUsageLimitWaitResumesBesideATaskAtWork(t *testing.T) {
	setHoldGrace(t, 100*time.Millisecond)
	url, limited, requests := usageLimitedModel(t)
	rig := newClientTestRigWithModel(t, url)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	suppressAutoName(ls.agent)
	rig.server.handoff.Store(&daemonHandoff{mainSocket: filepath.Join(t.TempDir(), "unused.sock")})
	waits := stubUsageLimitWait(t)
	stub := waitForUsageLimit
	waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
		if len(waits.at) == 0 {
			awaitShownWait(t, ls)
			ls.handOffLimitWait()
			testwait.Within(t, 10*time.Second, "the handoff to end the turn's wait", func() bool { return !keepWaiting() })
		} else {
			limited.Store(false)
		}
		return stub(ctx, at, keepWaiting)
	}

	sent, err := rig.server.sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "summarize the build log"}, false)
	require.NoError(t, err)
	testwait.Within(t, 10*time.Second, "the waiting turn to end", func() bool { return endOfTurn(ls, sent.TurnId) != nil })
	require.NotNil(t, ls.agent.handedOffWait.Load(), "the turn did not hand its wait over")

	fakeBackgroundTask(t, ls.agent, "task-working")
	ls.handOffLimitWait()
	require.NotNil(t, ls.agent.handedOffWait.Load(), "a task at work for a moment took the turn's wait back")
	var resumed *serverapi.StreamEvent
	testwait.Within(t, 10*time.Second, "the turn's wait to go on beside the task at work", func() bool {
		ls.handOffLimitWait()
		resumed = endOfTurn(ls, "!"+sent.TurnId)
		return resumed != nil
	})
	require.Equal(t, "done", resumed.Type, "the resumed turn ended with %q", resumed.Content)
	require.Len(t, waits.at, 2, "the turn did not wait on")
	require.True(t, waits.at[1].Equal(waits.at[0]), "the turn waited on until %v, want %v", waits.at[1], waits.at[0])
	require.Len(t, requests(), 2, "want the request the limit refused, then one after the wait")
}

// Direction that reaches a background task as its wait ends for a handoff lives only in this daemon, so the task waits
// on here rather than move without it, and goes on with it once the limit resets.
func TestDirectionToATaskEndingItsWaitKeepsTheTaskHere(t *testing.T) {
	var delivered atomic.Bool
	ls, waits, taskRequests := taskWaitingAtALimit(t, func(ls *liveSession) {
		_, ok := ls.agent.DirectSubagent(ls.agent.liveSubagents()[0].taskId, "check the tests too")
		delivered.Store(ok)
	})
	ls.handOffLimitWait()
	testwait.Within(t, 10*time.Second, "the task's result to reach the session", func() bool { return len(backgroundReports(ls.agent)) > 0 })

	require.True(t, delivered.Load(), "the direction was not taken while the task's turn ran")
	require.Empty(t, ls.agent.handedOffTaskWaits(), "the task kept its wait for the handoff with direction only this daemon holds")
	at := waits()
	require.Len(t, at, 2, "the task did not wait on")
	require.True(t, at[1].Equal(at[0]), "the task waited on until %v, want %v", at[1], at[0])
	require.True(t, slices.ContainsFunc(taskRequests()[1:], func(body string) bool { return strings.Contains(body, "check the tests too") }), "the task went on without its direction")
	require.Len(t, backgroundReports(ls.agent), 1)
}

// A wait taken to resume as the conversation is cleared belongs to no task of the new one, so it reports nothing there.
func TestATaskWaitFromAClearedConversationReportsNothing(t *testing.T) {
	ls, _, _ := taskWaitingAtALimit(t, nil)
	ls.handOffLimitWait()
	awaitFiledTaskWait(t, ls)

	waits, epoch := ls.agent.takeTaskWaits()
	ls.agent.ClearSubagents(t.Context())
	ls.agent.resumeTaskWaits(ls.ctx, waits, epoch)
	require.False(t, ls.agent.PendingSubagentWork(), "a cleared conversation's task reported into the new one")
	require.Zero(t, ls.agent.pendingBackgroundAgents())
}

// A foreground task send now moved to the background keeps the wait it ends for a handoff, as a background task does,
// though it wrote something earlier in its turn, rather than reporting that text as its result.
func TestHandoffKeepsTheWaitOfATaskSendNowMoved(t *testing.T) {
	var mu sync.Mutex
	var taskRequests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			_, _ = io.WriteString(w, `{"input_tokens":10}`)
			return
		}
		data, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(data), "You are a subagent handling one delegated task.") {
			streamModelText(w, "noted")
			_, _ = io.WriteString(w, modelStreamEnd)
			return
		}
		mu.Lock()
		taskRequests++
		first := taskRequests == 1
		mu.Unlock()
		if !first {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write(codexUsageLimit.Body)
			return
		}
		streamModelText(w, "Looking for the build log first.")
		call := map[string]any{"index": 0, "id": "look", "type": "function", "function": map[string]string{"name": "GlobSearch", "arguments": `{"pattern":"*.log"}`}}
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{call}}}}})
		_, _ = io.WriteString(w, "data: "+string(chunk)+"\n\n"+modelStreamEnd)
	}))
	t.Cleanup(srv.Close)
	rig := newClientTestRigWithModel(t, srv.URL)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	suppressAutoName(ls.agent)
	rig.server.handoff.Store(&daemonHandoff{mainSocket: filepath.Join(t.TempDir(), "unused.sock")})
	stub := waitForUsageLimit
	t.Cleanup(func() { waitForUsageLimit = stub })
	waitForUsageLimit = func(_ context.Context, _ time.Time, keepWaiting func() bool) error {
		testwait.Within(t, 10*time.Second, "the handoff to end the task's wait", func() bool { return !keepWaiting() })
		return nil
	}

	root := ls.agent
	req := SubagentRequest{ID: mintSubagentId(), Description: "Check the build", Prompt: "check the build", rootSessionId: root.sessionId, epoch: root.currentSubagentEpoch(), resultRemote: new(bool)}
	moved := make(chan struct{})
	close(moved)
	_, backgrounded, err := root.runMovableSubagent(t.Context(), req, root.runSubagentBlocking, moved)
	require.NoError(t, err)
	require.True(t, backgrounded, "the task did not move to the background")
	testwait.Within(t, 10*time.Second, "the moved task to wait at the limit", func() bool {
		child := root.subagentById(req.ID)
		return child != nil && child.subagentWaiting.Load()
	})
	ls.handOffLimitWait()
	testwait.Within(t, 10*time.Second, "the moved task's run to end", func() bool {
		return root.readyForHandoff() || root.PendingSubagentWork()
	})

	require.False(t, root.PendingSubagentWork(), "the moved task reported instead of keeping its wait")
	waits := root.handedOffTaskWaits()
	require.Len(t, waits, 1, "the moved task's wait was not kept for the successor")
	require.Equal(t, req.ID, waits[0].Task)
}

// A task's wait keeps when the task began, so the result of the run that resumes it, in this daemon or the next,
// reports how long the whole task took rather than how long since the resume.
func TestAResumedTaskWaitReportsTheWholeTask(t *testing.T) {
	before := time.Now()
	ls, _, _ := taskWaitingAtALimit(t, nil)
	ls.handOffLimitWait()
	awaitFiledTaskWait(t, ls)
	kept, epoch := ls.agent.takeTaskWaits()
	require.False(t, kept[0].Started.Before(before) || kept[0].Started.After(time.Now()), "the wait kept %v as the task's start, delegated after %v", kept[0].Started, before)

	kept[0].Started = time.Now().Add(-3 * time.Hour)
	ls.agent.resumeTaskWaits(ls.ctx, kept, epoch)
	testwait.Within(t, 10*time.Second, "the task's result to reach the session", func() bool { return len(backgroundReports(ls.agent)) > 0 })
	require.Contains(t, backgroundReports(ls.agent)[0], "(Check the build) completed after 3h0m")
}

// A subagent's handoff flag holds only for the wait it was set on: one the daemon set as that wait ended on its own
// doesn't end the wait of a later turn on it, which nothing would resume, such as a turn the user prompts on it.
func TestAHandoffFlagLeftOnASubagentDoesNotEndItsNextTurnsWait(t *testing.T) {
	url, limited, taskRequests := backgroundTaskModel(t)
	limited.Store(false)
	rig := newClientTestRigWithModel(t, url)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	suppressAutoName(ls.agent)
	rig.server.handoff.Store(&daemonHandoff{mainSocket: filepath.Join(t.TempDir(), "unused.sock")})
	_, err := rig.server.sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "delegate a build check"}, false)
	require.NoError(t, err)
	testwait.Within(t, 10*time.Second, "the task's result to reach the session", func() bool {
		return len(backgroundReports(ls.agent)) == 1 && !ls.agent.busy()
	})
	children := ls.agent.liveSubagents()
	require.Len(t, children, 1)
	child := children[0]

	limited.Store(true)
	child.limitWaitHandoff.Store(true)
	var waits atomic.Int32
	stub := waitForUsageLimit
	t.Cleanup(func() { waitForUsageLimit = stub })
	waitForUsageLimit = func(context.Context, time.Time, func() bool) error {
		waits.Add(1)
		limited.Store(false)
		return nil
	}
	turnId, err := ls.submitChildTurn(child.taskId, "check it again", nil, nil, false)
	require.NoError(t, err)
	testwait.Within(t, 10*time.Second, "the prompted turn to end", func() bool {
		return slices.ContainsFunc(sessionEvents(ls), func(ev serverapi.StreamEvent) bool {
			return ev.Id == child.taskId && ev.TurnId == turnId && (ev.Type == "done" || ev.Type == "error")
		})
	})
	require.Equal(t, int32(1), waits.Load(), "the prompted turn did not wait out the limit")
	require.Len(t, taskRequests(), 3, "want the task's request, then the prompted turn's refused one and one after the wait")
}

// The daemon handing over ends the waits of background tasks only while waiting is all they and the main turn do:
// a task at work, or a main turn at work, keeps every wait, and the session, where it is.
func TestHandoffEndsBackgroundTaskWaitsOnlyWhenNothingElseRuns(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll(reasonOther) })
	ls := hostedSession(t, s)
	root := ls.agent
	waiting, working := fakeBackgroundTask(t, root, "task-waiting"), fakeBackgroundTask(t, root, "task-working")
	waiting.subagentWaiting.Store(true)
	ended := func() bool { return waiting.limitWaitHandoff.Load() || working.limitWaitHandoff.Load() }

	ls.handOffLimitWait()
	require.False(t, ended(), "the handoff ended a wait beside a task at work")

	working.subagentWaiting.Store(true)
	setTurnActive(ls, true)
	ls.handOffLimitWait()
	require.False(t, ended(), "the handoff ended a task's wait beside a main turn at work")

	setTurnActive(ls, false)
	ls.handOffLimitWait()
	require.True(t, waiting.limitWaitHandoff.Load() && working.limitWaitHandoff.Load(), "the handoff left the waits of tasks doing nothing else")
	require.False(t, root.limitWaitHandoff.Load(), "the handoff ended a main turn that was not waiting")
}

// A turn the user prompted on a task's subagent is not the task's to move, so the handoff leaves its wait, and the
// session, where they are.
func TestHandoffLeavesTheWaitOfATurnPromptedOnATask(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll(reasonOther) })
	ls := hostedSession(t, s)
	child := fakeBackgroundTask(t, ls.agent, "task-prompted")
	child.subagentWaiting.Store(true)
	ls.agent.beginPromptedTurn("task-prompted", func() {})

	ls.handOffLimitWait()
	require.False(t, child.limitWaitHandoff.Load(), "the handoff ended the wait of a turn the user prompted")
}

// A successor that predates the waits background tasks hand over would drop them, so a handoff to it ends neither a
// waiting task's wait nor the main turn's beside it, and the session waits on here as it did before.
func TestHandoffToAnOlderSuccessorLeavesBackgroundTaskWaits(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll(reasonOther) })
	ls := hostedSession(t, s)
	s.handoff.Store(&daemonHandoff{keepsTaskWaits: true})
	waiting := fakeBackgroundTask(t, ls.agent, "task-waiting")
	waiting.subagentWaiting.Store(true)
	ls.mu.Lock()
	ls.turnActive, ls.waitingForUsageLimit = true, true
	ls.mu.Unlock()
	defer setTurnActive(ls, false)

	ls.handOffLimitWait()
	require.False(t, waiting.limitWaitHandoff.Load(), "the handoff ended a task's wait its successor would drop")
	require.False(t, ls.agent.limitWaitHandoff.Load(), "the handoff ended the main turn's wait beside a task that stays")
}

func TestDaemonStopStopsCommandsThoughTheDaemonIsSlowToExit(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	wait := daemonExitWait
	daemonExitWait = 200 * time.Millisecond
	t.Cleanup(func() { daemonExitWait = wait })
	main, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /v1/status", daemonReporting(4242, currentHostname()))
	mux.HandleFunc("POST /v1/shutdown", func(http.ResponseWriter, *http.Request) {})
	serveUnix(t, main, mux)
	root, err := savedCommandsPath(NewSessionId())
	require.NoError(t, err)
	folder := filepath.Join(root, "bash-1")
	startSavedCommand(t, folder, "sleep 300")

	_, err = stopDaemon(t.Context())
	require.ErrorContains(t, err, "has not finished tearing its sessions down")
	require.False(t, foundCommand{folder: folder}.running(), "a slow daemon kept `daemon stop` from stopping the command")
}

func TestHandoffToAnOlderSuccessorKeepsARunningCommand(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll(reasonOther) })
	ls := hostedSession(t, s)
	task := startBackgroundShell(t, ls, "sleep 300")
	h := &daemonHandoff{mainSocket: filepath.Join(t.TempDir(), "unused.sock"), keepsCommands: true}
	s.handoff.Store(h)
	require.True(t, s.releaseSettled(t.Context(), h))
	require.Same(t, ls, s.get(ls.id), "a session moved to a daemon that can't show, stop or report its command")

	ls.agent.StopShell(task.id)
	require.False(t, s.releaseSettled(t.Context(), h))
}

func TestAHandoffThatDoesNotSayWhoDroveTheSessionReadsAsRemote(t *testing.T) {
	setTestHome(t)
	s, srv := newTestServer(t)
	for _, local := range []bool{false, true} {
		id := NewSessionId()
		record := handedOverSession{Mode: "auto", LastLocal: local}
		require.Equal(t, http.StatusNoContent, postHandoff(t, srv.URL+"/v1/sessions/"+id+"/handoff", record, http.Header{daemonForwardedHeader: {"1"}}))
		prev, ok := s.peekUnload(id)
		require.True(t, ok)
		require.Equal(t, !local, prev.lastRemote)
	}
}

// The daemon handing over asks its successor whether it goes on with background tasks' waits: this build does, and
// one that predates them says nothing of them.
func TestSuccessorSaysWhetherItTakesTaskWaits(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	current, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	successor := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { successor.shutdownAll(reasonOther) })
	serveUnix(t, current, successor.handler())
	older := filepath.Join(filepath.Dir(current), "older.sock")
	serveUnix(t, older, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(serverapi.Status{ProtocolVersion: serverapi.ProtocolVersion})
	}))

	require.True(t, successorTakesCommands(t.Context(), current), "this build's daemon did not say it takes running commands")
	require.False(t, successorTakesCommands(t.Context(), older), "a daemon that says nothing of commands read as taking them")
	require.True(t, successorTakesTaskWaits(t.Context(), current), "this build's daemon did not say it takes task waits")
	require.False(t, successorTakesTaskWaits(t.Context(), older), "a daemon that says nothing of task waits read as taking them")
	require.False(t, successorTakesTaskWaits(t.Context(), filepath.Join(filepath.Dir(current), "gone.sock")), "a daemon that did not answer read as taking task waits")
}

// A window's feed redials to the successor, which doesn't adopt the session,
// so the successor adopts every session a window is open on: otherwise the
// window's commands and settings find it not live.
func TestHandoffMovesASessionWithAWindowOpenToTheSuccessor(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	main, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	type call struct {
		id, action string
		leased     bool
	}
	calls := make(chan call, 8)
	serveUnix(t, main, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/")
		_, leased := ReadSessionLease(id)
		calls <- call{id: id, action: action, leased: leased}
		w.WriteHeader(http.StatusNoContent)
	}))

	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll(reasonOther) })
	watched := hostedSession(t, s)
	unwatched := hostedSession(t, s)
	_, _, unwatch := s.watchSession(watched.id, 0)
	defer unwatch()
	h := &daemonHandoff{mainSocket: main}
	s.handoff.Store(h)
	if s.releaseSettled(t.Context(), h) {
		t.Fatal("an idle session stayed on the daemon handing over")
	}

	got := map[string][]call{}
	for len(calls) > 0 {
		c := <-calls
		got[c.id] = append(got[c.id], c)
	}
	if c := got[watched.id]; len(c) != 2 || c[0].action != "handoff" || !c[0].leased || c[1].action != "adopt" || c[1].leased {
		t.Fatalf("the session a window is open on sent %+v, want its record with the lease held, then an adoption once it is free", c)
	}
	if c := got[unwatched.id]; len(c) != 1 || c[0].action != "handoff" {
		t.Fatalf("the session nothing uses sent %+v, want only its record", c)
	}
}

// The updated daemon sends a session the old one still runs to it, websockets
// included, and lists it as the old one sees it rather than live elsewhere,
// even when the machine was renamed after the old one took the session.
func TestSuccessorForwardsSessionsTheOldDaemonRuns(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "this-machine", "MacBook-Pro-2.local")
	ttl := peerRowsTTL
	peerRowsTTL = time.Hour
	t.Cleanup(func() { peerRowsTTL = ttl })
	id := NewSessionId()
	seedSession(t, id, "hello")
	old := os.Getppid()
	holdLease(t, id, old)
	renameHost(t, "unknown0123456789ab.lan.example")
	socket, err := peerSocketPath(old)
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	var reached, listed atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		listed.Add(1)
		_ = json.NewEncoder(w).Encode([]serverapi.Session{{Id: id, Status: serverapi.SessionStatusRunning}})
	})
	mux.HandleFunc("GET /v1/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		_, _ = io.WriteString(w, r.Header.Get(daemonForwardedHeader))
	})
	changed := make(chan struct{})
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		<-changed
		_ = conn.WriteJSON(serverapi.SessionsChangedEvent{Ids: []string{id}})
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("GET /v1/sessions/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteJSON(serverapi.StreamEvent{Seq: 7, Type: "notice", Content: "from the old daemon"})
	})
	serveUnix(t, socket, mux)

	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)
	list, unlist := s.lists.subscribe(false, false)
	defer unlist()
	s.followPeerLists(t.Context())

	if body := getBody(t, srv.URL+"/v1/sessions/"+id, nil); reached.Load() != 1 || body != "1" {
		t.Fatalf("detail reached the old daemon %d time(s), forwarded header %q", reached.Load(), body)
	}
	getBody(t, srv.URL+"/v1/sessions/"+id, http.Header{daemonForwardedHeader: {"1"}})
	if reached.Load() != 1 {
		t.Fatal("a request another daemon forwarded was forwarded again")
	}

	conn, resp, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/sessions/"+id+"/events", nil)
	if resp != nil {
		resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	var ev serverapi.StreamEvent
	err = conn.ReadJSON(&ev)
	conn.Close()
	if err != nil || ev.Content != "from the old daemon" {
		t.Fatalf("feed event = %+v, %v", ev, err)
	}

	var rows []serverapi.Session
	err = json.Unmarshal([]byte(getBody(t, srv.URL+"/v1/sessions", nil)), &rows)
	if err != nil || len(rows) != 1 || rows[0].Status != serverapi.SessionStatusRunning {
		t.Fatalf("listing = %+v, %v; want the old daemon's running row", rows, err)
	}
	getBody(t, srv.URL+"/v1/sessions", nil)
	if n := listed.Load(); n != 1 {
		t.Fatalf("two listings a moment apart read the old daemon's %d times, want once", n)
	}
	close(changed)
	select {
	case <-list.wake:
	case <-time.After(10 * time.Second):
		t.Fatal("the old daemon's list change never reached this daemon's subscribers")
	}
	getBody(t, srv.URL+"/v1/sessions", nil)
	if n := listed.Load(); n != 2 {
		t.Fatalf("a listing after the old daemon reported a change did not read it again (%d reads)", n)
	}
}

// A daemon an older build started names its peer socket and its leases by the
// hostname alone. Updated over, it still gets the requests for its sessions.
func TestSuccessorForwardsSessionsAnOlderBuildRuns(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "mac-0123456789ab", "MacBook-Pro-2.local")
	id := NewSessionId()
	seedSession(t, id, "hello")
	old := os.Getppid()
	holdLeaseAs(t, id, SessionLease{Host: "MacBook-Pro-2.local", Pid: old})
	socket, err := peerSocketPathFor("MacBook-Pro-2.local", old)
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	serveUnix(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "the old daemon")
	}))

	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)
	if body := getBody(t, srv.URL+"/v1/sessions/"+id, nil); body != "the old daemon" {
		t.Fatalf("detail answered %q, want the older build's daemon", body)
	}
}

// An older build's daemon runs a remote ! command whatever the owner's setting says, so its successor applies the
// setting before forwarding one there.
func TestRemoteShellOffHoldsWhatAnOlderBuildsDaemonRuns(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "mac-0123456789ab", "MacBook-Pro-2.local")
	id := NewSessionId()
	seedSession(t, id, "hello")
	old := os.Getppid()
	holdLeaseAs(t, id, SessionLease{Host: "MacBook-Pro-2.local", Pid: old})
	socket, err := peerSocketPathFor("MacBook-Pro-2.local", old)
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	var ran atomic.Int32
	serveUnix(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ran.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"output":"ran"}`)
	}))

	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)
	status, body := postShell(t, srv.URL, id, "touch remote", true)
	if status != http.StatusForbidden || !strings.Contains(body, `"code":"`+string(problems.RemoteShellOff.Code)+`"`) || ran.Load() != 0 {
		t.Fatalf("remote shell with the setting off: %d %s, and the older daemon got it %d times", status, body, ran.Load())
	}
	if status, body := postShell(t, srv.URL, id, "touch local", false); status != http.StatusOK || ran.Load() != 1 {
		t.Fatalf("the terminal's ! wasn't forwarded: %d %s", status, body)
	}
	noSaveErr(t, settings.SaveCodeRemoteShell(true))
	if status, body := postShell(t, srv.URL, id, "touch remote", true); status != http.StatusOK || ran.Load() != 2 {
		t.Fatalf("remote shell with the setting on wasn't forwarded: %d %s", status, body)
	}
}

// A daemon answers some requests without reading the body. The daemon that
// forwarded one passes that answer on, even when it is still writing the body
// as the answer arrives.
func TestForwardedRequestKeepsAnAnswerThatLeavesTheBodyUnread(t *testing.T) {
	for _, tt := range []struct {
		name, route, user string
		status            int
		body              string
	}{
		{"remote control is off", "/messages", "someone", http.StatusForbidden, `"code":"` + string(problems.RemoteControlOff.Code) + `"`},
		{"an older build lacks the route", "/newer-route", "", http.StatusNotFound, "404 page not found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setTestHome(t)
			setShortStateDir(t)
			id := NewSessionId()
			seedSession(t, id, "hello")
			holdLease(t, id, os.Getppid())
			socket, err := peerSocketPath(os.Getppid())
			if err != nil {
				t.Skipf("socket path unusable in this environment: %v", err)
			}
			running := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test").handler()
			var reached atomic.Int32
			serveUnix(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached.Add(1)
				running.ServeHTTP(w, r)
			}))

			// The answer is taken in only after the body is written, and not at all once that failed.
			wrote, answered := make(chan error, 1), make(chan struct{})
			limit, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			ctx := httptrace.WithClientTrace(limit, &httptrace.ClientTrace{
				WroteRequest: func(info httptrace.WroteRequestInfo) { wrote <- info.Err },
				GotFirstResponseByte: func() {
					if <-wrote != nil {
						<-answered
					}
				},
			})
			// More than a Unix socket holds, so the write ends only when the other daemon reads it or closes the
			// connection, and less than the 256 KiB net/http reads for a handler that left it.
			body := strings.NewReader(strings.Repeat("a", 255<<10))
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/sessions/"+id+tt.route, body)
			if tt.user != "" {
				req.Header.Set(serverapi.UserHeader, tt.user)
			}
			resp := httptest.NewRecorder()
			newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test").handler().ServeHTTP(resp, req)
			close(answered)
			require.Equal(t, tt.status, resp.Code, resp.Body)
			require.Contains(t, resp.Body.String(), tt.body)
			require.EqualValues(t, 1, reached.Load())
		})
	}
}

// A forwarded request leaves no connection open between the two daemons.
func TestForwardedRequestClosesItsConnection(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	socket, err := peerSocketPath(os.Getppid())
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(socket), 0o700))
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	var closed atomic.Bool
	server := unixServer{&http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "answered") }),
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed {
				closed.Store(true)
			}
		},
	}, ln}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })

	resp := httptest.NewRecorder()
	forwardToDaemon(socket, resp, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/status", nil))
	require.Equal(t, "answered", resp.Body.String())
	testwait.Within(t, 5*time.Second, "the forwarded request's connection to close", closed.Load)
}

// The daemon handing over serves only its own sessions and the requests its
// successor forwards it; anything else goes to the successor.
func TestHandingOverDaemonSendsTheRestToItsSuccessor(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	main, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	var reached atomic.Int32
	serveUnix(t, main, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		_, _ = io.WriteString(w, "successor "+r.Header.Get(daemonForwardedHeader))
	}))

	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll(reasonOther) })
	hosted := hostedSession(t, s)
	s.handoff.Store(&daemonHandoff{mainSocket: main})
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)

	get := func(path string, forwarded bool) string {
		t.Helper()
		if forwarded {
			return getBody(t, srv.URL+path, http.Header{daemonForwardedHeader: {"1"}})
		}
		return getBody(t, srv.URL+path, nil)
	}
	if got := get("/v1/status", false); got != "successor 1" {
		t.Fatalf("status answered %q, want the successor's", got)
	}
	if got := get("/v1/sessions/"+NewSessionId(), true); got != "successor 1" {
		t.Fatalf("a session this daemon released answered %q, want the successor's", got)
	}
	before := reached.Load()
	get("/v1/sessions/"+hosted.id, false)
	get("/v1/sessions", true)
	if reached.Load() != before {
		t.Fatal("a hosted session or a forwarded listing went to the successor")
	}
}

// The flag is shared with the descriptor the successor inherits. Once it clears,
// Accept waits in the kernel, where Close cannot reach it to finish the handover.
func TestStartingASuccessorLeavesTheListenerNonblocking(t *testing.T) {
	setTestHome(t)
	dir, err := os.MkdirTemp("", "pw")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(dir, "s"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	exe, err := exec.LookPath("true")
	require.NoError(t, err)

	_, err = startSuccessor(t.Context(), exe, ln, nil)
	require.Error(t, err, "true exits without reporting ready")

	raw, err := ln.(*net.UnixListener).SyscallConn()
	require.NoError(t, err)
	var flags int
	var flagsErr error
	require.NoError(t, raw.Control(func(fd uintptr) { flags, flagsErr = unix.FcntlInt(fd, unix.F_GETFL, 0) }))
	require.NoError(t, flagsErr)
	require.NotZero(t, flags&unix.O_NONBLOCK, "the daemon's listener went blocking")
}

// serveUpdatableDaemon serves a daemon in-process on ctx from a copy of this
// test binary, which updateDaemonBinary replaces to start its successor.
func serveUpdatableDaemon(t *testing.T, ctx context.Context) (*appServer, string, <-chan error) {
	t.Helper()
	setHandoffTimings(t)
	socket, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	t.Setenv(handoffTestDaemonEnv, "1")
	exe := filepath.Join(t.TempDir(), "pw")
	copyTestBinary(t, exe)
	// Held open as a daemon holds the executable it runs from: freed, its inode
	// number can go to a later update (ext4 reuses them), which then reads as this build.
	running, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Close() })

	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "old")
	s.execPath = exe
	info, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	s.execInfo = info
	t.Cleanup(func() {
		if _, err := shutdownDaemon(context.WithoutCancel(t.Context())); err != nil {
			t.Logf("stopping the successor: %v", err)
		}
		endDaemonsFrom(t, exe)
		if t.Failed() {
			if path, err := daemonLogPath(); err == nil {
				log, _ := os.ReadFile(path)
				t.Logf("daemon log:\n%s", log)
			}
		}
	})
	ctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	served := make(chan error, 1)
	go func() { served <- s.serve(ctx) }()
	testwait.Within(t, 5*time.Second, "the daemon serves", func() bool { return socketAccepting(t.Context(), socket) })
	return s, socket, served
}

// endDaemonsFrom kills the daemons still running from exe, which only t starts,
// as when a failed test leaves one whose socket is gone. It asks which processes
// run from there now, as another process can have the ID of one that has exited.
func endDaemonsFrom(t *testing.T, exe string) {
	t.Helper()
	list, err := exec.CommandContext(context.WithoutCancel(t.Context()), "ps", "-axww", "-o", "pid=,command=").Output()
	if err != nil {
		t.Logf("looking for daemons still running from %s: %v", exe, err)
		return
	}
	for line := range strings.Lines(string(list)) {
		id, command, _ := strings.Cut(strings.TrimSpace(line), " ")
		pid, err := strconv.Atoi(id)
		if err != nil || !strings.HasPrefix(strings.TrimSpace(command), exe+" ") {
			continue
		}
		t.Logf("killing pid %d, still running from %s: %v", pid, exe, syscall.Kill(pid, syscall.SIGKILL))
	}
}

// updateDaemonBinary updates pw under s and waits until its successor answers.
func updateDaemonBinary(t *testing.T, s *appServer) int {
	t.Helper()
	return updateBinaryUnder(t, s.execPath, os.Getpid())
}

// updateBinaryUnder updates pw at exe under the daemon running as pid and
// waits until its successor answers.
func updateBinaryUnder(t *testing.T, exe string, pid int) int {
	t.Helper()
	replaceBinary(t, exe)
	var successor int
	testwait.Within(t, 30*time.Second, "the updated daemon answers", func() bool {
		status, err := DaemonStatus(t.Context())
		if err == nil {
			successor = status.Pid
		}
		return err == nil && status.Pid != pid
	})
	return successor
}

// replaceBinary updates pw at exe, as an install does: a new file renamed over it.
func replaceBinary(t *testing.T, exe string) {
	t.Helper()
	updated := exe + ".new"
	copyTestBinary(t, updated)
	if err := os.Rename(updated, exe); err != nil {
		t.Fatal(err)
	}
}

func awaitServed(t *testing.T, served <-chan error, what string) {
	t.Helper()
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal(what)
	}
}

// End to end: pw is updated under a daemon with a turn running. The updated
// binary takes the socket over at once, the running session keeps answering
// through it, and the old daemon exits once the turn ends.
func TestUpdatedDaemonTakesOverWithoutWaitingForTurns(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	s, _, served := serveUpdatableDaemon(t, t.Context())
	ls := hostedSession(t, s)
	setTurnActive(ls, true)

	updateDaemonBinary(t, s)
	if got := daemonSessionStatus(t, ls.id); got != serverapi.SessionStatusRunning {
		t.Fatalf("the session mid-turn reads %q through the updated daemon", got)
	}
	select {
	case err := <-served:
		t.Fatalf("the old daemon exited mid-turn: %v", err)
	default:
	}

	setTurnActive(ls, false)
	awaitServed(t, served, "the old daemon did not exit once its turn ended")
	if got := daemonSessionStatus(t, ls.id); got != serverapi.SessionStatusIdle {
		t.Fatalf("after the handoff the session reads %q", got)
	}
}

// The machine is renamed between the old daemon starting and pw being updated
// under it, as a Mac with no HostName set is on joining another network. The
// updated daemon goes by the machine name the old one used, so it still sends
// the session mid-turn to the old daemon rather than reading it as live on
// another machine.
func TestUpdatedDaemonKeepsItsMachineAcrossARename(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "MacBook-Pro-2.local", "MacBook-Pro-2.local")
	t.Setenv(handoffTestHostnameEnv, "unknown0123456789ab.lan.example")
	s, _, served := serveUpdatableDaemon(t, t.Context())
	ls := hostedSession(t, s)
	setTurnActive(ls, true)

	updateDaemonBinary(t, s)
	if got := daemonSessionStatus(t, ls.id); got != serverapi.SessionStatusRunning {
		t.Fatalf("the session mid-turn reads %q through the renamed machine's updated daemon", got)
	}

	setTurnActive(ls, false)
	awaitServed(t, served, "the old daemon did not exit once its turn ended")
	if got := daemonSessionStatus(t, ls.id); got != serverapi.SessionStatusIdle {
		t.Fatalf("after the handoff the session reads %q", got)
	}
}

// A daemon an older build started hands over without passing its name for the
// machine, so the updated one can name it differently. It goes on serving and
// locking the socket it took over, which is where that build's clients and
// `daemon stop` look for it. It serves the socket its own name gives it too,
// where its own build's clients look first and still look once the machine is
// renamed, so none of them starts a second daemon. Its successor takes over
// both.
func TestUpdatedDaemonServesTheSocketItTookOver(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "MacBook-Pro-2.local", "MacBook-Pro-2.local")
	t.Setenv(handoffTestHostKeyEnv, "mac-0123456789ab")
	s, socket, served := serveUpdatableDaemon(t, t.Context())
	own, err := daemonSocketPathFor("mac-0123456789ab")
	require.NoError(t, err)
	serves := func(pid int, what string) {
		t.Helper()
		for _, path := range []string{socket, own} {
			testwait.Within(t, 10*time.Second, what+" serves and locks "+filepath.Base(path), func() bool {
				status, ok := askDaemon[serverapi.Status](t.Context(), path, "/v1/status")
				held, err := appdirs.ProbeFileLock(path)
				return ok && status.Pid == pid && err == nil && held
			})
		}
	}

	successor := updateDaemonBinary(t, s)
	awaitServed(t, served, "the old daemon did not exit with nothing to hand over")
	serves(successor, "the updated daemon")
	if status, err := DaemonStatus(t.Context()); err != nil || status.Pid != successor {
		t.Fatalf("DaemonStatus() = %+v, %v; want the updated daemon (pid %d)", status, err, successor)
	}

	serves(updateBinaryUnder(t, s.execPath, successor), "the daemon updated again")
}

// daemonLogs keeps the warnings a daemon logs through its context.
type daemonLogs struct {
	mu       sync.Mutex
	warnings []handoffWarning
}

type handoffWarning struct {
	Level    string `json:"level"`
	Backend  string `json:"backend"`
	Sessions int    `json:"sessions"`
}

func (l *daemonLogs) Write(p []byte) (int, error) {
	var entry handoffWarning
	if err := json.Unmarshal(p, &entry); err == nil && entry.Level == "warn" {
		l.mu.Lock()
		l.warnings = append(l.warnings, entry)
		l.mu.Unlock()
	}
	return len(p), nil
}

func (l *daemonLogs) logged() []handoffWarning {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.warnings)
}

// countProbes counts the times a daemon asks the updated binary which backends it has.
func countProbes(t *testing.T) func() int {
	t.Helper()
	path := filepath.Join(t.TempDir(), "probes")
	t.Setenv(handoffTestProbesEnv, path)
	return func() int {
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return 0
		}
		require.NoError(t, err)
		return strings.Count(string(data), "\n")
	}
}

// awaitRefusal waits until s refuses the build now at its path, and checks it
// still serves on its own and has said why once.
func awaitRefusal(t *testing.T, s *appServer, logs *daemonLogs, want handoffWarning) {
	t.Helper()
	testwait.Within(t, 30*time.Second, "the daemon to refuse the update", s.refusedBinary)
	testwait.Never(t, 10*handoffCheckInterval, "the daemon to say so again or hand over", func() bool {
		return len(logs.logged()) > 1 || s.handoff.Load() != nil
	})
	status, err := DaemonStatus(t.Context())
	require.NoError(t, err)
	require.Equal(t, os.Getpid(), status.Pid, "another daemon serves the socket")
	require.Equal(t, serverapi.HealthExecutableReplaced, status.Health, "clients would not move the daemon to the update once it is idle")
	want.Level = "warn"
	require.Equal(t, []handoffWarning{want}, logs.logged())
}

// pw is updated under a daemon to a build without Claude Code while one of
// its sessions runs a Claude model. The daemon asks that build once, stays on
// its own and says why once, and hands over when pw is updated again to a
// build with it.
func TestUpdatedDaemonWaitsForABuildWithTheBackendItsSessionsUse(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	logs := &daemonLogs{}
	s, _, served := serveUpdatableDaemon(t, zerolog.New(logs).WithContext(t.Context()))
	hostedSession(t, s).agent.SetModel(serverapi.ClaudeModelPrefix + "sonnet")
	probes := countProbes(t)

	t.Setenv(handoffTestBackendsEnv, backendNative)
	replaceBinary(t, s.execPath)
	awaitRefusal(t, s, logs, handoffWarning{Backend: backendClaudeCode, Sessions: 1})
	require.Equal(t, 1, probes(), "the refused build was asked again")

	t.Setenv(handoffTestBackendsEnv, "")
	updateDaemonBinary(t, s)
	require.Equal(t, 2, probes(), "the next build was not asked once")
	awaitServed(t, served, "the old daemon did not exit once its session moved")
}

// The daemon holds a build it refused open until it refuses another or stops,
// so the build installed over it can't be given its inode number (ext4 reuses
// them) and read as refused.
func TestRefusedBuildKeepsItsInodeNumber(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "pw")
	install := func(build string) os.FileInfo {
		t.Helper()
		require.NoError(t, os.WriteFile(exe+".new", []byte(build), 0o755))
		require.NoError(t, os.Rename(exe+".new", exe))
		info, err := os.Stat(exe)
		require.NoError(t, err)
		return info
	}
	s := &appServer{execPath: exe}
	t.Cleanup(s.handoffRefused.release)

	lacking := install("lacks a backend")
	s.refuseBinary()
	require.True(t, s.refusedBinary())
	held := s.handoffRefused.file

	install("has every backend")
	require.False(t, s.refusedBinary(), "the next update reads as the refused build")
	info, err := held.Stat()
	require.NoError(t, err)
	require.True(t, os.SameFile(lacking, info), "the daemon holds another file than the build it refused")
	require.Zero(t, info.Sys().(*syscall.Stat_t).Nlink, "the refused build was not replaced")

	s.refuseBinary()
	require.True(t, s.refusedBinary())
	_, err = held.Stat()
	require.ErrorIs(t, err, os.ErrClosed, "the daemon still holds the build it refused before")

	held = s.handoffRefused.file
	s.handoffRefused.release()
	require.False(t, s.refusedBinary())
	_, err = held.Stat()
	require.ErrorIs(t, err, os.ErrClosed, "the daemon still holds the refused build once released")
}

// A Claude Code sign-in in progress holds the handoff, and the daemon doesn't
// run the updated binary until it ends. Then it asks that binary once: a build
// without Claude Code is refused while a session still runs a Claude model,
// and takes over when nothing needs Claude Code any more.
func TestUpdatedDaemonWaitsOutAClaudeSignInBeforeAskingTheUpdate(t *testing.T) {
	for _, tt := range []struct {
		name    string
		model   string
		refused bool
	}{
		{name: "a Claude session", model: serverapi.ClaudeModelPrefix + "sonnet", refused: true},
		{name: "no session"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setTestHome(t)
			setShortStateDir(t)
			logs := &daemonLogs{}
			s, _, served := serveUpdatableDaemon(t, zerolog.New(logs).WithContext(t.Context()))
			if tt.model != "" {
				hostedSession(t, s).agent.SetModel(tt.model)
			}
			finish := signInToClaude(t, s)
			probes := countProbes(t)

			t.Setenv(handoffTestBackendsEnv, backendNative)
			replaceBinary(t, s.execPath)
			testwait.Never(t, 50*handoffCheckInterval, "the daemon to run the update, or act on it, during the sign-in", func() bool {
				return probes() > 0 || s.refusedBinary() || s.handoff.Load() != nil
			})

			finish()
			if tt.refused {
				awaitRefusal(t, s, logs, handoffWarning{Backend: backendClaudeCode, Sessions: 1})
				require.Equal(t, 1, probes(), "the refused build was not asked once")
				return
			}
			awaitServed(t, served, "the old daemon did not hand over once the sign-in ended")
			require.Zero(t, probes(), "a daemon that needed no backend asked the update")
			require.Empty(t, logs.logged())
		})
	}
}

// A daemon hands over at once to a build with every backend its sessions use,
// and to an older pw that can't say which backends it has, which is taken to
// have both.
func TestUpdatedDaemonTakesOverWithTheBackendsInUse(t *testing.T) {
	for _, tt := range []struct {
		name        string
		model       string
		replacement string
		backends    []string
	}{
		{name: "a Claude session, a build with every backend", model: serverapi.ClaudeModelPrefix + "sonnet", backends: []string{backendNative, backendClaudeCode, backendACP}},
		{name: "a native session, a build with the native backend alone", model: "o:p/m", replacement: backendNative, backends: []string{backendNative}},
		{name: "a Claude session, an older pw", model: serverapi.ClaudeModelPrefix + "sonnet", replacement: handoffTestOlderPw, backends: []string{backendNative, backendClaudeCode, backendACP}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setTestHome(t)
			setShortStateDir(t)
			s, _, served := serveUpdatableDaemon(t, t.Context())
			hostedSession(t, s).agent.SetModel(tt.model)

			t.Setenv(handoffTestBackendsEnv, tt.replacement)
			successor := updateDaemonBinary(t, s)
			awaitServed(t, served, "the old daemon did not exit once its session moved")
			status, err := DaemonStatus(t.Context())
			require.NoError(t, err)
			require.Equal(t, successor, status.Pid)
			require.Equal(t, tt.backends, status.Backends)
		})
	}
}

// An updated pw that answers without a list is an older one, with both
// backends; one that doesn't answer in time, or can't run, is not handed over to.
func TestReplacementBackends(t *testing.T) {
	timeout := handoffReadyTimeout
	handoffReadyTimeout = 200 * time.Millisecond
	t.Cleanup(func() { handoffReadyTimeout = timeout })
	dir := t.TempDir()
	both := []string{backendNative, backendClaudeCode}
	for _, tt := range []struct {
		name    string
		script  string
		want    []string
		wantErr bool
	}{
		{name: "a list", script: `echo '["native"]'`, want: []string{backendNative}},
		{name: "an older pw printing the group's help", script: `echo 'Manage the pw code app-server daemon'`, want: both},
		{name: "an older pw refusing the command", script: `echo 'Error: unknown command "backends" for "pw code daemon"' >&2; exit 1`, want: both},
		{name: "a pw that doesn't answer", script: `sleep 30`, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			exe := filepath.Join(dir, strings.ReplaceAll(tt.name, " ", "-"))
			require.NoError(t, os.WriteFile(exe, []byte("#!/bin/sh\n"+tt.script+"\n"), 0o700))
			status, err := replacementBackends(t.Context(), exe)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			for _, name := range both {
				require.Equal(t, slices.Contains(tt.want, name), status.HasBackend(name), name)
			}
		})
	}
	_, err := replacementBackends(t.Context(), filepath.Join(dir, "missing"))
	require.Error(t, err)
}

// A build that knows nothing of aliases compares the whole value to its
// protocol, so one passed aliases refuses the handoff rather than inherit
// sockets it would never answer on.
func TestTakeoverValueCarriesTheAliasesPassed(t *testing.T) {
	protocol := strconv.Itoa(serverapi.ProtocolVersion)
	if got := takeoverValue(0); got != protocol {
		t.Fatalf("takeoverValue(0) = %q, want the bare protocol %q an older build takes over on", got, protocol)
	}
	if got := takeoverValue(2); got == protocol {
		t.Fatalf("takeoverValue(2) = %q, which an older build would take over on", got)
	}
	tests := []struct {
		name    string
		value   string
		want    int
		wantErr bool
	}{
		{name: "no aliases", value: takeoverValue(0), want: 0},
		{name: "aliases", value: takeoverValue(2), want: 2},
		{name: "another protocol", value: strconv.Itoa(serverapi.ProtocolVersion + 1), wantErr: true},
		{name: "another protocol with aliases", value: strconv.Itoa(serverapi.ProtocolVersion+1) + "+1", wantErr: true},
		{name: "a count that is not a number", value: protocol + "+many", wantErr: true},
		{name: "no count", value: protocol + "+", wantErr: true},
		{name: "a negative count", value: protocol + "+-1", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseTakeover(tt.value)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("parseTakeover(%q) = %d, %v; want %d, error %v", tt.value, got, err, tt.want, tt.wantErr)
			}
		})
	}
}

// Two daemons can end up serving one machine: a client that missed the first
// one's socket starts a second, or an older build's daemon takes its socket
// back. Each sends a session the other runs to it and lists it as that daemon
// sees it, rather than reading it as live on another machine, wherever the
// other answers: here on a socket named after a hostname the machine has lost.
func TestDaemonForwardsSessionsAnotherDaemonOnTheMachineRuns(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "mac-0123456789ab", "dev-mbp")
	id := NewSessionId()
	seedSession(t, id, "hello")
	other := os.Getppid()
	holdLeaseAs(t, id, SessionLease{Host: "dev-mbp", Pid: other})
	socket, err := daemonSocketPathFor("MacBook-Pro-2.local")
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	var listed atomic.Int32
	var asked atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(serverapi.Status{Pid: other, ProtocolVersion: serverapi.ProtocolVersion})
	})
	mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		listed.Add(1)
		asked.Store(r.URL.RawQuery)
		_ = json.NewEncoder(w).Encode([]serverapi.Session{{Id: id, Status: serverapi.SessionStatusRunning}})
	})
	mux.HandleFunc("GET /v1/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "the other daemon "+r.Header.Get(daemonForwardedHeader))
	})
	changed := make(chan struct{})
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		<-changed
		_ = conn.WriteJSON(serverapi.SessionsChangedEvent{Ids: []string{id}})
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	serveUnix(t, socket, mux)

	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)
	list, unlist := s.lists.subscribe(false, false)
	defer unlist()
	follower, unfollow := s.lists.subscribe(true, false)
	defer unfollow()

	if body := getBody(t, srv.URL+"/v1/sessions/"+id, nil); body != "the other daemon 1" {
		t.Fatalf("detail answered %q, want the other daemon's, marked as forwarded", body)
	}
	listing := func(query string) []serverapi.Session {
		t.Helper()
		var rows []serverapi.Session
		if err := json.Unmarshal([]byte(getBody(t, srv.URL+"/v1/sessions"+query, nil)), &rows); err != nil || len(rows) != 1 {
			t.Fatalf("listing%s = %+v, %v; want the one session", query, rows, err)
		}
		return rows
	}
	if rows := listing(""); rows[0].Status != serverapi.SessionStatusRunning || asked.Load() != "own=true" {
		t.Fatalf("listing = %+v, read from the other daemon with %q; want its running row, asked for its own", rows, asked.Load())
	}
	if rows := listing("?own=true"); rows[0].Status != serverapi.SessionStatusLiveElsewhere || listed.Load() != 1 {
		t.Fatalf("a listing another daemon asked for = %+v after %d reads of that daemon; want this daemon's own row and no read back", rows, listed.Load())
	}

	close(changed)
	select {
	case <-list.wake:
	case <-time.After(10 * time.Second):
		t.Fatal("the other daemon's list change never reached this daemon's subscribers")
	}
	if ids := follower.take(); len(ids) != 0 {
		t.Fatalf("a daemon following this one was passed %v, which the other daemon tells it itself", ids)
	}
}

func getBody(t *testing.T, url string, header http.Header) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(req.Header, header)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

func copyTestBinary(t *testing.T, dst string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, src); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func daemonSessionStatus(t *testing.T, id string) string {
	t.Helper()
	client, err := DaemonClient()
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://daemon/v1/sessions/"+id, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var detail serverapi.SessionDetail
	if err := json.NewDecoder(resp.Body).Decode(&detail); err != nil {
		t.Fatalf("session %s: %s: %v", id, resp.Status, err)
	}
	return detail.Status
}
