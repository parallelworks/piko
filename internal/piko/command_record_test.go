package piko

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

const (
	approvedAction = "git push origin main"
	goalAsked      = "<command-input>/goal</command-input>"
)

// recordSession is a daemon's session whose model holds a request while asked to.
type recordSession struct {
	rig        *clientTestRig
	ls         *liveSession
	hold, held atomic.Bool
	release    chan struct{}
}

func newRecordSession(t *testing.T) *recordSession {
	t.Helper()
	s := &recordSession{release: make(chan struct{})}
	s.rig, s.ls = workflowRig(t, "native", func(r workflowRequest) workflowReply {
		if s.hold.CompareAndSwap(true, false) {
			s.held.Store(true)
			select {
			case <-s.release:
			case <-r.Context.Done():
			}
		}
		return workflowReply{Text: "reply"}
	})
	// Enough for /compact to have something to summarize.
	for range DefaultPreserveMessages {
		s.say(t, "go on")
	}
	return s
}

func (s *recordSession) say(t *testing.T, text string) {
	t.Helper()
	_, err := s.ls.submit(turnPrompt{text: text})
	require.NoError(t, err)
	awaitTurnsSettled(t, s.ls)
}

// post asks the daemon as a window does.
func (s *recordSession) post(ctx context.Context, route string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	_, err = s.send(ctx, s.ls.currentId(), route, "application/json", data)
	return err
}

// send is post for a window that knows the session by an id it can have left, answering with what the daemon said.
func (s *recordSession) send(ctx context.Context, session, route, kind string, body []byte) (answer string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.rig.httpServer.URL+"/v1/sessions/"+session+"/"+route, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", kind)
	resp, err := s.rig.httpServer.Client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err == nil && resp.StatusCode >= http.StatusMultipleChoices {
		err = fmt.Errorf("%s: %s", resp.Status, data)
	}
	return string(data), err
}

// busyWith are what holds the session as a turn does, and ends without handing over what was recorded meanwhile.
var busyWith = map[string]func(t *testing.T, s *recordSession, meanwhile func()){
	"compact": func(t *testing.T, s *recordSession, meanwhile func()) {
		s.hold.Store(true)
		done := make(chan error, 1)
		go func() { done <- s.post(t.Context(), "compact", serverapi.CompactRequest{}) }()
		testwait.For(t, "the summary to be asked for", func() bool { return s.held.Load() || len(done) > 0 })
		require.Empty(t, done, "the compaction ended early")
		meanwhile()
		close(s.release)
		require.NoError(t, <-done)
		require.True(t, s.ls.agent.Compacted())
	},
	"an interrupted ! command": func(t *testing.T, s *recordSession, meanwhile func()) {
		started := filepath.Join(t.TempDir(), "started")
		ctx, interrupt := context.WithCancel(t.Context())
		defer interrupt()
		done := make(chan error, 1)
		go func() {
			done <- s.post(ctx, "shell", serverapi.ShellRequest{Command: "touch '" + started + "'; while :; do sleep 0.05; done"})
		}()
		testwait.For(t, "the command to run", func() bool {
			_, err := os.Stat(started)
			return err == nil
		})
		meanwhile()
		interrupt()
		require.ErrorIs(t, <-done, context.Canceled)
		testwait.For(t, "the command to end", func() bool { return !s.ls.agent.turnActive() })
	},
}

func denyAction(a *Agent) (id string) {
	a.deniedActions.add(a.SessionId(), a.cwd(), approval.Request{Tool: "Bash", Args: json.RawMessage(`{"command":"` + approvedAction + `"}`)}, "")
	return a.ReviewDenials()[0].Id
}

// recordedAs runs a command as a window does, and names what its record holds.
var recordedAs = map[string]func(t *testing.T, s *recordSession) string{
	"approve": func(t *testing.T, s *recordSession) string {
		require.NoError(t, s.post(t.Context(), "review-denials/"+denyAction(s.ls.agent)+"/approve", struct{}{}))
		return approvedAction
	},
	"goal": func(t *testing.T, s *recordSession) string {
		require.NoError(t, s.post(t.Context(), "goal", serverapi.GoalRequest{}))
		return goalAsked
	},
}

func textsOf(messages []parallelworks.ChatMessage) []string {
	texts := make([]string, len(messages))
	for i, m := range messages {
		texts[i] = chatcontent.Text(m.Content)
	}
	return texts
}

// placesOf are the positions of the messages holding text.
func placesOf(messages []string, text string) (places []int) {
	for i, m := range messages {
		if strings.Contains(m, text) {
			places = append(places, i)
		}
	}
	return places
}

// countedApprovals counts what the auto-reviewer takes for the person's own approval.
func countedApprovals(a *Agent) (n int) {
	for _, e := range reviewEntries(a.Messages(), true) {
		if e.user && strings.HasPrefix(e.text, "person via /approve: ") {
			n++
		}
	}
	return n
}

// A command recorded while the session is busy waits for the next turn. After a /clear that turn is another conversation's.
func TestACommandRecordedWhileTheSessionIsBusyStaysInItAcrossAClear(t *testing.T) {
	for busy, during := range busyWith {
		for command, record := range recordedAs {
			t.Run(busy+"/"+command, func(t *testing.T) {
				s := newRecordSession(t)
				left := s.ls.currentId()
				var text string
				during(t, s, func() { text = record(t, s) })
				require.Empty(t, placesOf(textsOf(s.ls.agent.Messages()), text), "nothing has taken the record yet")

				require.NoError(t, s.post(t.Context(), "clear", serverapi.ClearRequest{}))
				require.NotEqual(t, left, s.ls.currentId())
				require.Len(t, placesOf(savedMessages(t, left), text), 1, "the session it was filed in holds it once /clear is done")

				s.say(t, "a new conversation")
				require.Empty(t, placesOf(textsOf(s.ls.agent.snapshotTranscript()), text), "the next conversation got the record")
				require.Empty(t, placesOf(savedMessages(t, s.ls.currentId()), text), "the next session's file got the record")
				require.Zero(t, countedApprovals(s.ls.agent), "an approval counts in a conversation it wasn't given in")

				opened, err := s.rig.server.ensureLive(left, "", false)
				require.NoError(t, err)
				require.Len(t, placesOf(textsOf(opened.agent.snapshotTranscript()), text), 1)
				if command == "approve" {
					require.Equal(t, 1, countedApprovals(opened.agent), "the approval counts where it was given")
				}
			})
		}
	}
}

// Without a /clear, the next turn takes the records, once and in the order they were filed.
func TestCommandsRecordedWhileTheSessionIsBusyJoinTheNextTurnInOrder(t *testing.T) {
	for busy, during := range busyWith {
		t.Run(busy, func(t *testing.T) {
			s := newRecordSession(t)
			during(t, s, func() {
				recordedAs["approve"](t, s)
				recordedAs["goal"](t, s)
			})
			s.say(t, "go on")
			for where, messages := range map[string][]string{"conversation": textsOf(s.ls.agent.Messages()), "file": savedMessages(t, s.ls.currentId())} {
				approved, asked := placesOf(messages, approvedAction), placesOf(messages, goalAsked)
				require.Len(t, approved, 1, where)
				require.Len(t, asked, 1, where)
				require.Less(t, approved[0], asked[0], where)
			}
			require.Equal(t, 1, countedApprovals(s.ls.agent))
		})
	}
}

// An approval is for the conversation its action was denied in, even with a /clear between the two.
func TestAnApprovalIsRecordedWhereItsActionWasDenied(t *testing.T) {
	agent := savedSession(t)
	left, next, id := agent.SessionId(), NewSessionId(), denyAction(agent)

	agent.deniedActions.mu.Lock()
	approved := make(chan error, 1)
	go func() { approved <- agent.ApproveReviewDenial(id) }()
	awaitLockWait(t, "ApproveReviewDenial")
	agent.startFreshSession(next)
	agent.deniedActions.mu.Unlock()
	require.NoError(t, <-approved)

	require.Contains(t, sessionFileText(t, left), approvedAction)
	require.Empty(t, sessionFileText(t, next))
	require.Zero(t, countedApprovals(agent))
}

// A record that would join the queue just after /clear emptied it goes to its session's file at once.
func TestARecordQueuedAsTheIdChangesGoesToItsSession(t *testing.T) {
	agent := savedSession(t)
	left, next := agent.SessionId(), NewSessionId()
	release, ok := agent.tryBeginTurn()
	require.True(t, ok)
	defer release()

	agent.notesMu.Lock()
	filed := make(chan struct{})
	go func() {
		defer close(filed)
		agent.RecordCommandOutput("fork", "", filedLate)
	}()
	awaitLockWait(t, "queueCommandRecord")
	agent.headerMu.Lock()
	agent.setSessionIdLocked(next)
	agent.session, agent.headerSaved = nil, false
	agent.headerMu.Unlock()
	agent.notesMu.Unlock()
	<-filed

	require.True(t, savesLateLine(t, left))
	require.Empty(t, sessionFileText(t, next))
	require.False(t, showsLateLine(agent))
}

// recordBusy records a command while something holds the session as a turn does.
func recordBusy(t *testing.T, a *Agent, output string) {
	t.Helper()
	release, ok := a.tryBeginTurn()
	require.True(t, ok)
	defer release()
	require.False(t, a.RecordCommandOutput("fork", "", output))
}

func TestRecordsWaitingInTwoSessionsGoToTheirOwn(t *testing.T) {
	agent := savedSession(t)
	first, second, third := agent.SessionId(), NewSessionId(), NewSessionId()

	recordBusy(t, agent, "of the first")
	agent.startFreshSession(second)
	require.NoError(t, agent.saveHeader())
	recordBusy(t, agent, "of the second")
	agent.startFreshSession(third)

	require.Len(t, placesOf(savedMessages(t, first), "of the first"), 1)
	require.NotContains(t, sessionFileText(t, first), "of the second")
	require.Len(t, placesOf(savedMessages(t, second), "of the second"), 1)
	require.NotContains(t, sessionFileText(t, second), "of the first")
	require.Empty(t, sessionFileText(t, third))
}

func TestAWaitingRecordStartsNoFileForASessionWithoutOne(t *testing.T) {
	for name, lose := range map[string]func(t *testing.T, a *Agent){
		"nothing sent": func(*testing.T, *Agent) {},
		"deleted": func(t *testing.T, a *Agent) {
			require.NoError(t, a.saveHeader())
			path, err := sessionFilePath(a.SessionId())
			require.NoError(t, err)
			require.NoError(t, os.Remove(path))
		},
	} {
		t.Run(name, func(t *testing.T) {
			setTestHome(t)
			agent := NewAgent(AgentConfig{Model: "me:test/model", SessionId: NewSessionId()})
			left, next := agent.SessionId(), NewSessionId()
			recordBusy(t, agent, filedLate)
			lose(t, agent)
			agent.startFreshSession(next)
			require.Empty(t, sessionFileText(t, left))
			require.Empty(t, sessionFileText(t, next))
		})
	}
}
