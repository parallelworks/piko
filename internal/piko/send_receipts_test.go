package piko

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

// heldTurn keeps a turn running in ls, so what is sent meanwhile queues, until the test ends.
func heldTurn(t *testing.T, ls *liveSession) {
	t.Helper()
	reached := make(chan struct{})
	_, err := ls.submit(turnPrompt{turnId: newTurnId(), resolve: func(ctx context.Context) string {
		close(reached)
		<-ctx.Done()
		return ""
	}})
	require.NoError(t, err)
	<-reached
	t.Cleanup(func() {
		ls.interrupt()
		waitTurnFlagCleared(t, ls)
	})
}

// A client that lost the answer to a send sends it again under the same id, which must not queue it twice.
func TestAMessageSentAgainIsTakenOnce(t *testing.T) {
	s, srv := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	heldTurn(t, ls)

	session := srv.URL + "/v1/sessions/" + ls.id
	send := func(id string) serverapi.MessageResponse {
		return postFor[serverapi.MessageResponse](t, session+"/messages", serverapi.MessageRequest{Text: "merged", SendId: id})
	}
	first := send("one")
	require.True(t, first.Queued)
	require.Equal(t, first, send("one"))
	require.Len(t, getJSON[serverapi.SessionDetail](t, session).Queued, 1)

	require.NotEqual(t, first.TurnId, send("two").TurnId, "the same words sent on purpose are another message")
	unnamed := send("")
	require.NotEqual(t, unnamed.TurnId, send("").TurnId, "a client that names no send repeats none")
	require.Len(t, getJSON[serverapi.SessionDetail](t, session).Queued, 4)

	require.True(t, ls.withdrawQueued(first.TurnId))
	require.Equal(t, first, send("one"))
	require.Len(t, getJSON[serverapi.SessionDetail](t, session).Queued, 3, "a late repeat brought back a message taken back")
}

// A send waits while its session loads, and one repeated meanwhile waits on the same load.
func TestAMessageSentAgainWhileItsSessionLoadsIsTakenOnce(t *testing.T) {
	s, srv := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	id := ls.id
	s.drop(id, reasonIdle)
	require.Nil(t, s.get(id))

	loaded := s.beginCreate(id)
	release := sync.OnceFunc(loaded)
	t.Cleanup(release)
	answers := make(chan serverapi.MessageResponse, 2)
	var senders sync.WaitGroup
	for range 2 {
		senders.Go(func() {
			answers <- postFor[serverapi.MessageResponse](t, srv.URL+"/v1/sessions/"+id+"/messages", serverapi.MessageRequest{Text: "merged", SendId: "one"})
		})
	}
	release()
	senders.Wait()
	first := <-answers
	require.Equal(t, first, <-answers)

	again := s.get(id)
	require.NotNil(t, again)
	again.interrupt()
	waitTurnFlagCleared(t, again)
	require.Len(t, feedEvents(again, serverapi.EventUserMessage), 1)

	s.drop(id, reasonIdle)
	require.Equal(t, first, postFor[serverapi.MessageResponse](t, srv.URL+"/v1/sessions/"+id+"/messages", serverapi.MessageRequest{Text: "merged", SendId: "one"}))
	require.Nil(t, s.get(id), "a repeat loaded the session it was already answered for")
}

func TestDirectionSentAgainIsTakenOnce(t *testing.T) {
	s, srv := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	session := srv.URL + "/v1/sessions/" + ls.id
	direct := func(id string) serverapi.DirectionResponse {
		return postFor[serverapi.DirectionResponse](t, session+"/direction", serverapi.DirectionRequest{Text: "also the docs", SendId: id})
	}
	require.False(t, direct("idle").Delivered)
	message := postFor[serverapi.MessageResponse](t, session+"/messages", serverapi.MessageRequest{Text: "also the docs", SendId: "idle"})
	require.NotEmpty(t, message.TurnId, "direction no turn took is sent as a message under the same id")
	ls.interrupt()
	waitTurnFlagCleared(t, ls)

	_, release := ls.agent.beginTurn()
	defer release()
	first := direct("one")
	require.True(t, first.Delivered)
	require.Equal(t, first, direct("one"))
	require.Len(t, getJSON[serverapi.SessionDetail](t, session).Steered, 1)
}

func TestWhatASubagentIsSentAgainIsTakenOnce(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	end := sync.OnceFunc(func() { close(finish) })
	var requests atomic.Int32
	rig, ls := promptedChildRig(t, func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
		}
		<-finish
		streamModelText(w, "checked")
		_, _ = w.Write([]byte(modelStreamEnd))
	})
	t.Cleanup(end)
	conn := newDaemonConn(rig.dial)
	message := serverapi.MessageRequest{Text: "keep going", SendId: "one"}
	first, err := conn.subagentMessage(t.Context(), ls.id, "task-1", message)
	require.NoError(t, err)
	<-started
	again, err := conn.subagentMessage(t.Context(), ls.id, "task-1", message)
	require.NoError(t, err, "a repeat was refused as mid-turn, in the turn it started")
	require.Equal(t, first.TurnId, again.TurnId)

	direction := serverapi.DirectionRequest{Text: "and the tests", SendId: "two"}
	note, delivered, err := conn.subagentDirection(t.Context(), ls.id, "task-1", direction)
	require.NoError(t, err)
	require.True(t, delivered)
	repeated, delivered, err := conn.subagentDirection(t.Context(), ls.id, "task-1", direction)
	require.NoError(t, err)
	require.True(t, delivered)
	require.Equal(t, note, repeated)
	require.Len(t, ls.agent.subagentById("task-1").pendingUserNotes(), 1)
	end()
	awaitChildTurnEnd(t, ls, first.TurnId)
}

// A client that names a send to a daemon too old to know the field sends it again unnamed on this answer, so nothing
// may have been taken.
func TestAFieldTheDaemonDoesNotKnowIsRefusedBeforeAnythingIsTaken(t *testing.T) {
	s, srv := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	heldTurn(t, ls)
	session := srv.URL + "/v1/sessions/" + ls.id
	for _, route := range []string{"/messages", "/direction"} {
		status, body := postJSON(t, session+route, map[string]string{"text": "merged", "aNewerField": "one"})
		require.Equal(t, http.StatusUnprocessableEntity, status, "%s: %s", route, body)
	}
	detail := getJSON[serverapi.SessionDetail](t, session)
	require.Empty(t, detail.Queued)
	require.Empty(t, detail.Steered)
}

// A daemon updated between a send and its repeat hands over how it answered.
func TestASuccessorAnswersASendTheOldDaemonTook(t *testing.T) {
	var old sendReceipts
	took := serverapi.MessageResponse{Queued: true, TurnId: "tn-1"}
	id := NewSessionId()
	_, err := answerOnce(t.Context(), &old, sendKey{id, "messages", "one"}, func() (serverapi.MessageResponse, error) { return took, nil })
	require.NoError(t, err)
	_, err = answerOnce(t.Context(), &old, sendKey{NewSessionId(), "messages", "two"}, func() (serverapi.MessageResponse, error) { return took, nil })
	require.NoError(t, err)
	record := handedOverSession{Mode: "read-only", Sends: old.handOver(id)}
	require.Len(t, record.Sends, 1, "another session's send was handed over with this one's")

	s, srv := newTestServer(t)
	require.Equal(t, http.StatusNoContent, postHandoff(t, srv.URL+"/v1/sessions/"+id+"/handoff", record, http.Header{daemonForwardedHeader: {"1"}}))
	require.Equal(t, took, postFor[serverapi.MessageResponse](t, srv.URL+"/v1/sessions/"+id+"/messages", serverapi.MessageRequest{Text: "merged", SendId: "one"}))
	require.Nil(t, s.get(id))
}

func TestOnlyAnAnsweredSendIsRemembered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var receipts sendReceipts
		key := sendKey{"s1", "messages", "one"}
		send := func(answer int, err error, until <-chan struct{}) (int, error) {
			return answerOnce(t.Context(), &receipts, key, func() (int, error) {
				<-until
				return answer, err
			})
		}
		refused := errors.New("refused")
		refuse, now := make(chan struct{}), make(chan struct{})
		close(now)
		failed, repeated := make(chan error, 1), make(chan int, 1)
		go func() {
			_, err := send(1, refused, refuse)
			failed <- err
		}()
		synctest.Wait()
		go func() {
			answer, _ := send(2, nil, now)
			repeated <- answer
		}()
		synctest.Wait()
		require.Empty(t, repeated, "a repeat did not wait for the send under way")
		close(refuse)
		require.ErrorIs(t, <-failed, refused)
		require.Equal(t, 2, <-repeated, "a repeat that waited on a send that failed is a send of its own")

		answer, err := send(3, refused, now)
		require.NoError(t, err)
		require.Equal(t, 2, answer)

		time.Sleep(sendReceiptLife + time.Second) //nolint:forbidigo // synctest's fake clock: outlasting a receipt is the test
		_, err = answerOnce(t.Context(), &receipts, sendKey{"s1", "messages", "two"}, func() (int, error) { return 0, nil })
		require.NoError(t, err)
		require.Len(t, receipts.kept, 1, "an old receipt outlived its use")
	})
}

func TestARepeatStopsWaitingWithItsRequest(t *testing.T) {
	var receipts sendReceipts
	key := sendKey{"s1", "messages", "one"}
	_, first := receipts.claim(key)
	require.True(t, first)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := answerOnce(ctx, &receipts, key, func() (int, error) { return 0, nil })
	require.ErrorIs(t, err, context.Canceled)
}
