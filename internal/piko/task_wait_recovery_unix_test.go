//go:build !windows

package piko

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/hostkey"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/require"
)

func TestHandoffLostReplyKeepsTheOnlyContinuation(t *testing.T) {
	setShortStateDir(t)
	socket, err := DaemonSocketPath()
	require.NoError(t, err)
	ls, _, requests := taskWaitingAtALimit(t, nil)
	ls.handOffLimitWait()
	awaitFiledTaskWait(t, ls)
	old := ls.server
	alias := NewSessionId()
	old.mu.Lock()
	old.clearedTo[alias] = ls
	old.mu.Unlock()
	_, _, unwatch := ls.watch(0, false)
	defer unwatch()
	_, err = ls.schedules.wakeup("review", time.Hour, false)
	require.NoError(t, err)
	successor := newAppServer(t.Context(), old.sdkClient(), "test")
	t.Cleanup(func() { successor.shutdownAll(reasonOther) })
	handler := successor.handler()
	serveUnix(t, socket, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, r)
		if resp.Header().Get(taskHandoffAck) == "" {
			t.Error("successor did not accept the task")
		}
		panic(http.ErrAbortHandler)
	}))
	h := &daemonHandoff{mainSocket: socket}
	old.handoff.Store(h)
	old.releaseForHandoff(t.Context(), h, ls)
	require.Same(t, ls, old.hosting(alias, 1))
	require.False(t, ls.taskWaitsMove())
	require.NoError(t, ls.lease.Renew())
	ls.mu.Lock()
	watchers := len(ls.watchers)
	ls.mu.Unlock()
	require.Positive(t, watchers)
	_, self := ls.schedules.list()
	require.NotNil(t, self)
	prev, ok := successor.peekUnload(ls.id)
	require.True(t, ok)
	require.NotEmpty(t, prev.taskHandoff)
	testwait.Within(t, 10*time.Second, "the local task to finish", func() bool {
		return len(backgroundReports(ls.agent)) == 1 && !ls.agent.busy()
	})
	old.drop(ls.id, reasonIdle)
	// Even when the header timestamp doesn't rule it out, the unacknowledged record must not be spent.
	successor.rememberUnload(ls.id, prev)
	adopted, err := successor.ensureLive(ls.id, "", false)
	require.NoError(t, err)
	require.Zero(t, adopted.agent.pendingBackgroundAgents())
	_, self = adopted.schedules.list()
	require.Nil(t, self)
	require.Len(t, requests(), 2)
}

func TestHandoffSweepRecoversMissedTaskAdoption(t *testing.T) {
	setShortStateDir(t)
	socket, err := DaemonSocketPath()
	require.NoError(t, err)
	ls, waits, requests := taskWaitingAtALimit(t, nil)
	ls.handOffLimitWait()
	awaitFiledTaskWait(t, ls)
	successor := newAppServer(t.Context(), ls.server.sdkClient(), "test")
	t.Cleanup(func() { successor.shutdownAll(reasonOther) })
	handler := successor.handler()
	serveUnix(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/adopt") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	h := &daemonHandoff{mainSocket: socket}
	ls.server.handoff.Store(h)
	ls.server.releaseForHandoff(t.Context(), h, ls)
	require.Nil(t, ls.server.get(ls.id))
	require.Nil(t, successor.get(ls.id))

	status := successor.daemonStatus()
	require.Equal(t, 1, status.Sessions, "a client may replace a daemon with no sessions")
	require.True(t, status.Busy)
	require.False(t, successor.beginHandoff(), "a second successor could adopt the session without its task")
	holdLease(t, ls.id, os.Getpid())
	next := &daemonHandoff{keepsTaskWaits: true}
	require.True(t, successor.releaseSettled(t.Context(), next), "the second upgrade would discard the only copy of the task wait")
	pastTTL := time.Now().Add(2 * unloadedRecordTTL)
	successor.sweepIdle(pastTTL)
	require.Nil(t, successor.get(ls.id))
	_, ok := successor.peekUnload(ls.id)
	require.True(t, ok, "a committed wait expired while adoption was blocked")
	path, err := leaseFilePath(ls.id)
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))

	successor.sweepIdle(pastTTL)
	moved := successor.get(ls.id)
	require.NotNil(t, moved)
	_, ok = successor.peekUnload(ls.id)
	require.False(t, ok)
	require.True(t, successor.beginHandoff(), "the recovered task no longer needs the unload record")
	successor.handoff.Store(next)
	successor.sweepIdle(time.Now())
	testwait.Within(t, 10*time.Second, "the recovered task to report", func() bool {
		return len(backgroundReports(moved.agent)) == 1
	})
	require.Len(t, requests(), 2)
	at := waits()
	require.Len(t, at, 2)
	require.True(t, at[0].Equal(at[1]))
}

func uncommittedTaskHandoff(t *testing.T) (*appServer, string) {
	t.Helper()
	s, srv := newTestServer(t)
	id := NewSessionId()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: t.TempDir()}))
	holdLease(t, id, os.Getpid())
	record := handedOverSession{Mode: "read-only", TaskHandoff: "lost-reply", TaskWaits: []handedOffTaskWait{{Task: "task-1"}}}
	code := postHandoff(t, srv.URL+"/v1/sessions/"+id+"/handoff", record, http.Header{daemonForwardedHeader: {"1"}})
	require.Equal(t, http.StatusNoContent, code)
	return s, id
}

func TestHandoffSweepDoesNotReviveAnUncommittedTask(t *testing.T) {
	s, id := uncommittedTaskHandoff(t)
	s.sweepIdle(time.Now())
	require.Nil(t, s.get(id))
	_, ok := s.peekUnload(id)
	require.True(t, ok, "the sender can still commit the transfer")
	require.False(t, s.beginHandoff())
	s.sweepIdle(time.Now().Add(2 * leaseStaleAfter))
	require.False(t, s.beginHandoff(), "the sender still holds the lease")
	lease, ok := ReadSessionLease(id)
	require.True(t, ok)
	lease.HeartbeatAt = time.Now().Add(-2 * leaseStaleAfter)
	writeLeaseFile(t, id, *lease)
	s.sweepIdle(time.Now().Add(2 * leaseStaleAfter))
	require.False(t, s.beginHandoff(), "heartbeats pause while the sender commits")
	s.sweepIdle(time.Now().Add(2 * unloadedRecordTTL))
	require.False(t, s.beginHandoff(), "the record TTL is not proof of release")
	holdLease(t, id, -1)
	s.sweepIdle(time.Now().Add(2 * unloadedRecordTTL))
	require.Nil(t, s.get(id))
	_, ok = s.peekUnload(id)
	require.False(t, ok, "an abandoned record should still age out")
	require.True(t, s.beginHandoff())
}

func TestHandoffAbandonedTaskDoesNotDelayAnUpgradeUntilTTL(t *testing.T) {
	s, id := uncommittedTaskHandoff(t)
	path, err := leaseFilePath(id)
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	s.sweepIdle(time.Now())
	require.False(t, s.beginHandoff(), "allow time for the commit to appear")
	s.sweepIdle(time.Now().Add(2 * leaseStaleAfter))
	require.Nil(t, s.get(id))
	require.True(t, s.beginHandoff())
	require.False(t, s.releaseSettled(t.Context(), &daemonHandoff{}))
	status := s.daemonStatus()
	require.Zero(t, status.Sessions)
	require.False(t, status.Busy)
}

func TestHandoffSweepRetiresUncommittedWaitAfterLeaseTakeover(t *testing.T) {
	for _, machine := range []string{hostkey.Current(), "another-host"} {
		t.Run(machine, func(t *testing.T) {
			s, id := uncommittedTaskHandoff(t)
			writeLeaseFile(t, id, SessionLease{Machine: machine, Pid: os.Getpid(), Token: "new-holder", HeartbeatAt: time.Now().Add(-2 * leaseStaleAfter)})
			s.sweepIdle(time.Now().Add(2 * leaseStaleAfter))
			require.Nil(t, s.get(id))
			require.True(t, s.beginHandoff(), "a different holder cannot commit the original transfer")
		})
	}
}

func TestHandoffArchiveStopsPendingTaskAdoption(t *testing.T) {
	s, _ := newTestServer(t)
	id := NewSessionId()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: t.TempDir(), TaskHandoff: "committed"}))
	s.rememberUnload(id, unloadedSession{taskHandoff: "committed", taskWaits: []handedOffTaskWait{{Task: "task-1"}}})
	holdLease(t, id, os.Getpid())
	_, err := s.ensureLive(id, "", false)
	require.ErrorIs(t, err, ErrSessionLeaseHeld)
	require.ErrorIs(t, s.archive(id, archiveLocal), ErrSessionLeaseHeld)
	require.False(t, s.beginHandoff(), "failed archive must leave the wait intact")
	path, err := leaseFilePath(id)
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	require.NoError(t, s.archive(id, archiveLocal))
	s.sweepIdle(time.Now().Add(2 * unloadedRecordTTL))
	require.Nil(t, s.get(id))
	require.True(t, s.beginHandoff(), "an archived task must not block updates")
}

func TestHandoffSweepNoticesArchiveOnAnotherHost(t *testing.T) {
	s, _ := newTestServer(t)
	id := NewSessionId()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: t.TempDir(), TaskHandoff: "committed"}))
	s.rememberUnload(id, unloadedSession{taskHandoff: "committed", taskWaits: []handedOffTaskWait{{Task: "task-1"}}})
	require.NoError(t, archiveSessionView(id, archiveLocal))
	s.sweepIdle(time.Now())
	require.Nil(t, s.get(id))
	require.True(t, s.beginHandoff())
}

func TestHandoffRefusedUpdateWaitsForDrainingPeer(t *testing.T) {
	s, _ := newTestServer(t)
	setShortStateDir(t)
	s.execPath = t.TempDir() + "/piko"
	require.NoError(t, os.WriteFile(s.execPath, []byte("old"), 0o755))
	var err error
	s.execInfo, err = os.Stat(s.execPath)
	require.NoError(t, err)
	require.NoError(t, os.Rename(s.execPath, s.execPath+".old"))
	require.NoError(t, os.WriteFile(s.execPath, []byte("new"), 0o755))
	s.refuseBinary()
	t.Cleanup(s.handoffRefused.release)
	socket, err := peerSocketPath(os.Getppid())
	require.NoError(t, err)
	peer := serveUnix(t, socket, http.NotFoundHandler())
	status := s.daemonStatus()
	replace, _ := daemonReplacementNeeded(&status)
	require.False(t, replace, "a client restart would also stop the peer that retained its waits")
	require.NoError(t, os.Rename(s.execPath, s.execPath+".new"))
	status = s.daemonStatus()
	replace, _ = daemonReplacementNeeded(&status)
	require.True(t, replace, "a deleted executable still needs immediate replacement")
	require.NoError(t, os.Rename(s.execPath+".new", s.execPath))
	require.NoError(t, peer.Close())
	require.NoError(t, os.WriteFile(socket, nil, 0o600))
	status = s.daemonStatus()
	replace, _ = daemonReplacementNeeded(&status)
	require.True(t, replace)
}

func TestHandoffRejectsLateTaskWaits(t *testing.T) {
	for _, state := range []string{"handing over", "closed"} {
		t.Run(state, func(t *testing.T) {
			s, _ := newTestServer(t)
			if state == "closed" {
				s.shutdownAll(reasonOther)
			} else {
				require.True(t, s.beginHandoff())
			}
			id := NewSessionId()
			writeLeaseFile(t, id, SessionLease{Machine: hostkey.Current(), Pid: os.Getpid(), Token: "sender", HeartbeatAt: time.Now()})
			body := `{"mode":"read-only","taskHandoff":"late","taskWaits":[{"task":"task-1"}]}`
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/sessions/"+id+"/handoff", strings.NewReader(body))
			req.Header.Set(daemonForwardedHeader, "1")
			resp := httptest.NewRecorder()
			s.handler().ServeHTTP(resp, req)
			require.Equal(t, http.StatusServiceUnavailable, resp.Code)
			require.Empty(t, resp.Header().Get(taskHandoffAck))
			_, ok := s.peekUnload(id)
			require.False(t, ok)
		})
	}
}
