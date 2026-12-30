package piko

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

func TestTaskControlsRefuseAHandoffClaimedSession(t *testing.T) {
	s, srv := newTestServer(t)
	ls := hostedSession(t, s)
	root := ls.agent
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: root.Model(), workspace: root.workspace, mode: root.engine.Mode()})
	require.True(t, root.registerSubagent(t.Context(), "task-1", child, func() {}, root.currentSubagentEpoch()))
	root.subagentsMu.Lock()
	root.stageTaskWaitLocked(handedOffTaskWait{Task: "task-1"}, false)
	root.subagentsMu.Unlock()

	// Keep the session registered so each handler gets the same stale pointer as a lookup just before handoff.
	require.True(t, ls.claimHandoff())
	t.Cleanup(func() { ls.teardown(reasonIdle) })
	base := srv.URL + "/v1/sessions/" + ls.id + "/subagents/"
	for _, tc := range []struct {
		path string
		body any
	}{
		{"task-1/direction", serverapi.DirectionRequest{Text: "also check the tests"}},
		{"task-1/direction/withdraw", serverapi.DirectionWithdrawRequest{Ids: []string{"note"}}},
		{"task-1/direction/now", nil},
		{"task-1/commands", serverapi.CommandRequest{Name: "status"}},
		{"task-1/dismiss", nil},
		{"task-1/stop", nil},
		{"stop-all", nil},
		{"clear", nil},
	} {
		t.Run(tc.path, func(t *testing.T) {
			status, body := postJSON(t, base+tc.path, tc.body)
			require.Equal(t, http.StatusConflict, status, "%s", body)
			require.Contains(t, string(body), msgSessionClosed)
		})
	}
	require.False(t, child.hasPendingNotes())
	require.Len(t, root.handedOffTaskWaits(), 1)
}

func TestTaskStopDuringAdoptionHoldsOffHandoff(t *testing.T) {
	s := newRoutesTestServer(t)
	ls := hostedSession(t, s)
	handler := s.handler()
	epoch := ls.agent.stageTaskWaits([]handedOffTaskWait{{Task: "task-1"}}, true)
	var attempted, claimed bool
	ls.agent.registerBackgroundRun("task-1", func() {
		attempted, claimed = true, ls.claimHandoff()
	}, epoch)

	synctest.Test(t, func(t *testing.T) {
		release := s.beginCreate(ls.id)
		defer release()
		resp := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/sessions/"+ls.id+"/subagents/task-1/stop", nil)
		go handler.ServeHTTP(resp, req)
		synctest.Wait()
		require.Equal(t, http.StatusNoContent, resp.Code, "stop must reach the staged wait before adoption resumes it")
	})
	require.True(t, attempted)
	require.False(t, claimed, "handoff claimed the session inside the stop handler")
	require.True(t, ls.claimHandoff())
	t.Cleanup(func() { ls.teardown(reasonIdle) })
}
