package code

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/require"
)

// Dismissing takes an idle subagent off the list for every reader and says so on the feed; its detail still opens,
// and a message to it lists it again.
func TestDismissTakesASubagentOffTheList(t *testing.T) {
	started, release := make(chan struct{}, 8), make(chan struct{})
	rig, ls := promptedChildRig(t, func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		streamModelText(w, "answer")
		_, _ = fmt.Fprint(w, modelStreamEnd)
	})
	conn := newDaemonConn(rig.dial)

	turnId := promptChild(t, conn, ls, started)
	err := conn.subagentDismiss(t.Context(), ls.id, "task-1")
	require.True(t, daemonErrStatus(err, http.StatusConflict), "a running subagent was dismissed: %v", err)
	close(release)
	awaitChildTurnEnd(t, ls, turnId)

	require.NoError(t, conn.subagentDismiss(t.Context(), ls.id, "task-1"))
	require.Empty(t, listSubagents(t, conn, ls))
	dismissed := feedEvents(ls, serverapi.EventSubagentDismissed)
	require.Len(t, dismissed, 1)
	require.Equal(t, "task-1", dismissed[0].Id)
	require.Empty(t, dismissed[0].TurnId, "a turn's event would open one in a client that missed it")
	require.Equal(t, serverapi.SubagentDone, readSubagentDetail(t, conn, ls, "task-1").Status, "what links to it no longer opens it")

	turnId = promptChild(t, conn, ls, started)
	require.Len(t, listSubagents(t, conn, ls), 1, "running again doesn't list it again")
	awaitChildTurnEnd(t, ls, turnId)

	err = conn.subagentDismiss(t.Context(), ls.id, "task-9")
	require.True(t, daemonErrStatus(err, http.StatusNotFound), "%v", err)
}

// A dismissed subagent revives off the list, still takes a task_id follow-up, and is listed again once it runs.
func TestDismissedSubagentRevivesOffTheList(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"child answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	ws := t.TempDir()
	parentId := NewSessionId()
	agent := func(id string) *Agent {
		a := NewAgent(AgentConfig{
			Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
			Workspace: ws, Mode: permissions.ModeAcceptEdits, SessionId: id,
		})
		a.modelMetadataLoaded = true
		return a
	}

	parent := agent(parentId)
	_, err := parent.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	_, _, err = parent.runSubagent(t.Context(), SubagentRequest{ID: "task-7", Description: "probe", Prompt: "child q"})
	require.NoError(t, err)
	require.NoError(t, parent.DismissSubagent("task-7"))
	require.Empty(t, parent.Subagents())
	require.ErrorIs(t, parent.DismissSubagent("task-9"), errNoSuchSubagent)

	fresh := agent("")
	session, msgs, acts, err := LoadSession(parentId)
	require.NoError(t, err)
	fresh.ResumeLoadedSession(t.Context(), session, msgs, acts)
	require.Empty(t, fresh.Subagents(), "a resume lists the dismissed subagent again")
	require.NotNil(t, fresh.Subagent("task-7"))

	out, _, err := fresh.runSubagent(t.Context(), SubagentRequest{ID: "task-7", Prompt: "follow-up", Resume: true})
	require.NoError(t, err)
	require.Equal(t, "child answer", out)
	require.Len(t, fresh.Subagents(), 1, "running again doesn't list it again")
	header, _, _, err := LoadSession(SubagentSessionId(parentId, "task-7"))
	require.NoError(t, err)
	require.False(t, header.Dismissed, "the next resume would keep it off the list")
}
