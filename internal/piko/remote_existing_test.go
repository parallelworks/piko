package piko

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

const enableExistingPath = "/v1/remote-policy/enable-existing"

func postEnableExisting(t *testing.T, base string) serverapi.EnableExistingResult {
	t.Helper()
	status, body := postJSON(t, base+enableExistingPath, nil)
	require.Equal(t, http.StatusOK, status, "%s", body)
	var result serverapi.EnableExistingResult
	require.NoError(t, json.Unmarshal(body, &result))
	return result
}

func savedHeader(t *testing.T, id string) *Session {
	t.Helper()
	header, err := lastSessionHeader(id)
	require.NoError(t, err)
	require.NotNil(t, header, id)
	return header
}

func TestEnableExistingOpensOnlyListedSessionsAcrossWorkspaces(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode("read-only"))
	before := settings.LoadCode()
	at := time.Now().Add(-24 * time.Hour).UTC()
	archived := &Session{
		Id: NewSessionId(), Name: "older work", Workspace: t.TempDir(), Model: "o:p/m", CreatedAt: at, UpdatedAt: at,
		PermissionMode: "bypass-permissions", Effort: "high", Allocation: "team", PlanPath: "plan.md",
		unknown: map[string]json.RawMessage{"future": json.RawMessage(`true`)},
	}
	require.NoError(t, SaveSession(archived))
	require.NoError(t, archiveSessionView(archived.Id, archiveLocal))
	view := readSessionView(archived.Id)
	saved, open, hidden := NewSessionId(), NewSessionId(), NewSessionId()
	seedSession(t, saved, "another workspace")
	seedRemoteSession(t, open, "already open")
	child := SubagentSessionId(saved, "task-1")
	seedSession(t, child, "child work")
	require.NoError(t, SaveSession(&Session{Id: hidden, CreatedAt: at, UpdatedAt: at}))
	require.Equal(t, []string{open}, listIds(t, remote.URL))

	require.Equal(t, serverapi.EnableExistingResult{Enabled: 2}, postEnableExisting(t, local.URL))
	require.ElementsMatch(t, []string{saved, open, archived.Id}, listIds(t, remote.URL))
	require.Equal(t, serverapi.EnableExistingResult{}, postEnableExisting(t, local.URL))
	archived.RemoteControl = true
	require.Equal(t, archived, savedHeader(t, archived.Id))
	require.Equal(t, view, readSessionView(archived.Id))
	require.Nil(t, s.get(saved))
	require.False(t, savedHeader(t, hidden).RemoteControl)
	require.False(t, savedHeader(t, child).RemoteControl)
	require.Equal(t, before, settings.LoadCode())
}

func TestEnableExistingUpdatesLiveAndEvictedSessions(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	create := func(name string) *liveSession {
		t.Helper()
		ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{
			Workspace: t.TempDir(), Model: "o:p/m", PermissionMode: "read-only", Allocation: "team",
		}, false, false)
		require.NoError(t, err)
		require.NoError(t, ls.agent.RenameSession(name))
		return ls
	}
	evicted := create("evicted").id
	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	_, ok := s.peekUnload(evicted)
	require.True(t, ok)
	live := create("live")
	want := []*Session{savedHeader(t, evicted), savedHeader(t, live.id)}

	require.Equal(t, serverapi.EnableExistingResult{Enabled: 2}, postEnableExisting(t, local.URL))
	require.True(t, live.agent.RemoteControl())
	require.Nil(t, s.get(evicted))
	for _, header := range want {
		header.RemoteControl = true
		require.Equal(t, header, savedHeader(t, header.Id))
	}
	status, body := postJSON(t, remote.URL+"/v1/sessions/"+evicted+"/attach", struct{}{})
	require.Equal(t, http.StatusOK, status, "%s", body)
	require.True(t, s.get(evicted).agent.RemoteControl())
}

func TestEnableExistingSkipsOtherOwnersAndUnavailableLeases(t *testing.T) {
	previous := currentPlatformSubject
	t.Cleanup(func() { currentPlatformSubject = previous })
	subject := "user:other@platform.test"
	currentPlatformSubject = func() string { return subject }
	_, local := newTestServer(t)
	owned, leased, broken, free := NewSessionId(), NewSessionId(), NewSessionId(), NewSessionId()
	at := time.Now()
	require.NoError(t, SaveSession(&Session{Id: owned, Name: "private", Owner: "user:owner@platform.test", CreatedAt: at, UpdatedAt: at}))
	seedSession(t, leased, "held elsewhere")
	writeLeaseFile(t, leased, SessionLease{Host: "other-node", Pid: 4242, AcquiredAt: at, HeartbeatAt: at})
	seedSession(t, broken, "unreadable lease")
	path, err := leaseFilePath(broken)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(path, 0o700))
	seedSession(t, free, "available")

	require.Equal(t, serverapi.EnableExistingResult{Enabled: 1, Skipped: 3}, postEnableExisting(t, local.URL))
	require.True(t, savedHeader(t, free).RemoteControl)
	subject = ""
	require.Equal(t, serverapi.EnableExistingResult{Skipped: 3}, postEnableExisting(t, local.URL))
	for _, id := range []string{owned, leased, broken} {
		require.False(t, savedHeader(t, id).RemoteControl, id)
	}
	subject = "user:owner@platform.test"
	require.Equal(t, serverapi.EnableExistingResult{Enabled: 1, Skipped: 2}, postEnableExisting(t, local.URL))
	require.True(t, savedHeader(t, owned).RemoteControl)
}

func TestEnableExistingRequiresLocalUnmanagedOrigin(t *testing.T) {
	_, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	id := NewSessionId()
	seedSession(t, id, "private")
	status, body := postJSON(t, remote.URL+enableExistingPath, nil)
	require.Equal(t, http.StatusForbidden, status, "%s", body)
	require.False(t, savedHeader(t, id).RemoteControl)

	t.Run("managed", func(t *testing.T) {
		useSystemCode(t, managedMachine)
		status, body := postJSON(t, local.URL+enableExistingPath, nil)
		require.Equal(t, http.StatusForbidden, status, "%s", body)
		require.Contains(t, string(body), "machine_managed")
		require.False(t, savedHeader(t, id).RemoteControl)
	})
}
