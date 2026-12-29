package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

// A message waiting behind the running turn can be taken back until its own
// turn starts; the rest of the queue keeps its order.
func TestWithdrawQueuedMessage(t *testing.T) {
	s, srv := newTestServer(t)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	send := func(text string) serverapi.MessageResponse {
		t.Helper()
		status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/messages", serverapi.MessageRequest{Text: text})
		if status >= 300 {
			t.Fatalf("message %q: %d %s", text, status, body)
		}
		var out serverapi.MessageResponse
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	send("first")
	second, third := send("second"), send("third")
	if !second.Queued || !third.Queued {
		t.Fatalf("messages behind a running turn should queue: %+v %+v", second, third)
	}

	withdraw := func(turnId string) int {
		t.Helper()
		status, _ := do(t, http.MethodDelete, srv.URL+"/v1/sessions/"+id+"/queued/"+turnId, nil)
		return status
	}
	if got := withdraw(second.TurnId); got != http.StatusNoContent {
		t.Fatalf("withdraw queued = %d, want 204", got)
	}
	if got := withdraw(second.TurnId); got != http.StatusConflict {
		t.Fatalf("withdraw twice = %d, want 409", got)
	}
	ls.mu.Lock()
	left := make([]string, 0, len(ls.queued))
	for _, p := range ls.queued {
		left = append(left, p.text)
	}
	ls.mu.Unlock()
	if len(left) != 1 || left[0] != "third" {
		t.Fatalf("queue after withdrawing = %v, want [third]", left)
	}
	ls.interrupt()
	waitTurnFlagCleared(t, ls)
}

func postFor[T any](t *testing.T, url string, body any) T {
	t.Helper()
	status, data := postJSON(t, url, body)
	require.Less(t, status, 300, string(data))
	var out T
	require.NoError(t, json.Unmarshal(data, &out))
	return out
}

// A window opened while messages wait for their turns shows them as their echo will.
func TestSessionDetailListsQueuedMessages(t *testing.T) {
	s, srv := newTestServer(t)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	reached := make(chan struct{})
	_, err = ls.submit(turnPrompt{turnId: newTurnId(), resolve: func(ctx context.Context) string {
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

	session := srv.URL + "/v1/sessions/" + id
	image := postFor[serverapi.ImageUploadResponse](t, session+"/images", serverapi.ImageUploadRequest{Seq: 1, Mime: "image/png", Data: encodedPNG(t, 4, 4)})
	paste := postFor[serverapi.TextUploadResponse](t, session+"/texts", serverapi.TextUploadRequest{Data: []byte("one\ntwo\nthree")})
	text := "look at " + paste.Placeholder + " [Image #1]"
	sent := postFor[serverapi.MessageResponse](t, session+"/messages", serverapi.MessageRequest{
		Text:   text,
		Pastes: []serverapi.PasteRef{{Placeholder: paste.Placeholder, Id: paste.Id}},
		Images: []serverapi.ImageRef{{Placeholder: "[Image #1]", Path: image.Path, Mime: "image/png"}},
	})
	require.True(t, sent.Queued)
	require.True(t, ls.enqueueScheduled("job00001", "scheduled check", false))

	detail := getJSON[serverapi.SessionDetail](t, session)
	require.Len(t, detail.Queued, 1, "a schedule's prompt is nobody's message")
	queued := detail.Queued[0]
	require.Equal(t, text, queued.Text)
	require.Equal(t, sent.TurnId, queued.TurnId)
	require.Equal(t, []serverapi.PasteView{{Placeholder: paste.Placeholder, Id: paste.Id, Lines: 3, Bytes: 13}}, queued.Pastes)
	require.Len(t, queued.Images, 1)
	require.Equal(t, []serverapi.ImageRef{{Placeholder: "[Image #1]", Path: image.Path, Mime: "image/png"}}, queued.ImageRefs)
	require.Empty(t, detail.Steered)

	status, _ := do(t, http.MethodDelete, session+"/queued/"+sent.TurnId, nil)
	require.Equal(t, http.StatusNoContent, status)
	require.Empty(t, getJSON[serverapi.SessionDetail](t, session).Queued)
}

// An image sent without words waits listed, as the user_message its turn opens with will show it.
func TestAQueuedImageSentAloneIsListed(t *testing.T) {
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	image := ImageAttachment{Placeholder: "[Image #1]", Mime: "image/png", Data: encodedPNG(t, 4, 4)}

	queued := ls.queuedMessages([]turnPrompt{{turnId: "tn-image", images: []ImageAttachment{image}}, {turnId: "tn-wake", wake: true}})
	require.Len(t, queued, 1, "a turn no message started waits unlisted")
	require.Equal(t, "tn-image", queued[0].TurnId)
}

func TestDirectionCannotPassAQueuedMessage(t *testing.T) {
	s, srv := newTestServer(t)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	_, release := ls.agent.beginTurn()
	defer release()
	ls.mu.Lock()
	ls.turnActive = true
	ls.mu.Unlock()
	require.True(t, ls.enqueueScheduled("job00001", "scheduled check", false))

	session := srv.URL + "/v1/sessions/" + id
	first := postFor[serverapi.MessageResponse](t, session+"/messages", serverapi.MessageRequest{Text: "first"})
	require.True(t, first.Queued)
	direction := postFor[serverapi.DirectionResponse](t, session+"/direction", serverapi.DirectionRequest{Text: "second"})
	require.False(t, direction.Delivered)
	second := postFor[serverapi.MessageResponse](t, session+"/messages", serverapi.MessageRequest{Text: "second"})
	detail := getJSON[serverapi.SessionDetail](t, session)
	require.Empty(t, detail.Steered)
	require.Equal(t, []serverapi.PendingMessage{{Text: "first", TurnId: first.TurnId}, {Text: "second", TurnId: second.TurnId}}, detail.Queued)

	require.True(t, ls.withdrawQueued(first.TurnId))
	require.True(t, ls.withdrawQueued(second.TurnId))
	direction = postFor[serverapi.DirectionResponse](t, session+"/direction", serverapi.DirectionRequest{Text: "just the tests"})
	require.True(t, direction.Delivered, "scheduled work alone must not block steering")
}

// Direction the running turn has yet to hand the model is listed until it is.
func TestSessionDetailListsSteeredMessages(t *testing.T) {
	s, srv := newTestServer(t)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	_, release := ls.agent.beginTurn()
	defer release()

	session := srv.URL + "/v1/sessions/" + id
	steered := postFor[serverapi.DirectionResponse](t, session+"/direction", serverapi.DirectionRequest{Text: "also run the tests"})
	require.True(t, steered.Delivered)

	detail := getJSON[serverapi.SessionDetail](t, session)
	require.Equal(t, []serverapi.PendingMessage{{Text: "also run the tests", NoteId: steered.Id}}, detail.Steered)
	require.Empty(t, detail.Queued)

	require.Equal(t, []string{steered.Id}, ls.agent.withdrawUserNotes([]string{steered.Id}))
	require.Empty(t, getJSON[serverapi.SessionDetail](t, session).Steered)
}

func TestWithdrawDirectionAnnouncesOnlyWithdrawnNotes(t *testing.T) {
	s, srv := newTestServer(t)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	root := ls.agent
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: root.Model(), workspace: root.workspace, mode: root.engine.Mode()})
	require.True(t, root.registerSubagent(t.Context(), child.taskId, child, func() {}, root.currentSubagentEpoch()))

	first := root.queueUserNote(userNote{text: "first"})
	second := root.queueUserNote(userNote{text: "second"})
	sub := child.queueUserNote(userNote{text: "child"})
	withdraw := func(path string, ids ...string) []string {
		t.Helper()
		url := srv.URL + "/v1/sessions/" + id + path + "/direction/withdraw"
		return postFor[serverapi.DirectionWithdrawResponse](t, url, serverapi.DirectionWithdrawRequest{Ids: ids}).Withdrawn
	}
	require.Equal(t, []string{first.id, second.id}, withdraw("", first.id, "missing", second.id))
	require.Empty(t, withdraw("", first.id))
	require.Equal(t, []string{sub.id}, withdraw("/subagents/"+child.taskId, sub.id))

	events := feedEvents(ls, serverapi.EventUserNoteWithdrawn)
	require.Len(t, events, 3)
	require.Positive(t, events[0].Seq)
	require.Greater(t, events[1].Seq, events[0].Seq)
	require.Greater(t, events[2].Seq, events[1].Seq)
	require.Equal(t, []string{first.id, second.id, sub.id}, []string{events[0].NoteId, events[1].NoteId, events[2].NoteId})
	require.Equal(t, []string{"", "", child.taskId}, []string{events[0].Id, events[1].Id, events[2].Id})

	for range eventBufferCap {
		ls.emit(serverapi.StreamEvent{Type: "chunk"})
	}
	require.Empty(t, feedEvents(ls, serverapi.EventUserNoteWithdrawn))
	session := srv.URL + "/v1/sessions/" + id
	detail := getJSON[serverapi.SessionDetail](t, session)
	require.Greater(t, detail.LastSeq, events[2].Seq)
	require.Equal(t, []string{first.id, second.id}, detail.WithdrawnNoteIds)
	subDetail := getJSON[serverapi.SubagentDetail](t, session+"/subagents/"+child.taskId)
	require.Greater(t, subDetail.LastSeq, events[2].Seq)
	require.Equal(t, []string{sub.id}, subDetail.WithdrawnNoteIds)
}

func TestWithdrawnNoteSnapshotsKeepOnlyRecentIds(t *testing.T) {
	s, _ := newTestServer(t)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	var ids []string
	for range maxWithdrawnNoteIds + 1 {
		ids = append(ids, ls.agent.queueUserNote(userNote{text: "note"}).id)
	}
	ls.withdrawDirection(id, ls.agent, ids[:maxWithdrawnNoteIds])
	before, err := s.sessionDetail(id)
	require.NoError(t, err)
	ls.withdrawDirection(id, ls.agent, ids[maxWithdrawnNoteIds:])
	after, err := s.sessionDetail(id)
	require.NoError(t, err)
	require.Greater(t, after.LastSeq, before.LastSeq)
	require.Equal(t, ids[:maxWithdrawnNoteIds], before.WithdrawnNoteIds)
	require.Equal(t, ids[1:], after.WithdrawnNoteIds)

	freshId, _, err := s.clearSession(t.Context(), id, false, "")
	require.NoError(t, err)
	fresh, err := s.sessionDetail(freshId)
	require.NoError(t, err)
	require.Empty(t, fresh.WithdrawnNoteIds)
}

// A queued message's skill or command can be reread before its turn, which refuses it for a remote sender as sending
// it then would, while the same queue at the host runs.
func TestQueuedMessageWhoseCommandGainedAPlaceholder(t *testing.T) {
	for _, kind := range []string{"skill", "command"} {
		for _, remote := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/remote=%t", kind, remote), func(t *testing.T) {
				q := newHeldQueue(t)
				define := func(body string) {
					t.Helper()
					if kind == "skill" {
						writeSkill(t, filepath.Join(q.rig.home, ".agents", "skills"), "prep", body)
					} else {
						dir := filepath.Join(q.rig.home, ".claude", "commands")
						require.NoError(t, os.MkdirAll(dir, 0o755))
						writeTestFile(t, filepath.Join(dir, "prep.md"), body)
					}
					q.ls.agent.ReloadSkills(t.Context())
				}
				define("prepare-the-release")
				prep := q.send(t, "/prep for friday", remote)
				after := q.send(t, "then write the changelog", remote)
				define("prepare-the-release !`touch ran`")
				q.release()
				awaitTurnsSettled(t, q.ls)

				require.Equal(t, []string{"hold the session", "/prep for friday", "then write the changelog"}, shownMessages(q.ls))
				ran := filepath.Join(q.rig.ws, "ran")
				if !remote {
					require.FileExists(t, ran)
					require.Empty(t, feedEvents(q.ls, "error"))
					require.Len(t, q.modelRead("prepare-the-release"), 2, "the skill's turn, then the one that follows it")
					return
				}
				require.NoFileExists(t, ran, "a command the sender couldn't see ran")
				require.Empty(t, q.modelRead("/prep for friday", "prepare-the-release"), "the model read a refused message")
				_, refusal := q.ls.resolveUserPrompt(t.Context(), "/prep for friday", true)
				require.ErrorIs(t, refusal, errHostOnly)
				ends := turnEnds(q.ls, prep)
				require.Len(t, ends, 1)
				require.Equal(t, "error", ends[0].Type)
				require.Equal(t, refusal.Error(), ends[0].Content)
				ends = turnEnds(q.ls, after)
				require.Len(t, ends, 1)
				require.Equal(t, "done", ends[0].Type, "the message queued behind the refused one didn't run")

				require.Empty(t, q.ls.agent.skillRuntime.ActiveRecords())
				_, pending := q.ls.agent.takePendingCommand()
				require.False(t, pending)
				detail, err := q.rig.server.sessionDetail(q.ls.id)
				require.NoError(t, err)
				require.Equal(t, []string{"hold the session", "then write the changelog"}, userTexts(detail.History))
				_, saved, _, err := LoadSession(q.ls.id)
				require.NoError(t, err)
				require.Equal(t, []string{"hold the session", "then write the changelog"}, userTexts(messagesToHistory(saved, nil)))

				q.send(t, "/prep for friday", false)
				awaitTurnsSettled(t, q.ls)
				require.FileExists(t, ran, "the host couldn't send the message itself")
			})
		}
	}
}

// The commands compiled into a built-in skill never count, nor does a prompt command.
func TestQueuedRemoteBuiltInsStillRun(t *testing.T) {
	setTestHome(t)
	reads := map[string]string{"/loop 5m check the build": "optional interval and optional prompt"}
	for name, skill := range loadSkills(t.TempDir()) {
		if skilldef.DeclaresShell(skill.Body) {
			reads["/"+name] = "skill_activation id="
		}
	}
	require.Greater(t, len(reads), 1, "no built-in skill runs commands of its own")
	for text, want := range reads {
		t.Run(text, func(t *testing.T) {
			q := newHeldQueue(t)
			gitInit(t, q.rig.ws)
			turnId := q.send(t, text, true)
			q.ls.agent.ReloadSkills(t.Context())
			q.release()
			awaitTurnsSettled(t, q.ls)
			ends := turnEnds(q.ls, turnId)
			require.Len(t, ends, 1)
			require.Equal(t, "done", ends[0].Type, ends[0].Content)
			require.Len(t, q.modelRead(want), 1)
		})
	}
}

// A refused turn is a turn's end like any other: a standing goal is checked and the session goes idle.
func TestRefusedMessageHandsTheSessionBackToItsGoal(t *testing.T) {
	q := newHeldQueue(t)
	q.release()
	awaitTurnsSettled(t, q.ls)
	require.True(t, q.ls.waitPumpsSettled(20*time.Second))
	skills := filepath.Join(q.rig.home, ".agents", "skills")
	writeSkill(t, skills, "prep", "prepare-the-release")
	q.ls.agent.ReloadSkills(t.Context())
	prep, err := q.ls.resolveUserPrompt(t.Context(), "/prep", true)
	require.NoError(t, err)
	prep.turnId = newTurnId()
	writeSkill(t, skills, "prep", "prepare-the-release !`touch ran`")
	q.ls.agent.ReloadSkills(t.Context())
	_, _, err = q.ls.agent.setGoal("the release is prepared")
	require.NoError(t, err)

	_, err = q.ls.submit(prep)
	require.NoError(t, err)
	testwait.For(t, "the goal to be checked and met", func() bool { return q.checks.Load() == 1 && !q.ls.agent.GoalStatus().Active })
	testwait.For(t, "the session to go idle", func() bool { return q.ls.status() == serverapi.SessionStatusIdle })
	ends := turnEnds(q.ls, prep.turnId)
	require.Len(t, ends, 1)
	require.Equal(t, "error", ends[0].Type)
	require.Equal(t, ends[0].Content, q.ls.failure())
	require.False(t, q.ls.busy(time.Now()))
	detail, err := q.rig.server.sessionDetail(q.ls.id)
	require.NoError(t, err)
	require.Equal(t, []string{"hold the session"}, userTexts(detail.History))
}

// heldQueue is a session whose first turn waits on its model until release, so messages sent meanwhile queue. Both its
// mode and the remote ceiling let commands run unasked.
type heldQueue struct {
	rig     *clientTestRig
	ls      *liveSession
	release func()
	checks  atomic.Int32

	mu   sync.Mutex
	read []string
}

func newHeldQueue(t *testing.T) *heldQueue {
	t.Helper()
	released := make(chan struct{})
	q := &heldQueue{release: sync.OnceFunc(func() { close(released) })}
	q.rig, q.ls = workflowRig(t, "native", func(request workflowRequest) workflowReply {
		if request.Check {
			q.checks.Add(1)
			return workflowReply{Text: `{"ok":true,"reason":"prepared"}`}
		}
		q.mu.Lock()
		q.read = append(q.read, request.Body)
		first := len(q.read) == 1
		q.mu.Unlock()
		if first {
			holdReply(request, released)
		}
		return workflowReply{Text: "answered"}
	}, func(_ *clientTestRig, request *serverapi.CreateSessionRequest) {
		noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode("bypass-permissions"))
		request.RemoteControl = new(true)
	})
	t.Cleanup(q.release)
	q.send(t, "hold the session", false)
	testwait.For(t, "the first turn to reach the model", func() bool { return len(q.modelRead("hold the session")) == 1 })
	return q
}

func (q *heldQueue) send(t *testing.T, text string, remote bool) (turnId string) {
	t.Helper()
	sent, err := q.rig.server.sendMessage(t.Context(), q.ls.id, serverapi.MessageRequest{Text: text}, remote)
	require.NoError(t, err)
	return sent.TurnId
}

// modelRead is the turns' requests that hold any of texts.
func (q *heldQueue) modelRead(texts ...string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(q.read), func(body string) bool {
		return !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(body, text) })
	})
}

func shownMessages(ls *liveSession) []string {
	var shown []string
	for _, ev := range feedEvents(ls, serverapi.EventUserMessage) {
		shown = append(shown, ev.Content)
	}
	return shown
}

func turnEnds(ls *liveSession, turnId string) []serverapi.StreamEvent {
	ends := append(feedEvents(ls, "done"), feedEvents(ls, "error")...)
	return slices.DeleteFunc(ends, func(ev serverapi.StreamEvent) bool { return ev.TurnId != turnId || ev.Id != "" })
}
