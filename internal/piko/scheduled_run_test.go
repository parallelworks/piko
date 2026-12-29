package piko

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A scheduled task's prompt is the schedule's on the feed, in the history and once reloaded, so no window draws it as the person's message.
func TestScheduledPromptReadsAsTheSchedules(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		want     *serverapi.ScheduledRun
	}{
		{name: "a fixed task", id: "a82adb24", want: &serverapi.ScheduledRun{TaskId: "a82adb24"}},
		{name: "a self-paced loop's wakeup", id: selfPacedID, want: &serverapi.ScheduledRun{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, sseText("done"))
			}))
			t.Cleanup(model.Close)
			rig := newClientTestRigWithModel(t, model.URL)
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/model", PermissionMode: "accept-edits"}, false, false)
			require.NoError(t, err)
			skipModelMetadata(ls.agent)
			suppressAutoName(ls.agent)
			events, _, unwatch := ls.watch(0, false)
			t.Cleanup(unwatch)

			_, err = ls.submit(turnPrompt{text: "a person's prompt"})
			require.NoError(t, err)
			awaitTurnsSettled(t, ls)
			require.True(t, ls.enqueueScheduled(tc.id, "check the open PRs", false))
			var echoed []serverapi.StreamEvent
			testwait.For(t, "both turns' user_message", func() bool {
				for {
					select {
					case ev := <-events:
						if ev.Type == serverapi.EventUserMessage {
							echoed = append(echoed, ev)
						}
					default:
						return len(echoed) == 2
					}
				}
			})
			awaitTurnsSettled(t, ls)
			assert.Nil(t, echoed[0].Scheduled, "a person's prompt names no schedule")
			assert.Equal(t, tc.want, echoed[1].Scheduled)

			// The terminal adopts a turn by its id and drops events with none, so the schedule's line must carry one.
			pump, runner := newTestPump(t)
			pump.dispatch(echoed[1])
			select {
			case msg := <-runner.UIEvents():
				drawn, ok := msg.(tui.ForeignMessageMsg)
				require.True(t, ok, "the terminal got %#v, want the schedule's prompt", msg)
				assert.Equal(t, tc.want, drawn.Scheduled)
			default:
				t.Fatal("the terminal dropped the schedule's prompt")
			}

			requireScheduled := func(t *testing.T, history []serverapi.HistoryItem) {
				t.Helper()
				users := userItems(history)
				require.Len(t, users, 2)
				assert.Nil(t, users[0].Scheduled)
				assert.Equal(t, "check the open PRs", users[1].Text)
				assert.Equal(t, tc.want, users[1].Scheduled)
			}
			detail, err := ls.server.sessionDetail(ls.id)
			require.NoError(t, err)
			requireScheduled(t, detail.History)
			_, messages, _, err := LoadSession(ls.agent.SessionId())
			require.NoError(t, err)
			requireScheduled(t, messagesToHistory(messages, nil))
		})
	}
}

// A scheduled prompt that failed before the model read it is kept for show, still as the schedule's.
func TestDroppedScheduledPromptStaysTheSchedules(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	a.promptDropped = true
	a.recordTurnError(withScheduledTurn(t.Context(), "a82adb24", ""), "check the open PRs", "", nil, nil, errors.New("the gateway refused it"))

	users := userItems(a.ConversationHistory())
	require.Len(t, users, 1)
	assert.Equal(t, &serverapi.ScheduledRun{TaskId: "a82adb24"}, users[0].Scheduled)
}

// No window takes back a scheduled prompt stopped before the model read it, so the session keeps
// it with its stop, as every window drew them, live and once reloaded, and the conversation leaves it out.
func TestStoppedScheduledPromptStaysWithItsStop(t *testing.T) {
	t.Run("by a person", func(t *testing.T) {
		requireStoppedScheduleKept(t, func(ls *liveSession) { ls.interrupt() }, serverapi.InterruptedMarker)
	})
	t.Run("by the daemon", func(t *testing.T) {
		requireStoppedScheduleKept(t, func(ls *liveSession) { ls.server.shutdownAll(reasonOther) }, "[Request interrupted because the piko daemon stopped.]")
	})
}

func requireStoppedScheduleKept(t *testing.T, stopTurn func(ls *liveSession), marker string) {
	t.Helper()
	arrived, done := make(chan struct{}, 1), make(chan struct{})
	var completions atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The person's turn that set the schedule up is answered; the scheduled one waits until it is stopped.
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") || completions.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, sseText("done"))
			return
		}
		select {
		case arrived <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-done:
		}
	}))
	t.Cleanup(model.Close)
	t.Cleanup(func() { close(done) })
	rig := newClientTestRigWithModel(t, model.URL)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/model", PermissionMode: "accept-edits"}, false, false)
	require.NoError(t, err)
	skipModelMetadata(ls.agent)
	suppressAutoName(ls.agent)

	_, err = ls.submit(turnPrompt{text: "a person's prompt"})
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	require.True(t, ls.enqueueScheduled("a82adb24", "check the open PRs", false))
	testwait.For(t, "the scheduled turn to reach the model", func() bool { return len(arrived) > 0 })
	stopTurn(ls)
	awaitTurnsSettled(t, ls)

	requireKept := func(t *testing.T, history []serverapi.HistoryItem) {
		t.Helper()
		at := slices.IndexFunc(history, func(it serverapi.HistoryItem) bool { return it.Scheduled != nil })
		require.GreaterOrEqual(t, at, 0, "the scheduled prompt was dropped: %+v", history)
		assert.Equal(t, "check the open PRs", history[at].Text)
		assert.Equal(t, &serverapi.ScheduledRun{TaskId: "a82adb24"}, history[at].Scheduled)
		require.Greater(t, len(history), at+1, "the stop was dropped")
		stop := history[at+1]
		assert.Equal(t, "assistant", stop.Kind)
		assert.Equal(t, marker, stop.Text)
		assert.NotEmpty(t, stop.TurnId, "a window that seeds from this must know which turn's stop it already drew")
	}
	detail, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	requireKept(t, detail.History)
	session, messages, _, err := LoadSession(ls.agent.SessionId())
	require.NoError(t, err)
	requireKept(t, messagesToHistory(mergeDisplayHistory(messages, session.displayHistory, 0), nil))
	assert.False(t, slices.ContainsFunc(ls.agent.Messages(), func(m parallelworks.ChatMessage) bool {
		text := chatcontent.Text(m.Content)
		return strings.Contains(text, "check the open PRs") || strings.Contains(text, "[Request interrupted")
	}), "the model never read the prompt, so its conversation holds neither it nor the stop")
}

// A stop can land after the turn's user_message and before its agent runs, as a scheduled skill expands: the
// windows drew the schedule's line and the turn ends with no stop of its own, so the session keeps just the prompt.
// A person's prompt goes back to its window, so the session keeps nothing of it.
func TestScheduledPromptStoppedBeforeItsAgentRanStays(t *testing.T) {
	s, _ := newTestServer(t)
	for _, tc := range []struct {
		name, id, sent, shown string
		want                  *serverapi.ScheduledRun
	}{
		{name: "a scheduled task", id: "a82adb24", shown: "check the open PRs", want: &serverapi.ScheduledRun{TaskId: "a82adb24"}},
		{name: "a scheduled skill, kept as it was sent", id: "a82adb24", sent: "/deploy prod", shown: "/deploy prod", want: &serverapi.ScheduledRun{TaskId: "a82adb24"}},
		{name: "a person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
			require.NoError(t, err)
			turnId := newTurnId()
			ls.mu.Lock()
			ls.turnActive = true
			ls.turnId = turnId
			ls.mu.Unlock()
			ls.agent.announcePrompt(serverapi.HistoryItem{Kind: "user", Text: "check the open PRs", TurnId: turnId, Scheduled: tc.want})
			ctx, cancel := context.WithCancel(withScheduledTurn(t.Context(), tc.id, tc.sent))
			cancel()

			require.Nil(t, ls.beginTurnStream(ctx, "check the open PRs", nil, nil))
			done := feedEvents(ls, "done")
			require.Len(t, done, 1)
			assert.Equal(t, turnId, done[0].TurnId)
			assert.True(t, done[0].Interrupted)
			detail, err := s.sessionDetail(ls.id)
			require.NoError(t, err)
			require.GreaterOrEqual(t, detail.LastSeq, done[0].Seq)
			assert.Empty(t, detail.TurnId)
			if tc.want == nil {
				assert.Empty(t, detail.History, "a snapshot past done must not show a prompt that was handed back")
				return
			}
			require.Len(t, detail.History, 1)
			assert.Equal(t, tc.shown, detail.History[0].Text)
			assert.Equal(t, tc.want, detail.History[0].Scheduled)
			assert.Empty(t, detail.History[0].TurnId, "the schedule was kept, not announced")
		})
	}
}

// A subagent's turn runs under its parent's, so it must not take the schedule's mark for its own task prompt.
func TestSubagentPromptIsNotTheSchedules(t *testing.T) {
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	child := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SubagentDepth: 1})
	child.parentRoot = root
	child.promptDropped = true
	child.recordTurnError(withScheduledTurn(t.Context(), "a82adb24", ""), "the task", "", nil, nil, errors.New("failed"))

	users := userItems(child.ConversationHistory())
	require.Len(t, users, 1)
	assert.Nil(t, users[0].Scheduled)
}

// A schedule that sends a skill or /loop is drawn as it sent it, not as the prompt it expanded to, so its line opens to the same words live and reloaded.
func TestScheduledSlashPromptReadsAsTheScheduleSentIt(t *testing.T) {
	for _, sent := range []string{"/deploy prod", "/loop"} {
		t.Run(sent, func(t *testing.T) {
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, sseText("done"))
			}))
			t.Cleanup(model.Close)
			rig := newClientTestRigWithModel(t, model.URL)
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/model", PermissionMode: "accept-edits"}, false, false)
			require.NoError(t, err)
			skipModelMetadata(ls.agent)
			suppressAutoName(ls.agent)
			ls.agent.replaceSkillState(map[string]skilldef.Skill{
				"deploy": {Name: "deploy", Description: "deploy safely", UserInvocable: true, Body: "Deploy $ARGUMENTS with care.", Source: skilldef.SourceUser},
			}, nil, nil, ls.agent.workspace)

			require.True(t, ls.enqueueScheduled("a82adb24", sent, false))
			testwait.For(t, "the scheduled turn", func() bool { return len(ls.agent.RewindCheckpoints()) == 1 })
			awaitTurnsSettled(t, ls)
			require.NotContains(t, slices.Collect(func(yield func(string) bool) {
				for _, m := range ls.agent.Messages() {
					if m.Role == "user" && !yield(chatcontent.Text(m.Content)) {
						return
					}
				}
			}), sent, "the model got the expanded prompt, so the history must not rebuild the line from it")

			requireSent := func(t *testing.T, history []serverapi.HistoryItem) {
				t.Helper()
				users := userItems(history)
				require.Len(t, users, 1)
				assert.Equal(t, sent, users[0].Text)
				assert.Equal(t, &serverapi.ScheduledRun{TaskId: "a82adb24"}, users[0].Scheduled)
			}
			detail, err := ls.server.sessionDetail(ls.id)
			require.NoError(t, err)
			requireSent(t, detail.History)
			_, messages, _, err := LoadSession(ls.agent.SessionId())
			require.NoError(t, err)
			requireSent(t, messagesToHistory(messages, nil))
		})
	}
}
