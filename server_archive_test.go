package code

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

func feedEvents(ls *liveSession, eventType string) []serverapi.StreamEvent {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	var out []serverapi.StreamEvent
	for _, ev := range ls.events {
		if ev.Type == eventType {
			out = append(out, ev)
		}
	}
	return out
}

func feedSaid(ls *liveSession, eventType, text string) bool {
	for _, ev := range feedEvents(ls, eventType) {
		if strings.Contains(ev.Content, text) {
			return true
		}
	}
	return false
}

// holdReply blocks a scripted model reply until the test lets it go.
func holdReply(request workflowRequest, release <-chan struct{}) {
	select {
	case <-release:
	case <-request.Context.Done():
	}
}

func awaitArchived(t *testing.T, ls *liveSession, id string) SessionView {
	t.Helper()
	testwait.Within(t, 20*time.Second, "the session to archive", func() bool { return ls.server.get(id) == nil })
	view := readSessionView(id)
	require.NotNil(t, view.ArchivedAt, "the session shut down without being archived")
	return view
}

// The agent's last reply reaches the transcript before the session shuts down,
// and a window opening on it says the agent archived it.
func TestWorkflowAgentArchivesItselfWhenItsTurnEnds(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns atomic.Int32
			rig, ls := workflowRig(t, backend, func(workflowRequest) workflowReply {
				if turns.Add(1) == 1 {
					return workflowReply{Tool: archiveSessionToolName, Arguments: `{}`}
				}
				return workflowReply{Text: "cleaned up, archiving"}
			})
			id := ls.id
			_, err := ls.submit(turnPrompt{text: "clean up, then archive yourself", turnId: newTurnId()})
			require.NoError(t, err)

			view := awaitArchived(t, ls, id)
			require.True(t, view.ArchivedByAgent)
			require.False(t, view.ArchivedRemotely)
			require.EqualValues(t, 2, turns.Load())
			require.Len(t, feedEvents(ls, "done"), 1, "the turn's end reaches its watchers before the archive")
			require.True(t, feedSaid(ls, "chunk", "cleaned up, archiving"))
			require.False(t, feedSaid(ls, "notice", archiveDeferredNotice), "the tool call already shows the archive")

			srv := httptest.NewServer(rig.server.handler())
			t.Cleanup(srv.Close)
			var ev serverapi.StreamEvent
			require.NoError(t, dialSessionFeed(t, srv.URL, id).ReadJSON(&ev))
			require.Equal(t, serverapi.EventArchived, ev.Type)
			require.True(t, ev.Archive.Agent)
		})
	}
}

func TestWorkflowArchiveAfterTurnIsCanceled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel func(t *testing.T, ls *liveSession)
		notice string
	}{
		{"by a message", func(t *testing.T, ls *liveSession) {
			queued, err := ls.submit(turnPrompt{text: "wait, one more thing", turnId: newTurnId()})
			require.NoError(t, err)
			require.True(t, queued)
		}, archiveCanceledByMessage},
		{"by a steer", func(t *testing.T, ls *liveSession) {
			srv := httptest.NewServer(ls.server.handler())
			t.Cleanup(srv.Close)
			status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/direction", serverapi.DirectionRequest{Text: "wait, one more thing"})
			require.Equal(t, http.StatusOK, status, "%s", body)
		}, archiveCanceledByMessage},
		{"by stopping the turn", func(_ *testing.T, ls *liveSession) { ls.interrupt() }, archiveCanceledByStop},
		{"by setting a goal", func(t *testing.T, ls *liveSession) {
			_, err := ls.goalCommand("a.md exists", false, "")
			require.NoError(t, err)
			// Paused so no goal loop runs on the scripted model once the turn ends.
			_, err = ls.goalCommand("pause", false, "")
			require.NoError(t, err)
		}, archiveCanceledByGoal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var turns atomic.Int32
			release := make(chan struct{})
			_, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
				switch turns.Add(1) {
				case 1:
					return workflowReply{Tool: archiveSessionToolName, Arguments: `{}`}
				case 2:
					holdReply(request, release)
					return workflowReply{Text: "cleaned up, archiving"}
				default:
					return workflowReply{Text: "answered the follow-up"}
				}
			})
			id := ls.id
			_, err := ls.submit(turnPrompt{text: "clean up, then archive yourself", turnId: newTurnId()})
			require.NoError(t, err)
			testwait.Within(t, 20*time.Second, "the agent to ask for the archive", func() bool {
				ls.mu.Lock()
				defer ls.mu.Unlock()
				return ls.archiveAfterTurn == archiveAgent
			})

			tc.cancel(t, ls)
			close(release)
			awaitTurnsSettled(t, ls)

			require.NotNil(t, ls.server.get(id), "the canceled archive shut the session down")
			require.Nil(t, readSessionView(id).ArchivedAt)
			require.True(t, feedSaid(ls, "notice", tc.notice))
		})
	}
}

// A message queued before the agent asked to archive still gets its turn, which the archive would never start.
func TestWorkflowArchiveWaitsOutAMessageQueuedBeforeIt(t *testing.T) {
	var turns atomic.Int32
	release := make(chan struct{})
	_, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
		switch turns.Add(1) {
		case 1:
			holdReply(request, release)
			return workflowReply{Tool: archiveSessionToolName, Arguments: `{}`}
		case 2:
			return workflowReply{Text: "cleaned up, archiving"}
		default:
			return workflowReply{Text: "answered the follow-up"}
		}
	})
	id := ls.id
	_, err := ls.submit(turnPrompt{text: "clean up, then archive yourself", turnId: newTurnId()})
	require.NoError(t, err)
	testwait.Within(t, 20*time.Second, "the turn to reach the model", func() bool { return turns.Load() == 1 })
	queued, err := ls.submit(turnPrompt{text: "then tell me the branch name", turnId: newTurnId()})
	require.NoError(t, err)
	require.True(t, queued)

	close(release)
	testwait.Within(t, 20*time.Second, "the queued message to be answered", func() bool { return feedSaid(ls, "chunk", "answered the follow-up") })
	awaitTurnsSettled(t, ls)
	require.NotNil(t, ls.server.get(id), "the archive dropped the queued message")
	require.Nil(t, readSessionView(id).ArchivedAt)
	require.True(t, feedSaid(ls, "notice", archiveCanceledByMessage))
}

// A subagent prompted before the archive was asked for is still answering, and the archive would stop it.
func TestArchiveWaitsOutASubagentPromptedBeforeIt(t *testing.T) {
	ls := &liveSession{childTurns: map[string]bool{"task-1": true}}
	require.Equal(t, archiveCanceledByMessage, ls.archiveBlockedLocked())
	delete(ls.childTurns, "task-1")
	require.Empty(t, ls.archiveBlockedLocked())
}

// Direction to a subagent cancels the archive, which would stop the subagent; direction the session refuses leaves it.
func TestSubagentDirectionCancelsTheArchive(t *testing.T) {
	s, srv := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	ls.agent.subagents = map[string]*Agent{"task-1": NewAgent(AgentConfig{Workspace: t.TempDir()})}
	ls.mu.Lock()
	ls.archiveAfterTurn = archiveAgent
	ls.mu.Unlock()
	direction := srv.URL + "/v1/sessions/" + ls.id + "/subagents/task-1/direction"

	gone := "[Pasted text #9]"
	status, body := postJSON(t, direction, serverapi.DirectionRequest{
		Text:   "also " + gone,
		Pastes: []serverapi.PasteRef{{Placeholder: gone, Id: 9, Session: ls.id}},
	})
	require.GreaterOrEqual(t, status, http.StatusBadRequest, "%s", body)
	require.False(t, feedSaid(ls, "notice", archiveCanceledByMessage), "a refused direction canceled the archive")

	status, body = postJSON(t, direction, serverapi.DirectionRequest{Text: "wait, one more thing"})
	require.Equal(t, http.StatusOK, status, "%s", body)
	require.True(t, feedSaid(ls, "notice", archiveCanceledByMessage))
	ls.mu.Lock()
	defer ls.mu.Unlock()
	require.Zero(t, ls.archiveAfterTurn)
}

// A steer refused before anything is queued leaves the archive waiting.
func TestWorkflowRefusedSteerLeavesTheArchive(t *testing.T) {
	var turns atomic.Int32
	release := make(chan struct{})
	_, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
		if turns.Add(1) == 1 {
			return workflowReply{Tool: archiveSessionToolName, Arguments: `{}`}
		}
		holdReply(request, release)
		return workflowReply{Text: "cleaned up, archiving"}
	})
	id := ls.id
	_, err := ls.submit(turnPrompt{text: "clean up, then archive yourself", turnId: newTurnId()})
	require.NoError(t, err)
	testwait.Within(t, 20*time.Second, "the agent to ask for the archive", func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return ls.archiveAfterTurn == archiveAgent
	})
	srv := httptest.NewServer(ls.server.handler())
	t.Cleanup(srv.Close)
	gone := "[Pasted text #9]"
	status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/direction", serverapi.DirectionRequest{
		Text:   "also " + gone,
		Pastes: []serverapi.PasteRef{{Placeholder: gone, Id: 9, Session: id}},
	})
	require.GreaterOrEqual(t, status, http.StatusBadRequest, "%s", body)
	require.False(t, feedSaid(ls, "notice", archiveCanceledByMessage), "a refused steer canceled the archive")

	close(release)
	require.True(t, awaitArchived(t, ls, id).ArchivedByAgent)
}

// An archive hides what is in the session, so a turn that failed after asking for one keeps it open.
func TestWorkflowFailedTurnLeavesItsSessionOpen(t *testing.T) {
	var turns atomic.Int32
	_, ls := workflowRig(t, "native", func(workflowRequest) workflowReply {
		if turns.Add(1) == 1 {
			return workflowReply{Tool: archiveSessionToolName, Arguments: `{}`}
		}
		return workflowReply{Status: http.StatusForbidden, Text: "the provider refused the request"}
	})
	id := ls.id
	_, err := ls.submit(turnPrompt{text: "clean up, then archive yourself", turnId: newTurnId()})
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)

	require.NotNil(t, ls.server.get(id), "the failed turn's session was shut down")
	require.Nil(t, readSessionView(id).ArchivedAt)
	require.NotEmpty(t, ls.failure())
	require.True(t, feedSaid(ls, "notice", archiveCanceledByError))
}

// The web's /archive mid-turn waits for the turn rather than stopping it.
func TestArchiveRouteWaitsForTheRunningTurn(t *testing.T) {
	release := make(chan struct{})
	var turns atomic.Int32
	rig, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
		if turns.Add(1) == 1 {
			holdReply(request, release)
		}
		return workflowReply{Text: "finished the work"}
	})
	srv := httptest.NewServer(rig.server.handler())
	t.Cleanup(srv.Close)
	id := ls.id
	_, err := ls.submit(turnPrompt{text: "do the work", turnId: newTurnId()})
	require.NoError(t, err)
	testwait.Within(t, 20*time.Second, "the turn to reach the model", func() bool { return turns.Load() == 1 })

	status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/archive", serverapi.ArchiveRequest{AfterTurn: true})
	require.Equal(t, http.StatusOK, status, "%s", body)
	var out serverapi.ArchiveResponse
	require.NoError(t, json.Unmarshal(body, &out))
	require.True(t, out.Deferred)
	require.NotNil(t, ls.server.get(id), "the archive stopped the running turn")
	require.True(t, feedSaid(ls, "notice", archiveDeferredNotice))

	close(release)
	view := awaitArchived(t, ls, id)
	require.False(t, view.ArchivedByAgent)
	require.True(t, feedSaid(ls, "chunk", "finished the work"))
}

func TestArchiveAfterTurnOnAnIdleSessionArchivesAtOnce(t *testing.T) {
	s, srv := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/archive", serverapi.ArchiveRequest{AfterTurn: true})
	require.Equal(t, http.StatusOK, status, "%s", body)
	var out serverapi.ArchiveResponse
	require.NoError(t, json.Unmarshal(body, &out))
	require.False(t, out.Deferred)
	require.Nil(t, s.get(ls.id))
	require.NotNil(t, readSessionView(ls.id).ArchivedAt)
}

// Between a turn's end and the archive it waited for, the archive holds the
// turn slot; a message is refused rather than queued behind it, where it would never run.
func TestArchivingSessionRefusesMessages(t *testing.T) {
	ls := &liveSession{watchers: map[chan serverapi.StreamEvent]struct{}{}, turnActive: true, archiving: true}
	_, err := ls.submit(turnPrompt{text: "one more thing"})
	require.ErrorIs(t, err, errSessionArchived)
	require.Empty(t, ls.queued)
}

func TestArchiveSessionToolIsRootOnly(t *testing.T) {
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), SessionId: NewSessionId()})
	require.True(t, root.hasTool(archiveSessionToolName))
	child := NewAgent(AgentConfig{Workspace: t.TempDir(), SessionId: NewSessionId(), SubagentDepth: 1})
	require.False(t, child.hasTool(archiveSessionToolName), "a subagent's turn is not the session's to end")
	verifier := NewAgent(AgentConfig{Workspace: t.TempDir()})
	require.False(t, verifier.hasTool(archiveSessionToolName))

	// Outside a daemon turn there is nothing to wait for, so it refuses rather than archiving now.
	require.Contains(t, callTool(t, root, archiveSessionToolName, map[string]any{}), "ask the user to run /archive")
}
