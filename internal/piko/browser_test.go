package piko

import (
	"testing"

	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

func TestChromeOptionLastsAcrossResumeAndFork(t *testing.T) {
	s, _ := newTestServer(t)
	s.browser.register = func() error { return nil }
	ws := t.TempDir()
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m", Chrome: true}, false, false)
	require.NoError(t, err)
	require.NotNil(t, ls.agent.browser)
	s.shutdownAll("other")

	restarted := newAppServer(t.Context(), s.client, "test")
	restarted.browser.register = func() error { return nil }
	t.Cleanup(func() { restarted.shutdownAll("other") })
	resumed, err := restarted.createSession(ls.id, serverapi.CreateSessionRequest{Workspace: ws}, true, false)
	require.NoError(t, err)
	require.NotNil(t, resumed.agent.browser, "a resumed session keeps the browser tools")

	require.True(t, forkHeader(&Session{Chrome: true}, "").Chrome, "a fork keeps the browser tools")
}

func TestRemoteOriginCantTurnOnTheBrowserTools(t *testing.T) {
	s, _ := newTestServer(t)
	_, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m", Chrome: true}, false, true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "browser tools")
}
