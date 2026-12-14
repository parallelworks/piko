//go:build !windows

package piko

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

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

	holdLease(t, ls.id, os.Getpid())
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
	successor.sweepIdle(time.Now())
	testwait.Within(t, 10*time.Second, "the recovered task to report", func() bool {
		return len(backgroundReports(moved.agent)) == 1
	})
	require.Len(t, requests(), 2)
	at := waits()
	require.Len(t, at, 2)
	require.True(t, at[0].Equal(at[1]))
}

func TestHandoffSweepDoesNotReviveAnUncommittedTask(t *testing.T) {
	s, _ := newTestServer(t)
	id := NewSessionId()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: t.TempDir()}))
	s.rememberUnload(id, unloadedSession{taskHandoff: "unacknowledged", taskWaits: []handedOffTaskWait{{Task: "task-1"}}})
	s.sweepIdle(time.Now())
	require.Nil(t, s.get(id))
	_, ok := s.peekUnload(id)
	require.True(t, ok, "the sender can still commit the transfer")
	s.sweepIdle(time.Now().Add(2 * unloadedRecordTTL))
	require.Nil(t, s.get(id))
	_, ok = s.peekUnload(id)
	require.False(t, ok, "an abandoned record should still age out")
}
