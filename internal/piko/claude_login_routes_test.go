package piko

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

func readClaudeLoginHTTP(t *testing.T, conn *daemonConn, header http.Header, id string, after int64) serverapi.ClaudeLoginEvent {
	t.Helper()
	var event serverapi.ClaudeLoginEvent
	require.NoError(t, conn.callWithHeader(t.Context(), http.MethodGet, "/v1/claude-code/logins/"+id+"?after="+strconv.FormatInt(after, 10), header, nil, &event))
	return event
}

func TestClaudeLoginHTTPInteractiveSessionAndReplay(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	conn := newDaemonConn(rig.dial)
	t.Cleanup(conn.http.CloseIdleConnections)
	header := http.Header{"X-Pw-User": {"owner"}}
	status, err := conn.status(t.Context())
	require.NoError(t, err)
	require.True(t, status.ClaudeLogin)
	request := serverapi.ClaudeLoginRequest{Account: "giraffesyo@pw", Columns: 80, Rows: 24}
	var event serverapi.ClaudeLoginEvent
	err = conn.callWithHeader(t.Context(), http.MethodPost, "/v1/claude-code/logins", header, request, &event)
	require.True(t, daemonErrStatus(err, http.StatusForbidden), "%v", err)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	ls.agent.SetRemoteControl(true)
	request.SessionId = id
	before := ls.agent.snapshotMessages()
	previousAccount := ls.agent.ClaudeAccount()
	require.NoError(t, conn.callWithHeader(t.Context(), http.MethodPost, "/v1/claude-code/logins", header, request, &event))
	loginId := event.Login.Id
	require.NotEmpty(t, loginId)
	testwait.For(t, "official sign-in output over HTTP", func() bool {
		event = readClaudeLoginHTTP(t, conn, header, loginId, 0)
		return strings.Contains(string(event.Data), "login-ready")
	})
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		path := "/v1/claude-code/logins/" + loginId
		var body any
		if method == http.MethodPost {
			path += "/input"
			body = serverapi.ClaudeLoginInput{Data: []byte("confirm\n")}
		}
		err := conn.callWithHeader(t.Context(), method, path, http.Header{"X-Pw-User": {"other"}}, body, nil)
		require.True(t, daemonErrStatus(err, http.StatusNotFound), "%s: %v", method, err)
	}
	result := make(chan error, 1)
	var next serverapi.ClaudeLoginEvent
	query := url.Values{"after": {strconv.FormatInt(event.Next, 10)}, "status": {event.Login.Status}, "wait": {"true"}}
	go func() {
		result <- conn.callWithHeader(t.Context(), http.MethodGet, "/v1/claude-code/logins/"+loginId+"?"+query.Encode(), header, nil, &next)
	}()
	require.NoError(t, conn.callWithHeader(t.Context(), http.MethodPost, "/v1/claude-code/logins/"+loginId+"/input", header, serverapi.ClaudeLoginInput{Columns: 120, Rows: 30, Data: []byte("confirm\n")}, nil))
	require.NoError(t, <-result)
	require.GreaterOrEqual(t, next.Next, event.Next)
	testwait.For(t, "verified sign-in over HTTP", func() bool {
		event = readClaudeLoginHTTP(t, conn, header, loginId, 0)
		return event.Login.Status == "signed_in"
	})
	require.Contains(t, string(event.Data), "official-login-complete")
	require.Empty(t, readClaudeLoginHTTP(t, conn, header, loginId, event.Next).Data)
	require.Equal(t, before, ls.agent.snapshotMessages())
	require.Equal(t, "o:p/m", ls.agent.Model())
	require.Equal(t, previousAccount, ls.agent.ClaudeAccount())
	input, output := ls.agent.UsageTokens()
	require.Zero(t, input+output)
	err = conn.callWithHeader(t.Context(), http.MethodPost, "/v1/claude-code/logins/"+loginId+"/input", header, serverapi.ClaudeLoginInput{Data: []byte("late\n")}, nil)
	require.True(t, daemonErrStatus(err, http.StatusConflict), "%v", err)
}

func TestClaudeLoginHTTPCancelAfterRevocationAndRejectMalformedInput(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	conn := newDaemonConn(rig.dial)
	t.Cleanup(conn.http.CloseIdleConnections)
	header := http.Header{"X-Pw-User": {"owner"}}
	require.NoError(t, settings.SaveCodeRemoteStart(true))
	for _, request := range []serverapi.ClaudeLoginRequest{
		{Account: "../escape", Columns: 80, Rows: 24},
		{Account: ".", Columns: 80, Rows: 24},
		{Account: "..", Columns: 80, Rows: 24},
		{Account: "unstarted.lock", Columns: 80, Rows: 24},
		{Account: "unstarted", Columns: 501, Rows: 24},
		{Account: "unstarted", Columns: 80, Rows: 0},
	} {
		err := conn.callWithHeader(t.Context(), http.MethodPost, "/v1/claude-code/logins", header, request, nil)
		require.True(t, daemonErrStatus(err, http.StatusUnprocessableEntity), "%+v: %v", request, err)
	}
	require.NoDirExists(t, filepath.Join(rig.home, ".config", "pw", "claude-code", "accounts", "unstarted"))
	var event serverapi.ClaudeLoginEvent
	require.NoError(t, conn.callWithHeader(t.Context(), http.MethodPost, "/v1/claude-code/logins", header, serverapi.ClaudeLoginRequest{Account: "work", Columns: 80, Rows: 24}, &event))
	path := "/v1/claude-code/logins/" + event.Login.Id
	for _, input := range []serverapi.ClaudeLoginInput{{Columns: 80}, {Rows: 24}, {Data: []byte(strings.Repeat("x", 4097))}} {
		err := conn.callWithHeader(t.Context(), http.MethodPost, path+"/input", header, input, nil)
		require.True(t, daemonErrStatus(err, http.StatusUnprocessableEntity), "%v", err)
	}
	err := conn.callWithHeader(t.Context(), http.MethodGet, path+"?after=-1", header, nil, nil)
	require.True(t, daemonErrStatus(err, http.StatusUnprocessableEntity), "%v", err)
	require.NoError(t, settings.SaveCodeRemoteStart(false))
	require.NoError(t, conn.callWithHeader(t.Context(), http.MethodDelete, path, header, nil, nil))
	login, err := rig.server.claudeLogins.find(event.Login.Id, "owner")
	require.NoError(t, err)
	require.True(t, login.finished())
	final, _, _ := login.snapshot(0)
	require.Equal(t, "canceled", final.Login.Status)
}

func TestClaudeLoginHTTPDisconnectedReaderCanReconnect(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	require.NoError(t, settings.SaveCodeRemoteStart(true))
	conn := newDaemonConn(rig.dial)
	t.Cleanup(conn.http.CloseIdleConnections)
	header := http.Header{"X-Pw-User": {"owner"}}
	var event serverapi.ClaudeLoginEvent
	require.NoError(t, conn.callWithHeader(t.Context(), http.MethodPost, "/v1/claude-code/logins", header, serverapi.ClaudeLoginRequest{Account: "work", Columns: 80, Rows: 24}, &event))
	login, err := rig.server.claudeLogins.find(event.Login.Id, "owner")
	require.NoError(t, err)
	awaitClaudeLogin(t, login, false)
	event = readClaudeLoginHTTP(t, conn, header, event.Login.Id, 0)
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	query := url.Values{"after": {strconv.FormatInt(event.Next, 10)}, "status": {event.Login.Status}, "wait": {"true"}}
	go func() {
		result <- conn.callWithHeader(ctx, http.MethodGet, "/v1/claude-code/logins/"+event.Login.Id+"?"+query.Encode(), header, nil, nil)
	}()
	cancel()
	require.ErrorIs(t, <-result, context.Canceled)
	require.False(t, login.finished())
	_, err = rig.server.claudeLogins.access(ctx, event.Login.Id, "owner")
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, login.finished())
	got := readClaudeLoginHTTP(t, conn, header, event.Login.Id, 0)
	require.Equal(t, event.Data, got.Data)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://daemon/v1/claude-code/logins/"+event.Login.Id, nil)
	require.NoError(t, err)
	request.Header = header
	response, err := conn.http.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, "no-store", response.Header.Get("Cache-Control"))
}

func TestClaudeLoginServiceExpiresAndJoinsItsProcess(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(time.Second))
	defer cancel()
	rig.server.claudeLogins.ctx = ctx
	login, err := rig.server.startClaudeLogin(t.Context(), "", "", "work", 80, 24)
	require.NoError(t, err)
	deadline, _ := ctx.Deadline()
	require.Equal(t, deadline, login.info.ExpiresAt)
	awaitClaudeLogin(t, login, true)
	state, _, _ := login.snapshot(0)
	require.Equal(t, "expired", state.Login.Status)
	terminal, _ := login.terminal.Snapshot(0)
	require.True(t, terminal.Finished)
	require.ErrorIs(t, terminal.Err, context.DeadlineExceeded)
}
