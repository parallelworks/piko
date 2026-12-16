package piko

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/assert"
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

// browserServer is a server whose sessions reach a fake extension, with one session that turned the browser tools on.
func browserServer(t *testing.T) (*appServer, *liveSession, *extension) {
	t.Helper()
	s, _ := newTestServer(t)
	x, client := startExtension(t, func(map[string]any) map[string]any { return map[string]any{"result": []any{}} })
	s.browser.client = client
	s.browser.register = func() error { return nil }
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m", Chrome: true}, false, false)
	require.NoError(t, err)
	_, err = ls.agent.tools.tool("BrowserTabs").Execute(t.Context(), json.RawMessage(`{}`))
	require.NoError(t, err)
	return s, ls, x
}

func lastSessionState(x *extension) any {
	sessions := x.messages("session")
	return sessions[len(sessions)-1]["state"]
}

func TestBrowserShowsHowTheSessionsTurnEnded(t *testing.T) {
	_, ls, x := browserServer(t)
	require.Equal(t, ls.id, x.messages("session")[0]["session"])
	require.Equal(t, "working", lastSessionState(x))

	ls.handleTurnMessage(AgentStreamEvent{Type: "done", Interrupted: true}, "")
	testwait.For(t, "the browser shows the stopped turn", func() bool { return lastSessionState(x) == "stopped" })

	ls.handleTurnMessage(AgentStreamEvent{Type: "done"}, "")
	testwait.For(t, "the browser shows the finished turn", func() bool { return lastSessionState(x) == "done" })
}

func TestClearClosesTheSessionsTabsAndArchiveLeavesThem(t *testing.T) {
	s, ls, x := browserServer(t)
	oldId := ls.id
	newId, _, err := ls.clear(t.Context(), "", nil)
	require.NoError(t, err)
	testwait.For(t, "the browser hears of the clear", func() bool { return len(x.messages("session_end")) == 1 })
	ends := x.messages("session_end")
	assert.Equal(t, []any{oldId, "clear"}, []any{ends[0]["session"], ends[0]["reason"]})

	_, err = ls.agent.tools.tool("BrowserTabs").Execute(t.Context(), json.RawMessage(`{}`))
	require.NoError(t, err)
	sessions := x.messages("session")
	require.Equal(t, newId, sessions[len(sessions)-1]["session"], "the cleared conversation gets a new group")

	require.NoError(t, s.archive(newId, archiveLocal))
	testwait.For(t, "the browser hears of the archive", func() bool { return len(x.messages("session_end")) == 2 })
	ends = x.messages("session_end")
	assert.Equal(t, []any{newId, "leave"}, []any{ends[1]["session"], ends[1]["reason"]})
}

func TestBrowserHelperRegistrationRetriesAfterAFailure(t *testing.T) {
	calls := 0
	register := untilSuccess(func() error {
		calls++
		if calls == 1 {
			return errors.New("disk full")
		}
		return nil
	})
	require.Error(t, register())
	require.NoError(t, register())
	require.NoError(t, register())
	assert.Equal(t, 2, calls, "a registration that worked doesn't run again")
}
