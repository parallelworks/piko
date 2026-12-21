package piko

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const testRecap = "Building the session recap; next, run the tests."

func recapTestConversation() []parallelworks.ChatMessage {
	return []parallelworks.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "add a session recap"},
		{Role: "assistant", Content: "Reading the turn line first.", ToolCalls: []parallelworks.ToolCall{{ID: new("call_1"), Function: parallelworks.FunctionCall{Name: "Read", Arguments: `{"path":"turn_end.go"}`}}}},
		{Role: "tool", ToolCallID: new("call_1"), Content: "package code // tool output"},
		{Role: "user", Content: "keep it cheap"},
		{Role: "assistant", Content: "It reads an excerpt."},
	}
}

// newRecapSession hosts a session whose model answers every completion request with respond and records each body.
func newRecapSession(t *testing.T, respond func(body string) (int, string)) (*liveSession, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	completions := sseHandler(func(body string) (int, string) {
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		return respond(body)
	})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A session loads the model catalog as it starts; only the completions are served by respond.
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		completions(w, r)
	}))
	t.Cleanup(model.Close)
	s, _ := newTestServerFor(t, model.URL)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	ls.agent.SetMessages(recapTestConversation(), nil)
	return ls, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bodies)
	}
}

func recapEmitted(ls *liveSession) []string {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	var recaps []string
	for _, ev := range ls.events {
		if ev.Type == serverapi.EventRecap {
			recaps = append(recaps, ev.Content)
		}
	}
	return recaps
}

// A recap's frame names the reply its record is in: after a typed command, the reply that follows it; on messages written
// before replies were named, none.
func TestARecapNamesTheReplyItsRecordIsIn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		command bool
	}{
		{name: "after the conversation"},
		{name: "after a typed command", command: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls, _ := newRecapSession(t, func(string) (int, string) { return http.StatusOK, sseText(testRecap) })
			if tc.command && !ls.agent.RecordCommandOutput("fork", "", "Forked as a new session") {
				t.Fatal("the command was not recorded")
			}
			ls.recap(t.Context())

			var filed []string
			for _, item := range ls.agent.ConversationHistory() {
				if item.Kind == "recap" {
					filed = append(filed, item.ReplyId)
				}
			}
			var sent []string
			ls.mu.Lock()
			for _, ev := range ls.events {
				if ev.Type == serverapi.EventRecap {
					sent = append(sent, ev.ReplyId)
				}
			}
			ls.mu.Unlock()
			if len(filed) != 1 || !slices.Equal(sent, filed) {
				t.Fatalf("recap sent in replies %q, filed in %q, want one, alike", sent, filed)
			}
			if tc.command && filed[0] == "" {
				t.Fatal("a recap after a command names no reply, so a reader can't tell where it goes")
			}
		})
	}
}

func TestRecapIsDueAfterEnoughNewConversation(t *testing.T) {
	user := func(text string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "user", Content: text}
	}
	reply := parallelworks.ChatMessage{Role: "assistant", Content: "ok"}
	result := parallelworks.ChatMessage{Role: "tool", Content: "output"}
	recapped := reply
	markRecap(&recapped, "earlier recap")
	for _, tc := range []struct {
		name         string
		conversation []parallelworks.ChatMessage
		want         bool
	}{
		{name: "two prompts", conversation: []parallelworks.ChatMessage{user("a"), reply, user("b"), reply}},
		{name: "a tool result counts as the third", conversation: []parallelworks.ChatMessage{user("a"), reply, result, user("b"), reply}, want: true},
		{name: "the harness's own messages don't count", conversation: []parallelworks.ChatMessage{user("a"), user(compactSummaryMarker + "\n\nsummary"), user(systemReminder("context")), user("b"), reply}},
		{name: "one message since the last recap", conversation: []parallelworks.ChatMessage{user("a"), user("b"), recapped, user("c"), reply}},
		{name: "two since the last recap", conversation: []parallelworks.ChatMessage{user("a"), user("b"), recapped, user("c"), reply, user("d"), reply}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := recapDue(tc.conversation); got != tc.want {
				t.Fatalf("recapDue = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRecapIsWrittenOnlyWhenNothingWouldOutdateIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(ls *liveSession)
	}{
		{name: "nothing in the way"},
		{name: "a turn running", set: func(ls *liveSession) { ls.turnActive = true }},
		{name: "a recap already being written", set: func(ls *liveSession) { ls.recapCancel = func() {} }},
		{name: "three failures since the last turn", set: func(ls *liveSession) { ls.recapFailures = recapMaxFailures }},
		{name: "a background agent pending", set: func(ls *liveSession) { ls.agent.backgroundRuns = map[string]bool{"task-1": true} }},
		{name: "a goal working", set: func(ls *liveSession) {
			ls.agent.goal = &sessionGoal{state: goalActive, startedAt: time.Now()}
		}},
		{name: "a scheduled wake-up", set: func(ls *liveSession) {
			ls.schedules.self = &selfPacedWake{Prompt: "check the build", Next: time.Now().Add(time.Hour)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls, bodies := newRecapSession(t, func(string) (int, string) { return http.StatusOK, sseText(testRecap) })
			if tc.set != nil {
				tc.set(ls)
			}
			ls.recap(t.Context())

			if tc.set != nil {
				if got := recapEmitted(ls); len(got) != 0 || len(bodies()) != 0 {
					t.Fatalf("emitted %q after %d model requests, want the recap held back", got, len(bodies()))
				}
				return
			}
			if got := recapEmitted(ls); !slices.Equal(got, []string{testRecap}) {
				t.Fatalf("emitted %q, want the recap", got)
			}
		})
	}
}

func TestRecapIsNotWrittenWhileRecapsAreOff(t *testing.T) {
	ls, bodies := newRecapSession(t, func(string) (int, string) { return http.StatusOK, sseText(testRecap) })
	if err := settings.SaveCodeRecap(false); err != nil {
		t.Fatal(err)
	}
	ls.recap(t.Context())
	if got := recapEmitted(ls); len(got) != 0 || len(bodies()) != 0 {
		t.Fatalf("emitted %q after %d model requests with recaps off, want none", got, len(bodies()))
	}
}

func TestRecapReadsOnlyPromptsAndReplies(t *testing.T) {
	request := recapRequest(recapTestConversation())
	if !strings.Contains(request, "keep it cheap") || strings.Contains(request, "tool output") || strings.Contains(request, "turn_end.go") {
		t.Fatalf("the recap read more than the prompts and replies:\n%s", request)
	}
}

func TestRecapStaysAfterItsTurnLineAndNeverReachesTheModel(t *testing.T) {
	ls, bodies := newRecapSession(t, func(body string) (int, string) {
		if strings.Contains(body, "has been away") {
			return http.StatusOK, sseText(testRecap)
		}
		return http.StatusOK, sseText("going on")
	})
	conversation := recapTestConversation()
	for _, msg := range conversation[1:] {
		if err := AppendMessageAs(ls.agent.sessionId, msg, ""); err != nil {
			t.Fatal(err)
		}
	}
	if !ls.agent.recordTurnEnd(serverapi.TurnEnd{DurationMs: 2_000, EndedAt: time.Now()}) {
		t.Fatal("the turn kept no line")
	}
	ls.recap(t.Context())

	_, saved, _, err := LoadSession(ls.agent.sessionId)
	if err != nil {
		t.Fatal(err)
	}
	for name, messages := range map[string][]parallelworks.ChatMessage{"live": ls.agent.snapshotMessages(), "saved": saved} {
		history := messagesToHistory(messages, nil)
		var tail []string
		for _, item := range history[len(history)-3:] {
			tail = append(tail, item.Kind+":"+item.Text)
		}
		if want := []string{"assistant:It reads an excerpt.", "turn_end:", "recap:" + testRecap}; !slices.Equal(tail, want) {
			t.Fatalf("%s history ends %q, want %q", name, tail, want)
		}
	}

	if _, err := ls.submit(turnPrompt{text: "go on", turnId: newTurnId()}); err != nil {
		t.Fatal(err)
	}
	testwait.Within(t, 10*time.Second, "the turn to end", func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return !ls.turnActive
	})
	for _, body := range bodies() {
		if strings.Contains(body, "go on") && strings.Contains(body, testRecap) {
			t.Fatalf("the next turn sent the model its recap:\n%s", body)
		}
	}
}

func TestStoppedRecapLeavesNothingAndIsNoFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(t *testing.T, ls *liveSession, back context.CancelFunc)
	}{
		{name: "the window closes or turns recaps off", stop: func(_ *testing.T, _ *liveSession, end context.CancelFunc) { end() }},
		{name: "a turn starts", stop: func(t *testing.T, ls *liveSession, _ context.CancelFunc) {
			if _, err := ls.submit(turnPrompt{text: "go on", turnId: newTurnId()}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "/clear, /compact or /fork claims the session", stop: func(t *testing.T, ls *liveSession, _ context.CancelFunc) {
			if err := ls.claimQuietWindow(); err != nil {
				t.Fatal(err)
			}
			ls.endFork()
		}},
		{name: "the session is deleted", stop: func(_ *testing.T, ls *liveSession, _ context.CancelFunc) {
			ls.dropSelfHoldingClaim(reasonDelete)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			ls, _ := newRecapSession(t, func(string) (int, string) {
				once.Do(func() { close(asked) })
				<-release
				return http.StatusOK, sseText(testRecap)
			})
			ctx, end := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				ls.recap(ctx)
			}()
			<-asked
			tc.stop(t, ls, end)
			// A stop abandons the model call: the recap ends while its request is still unanswered.
			testwait.Within(t, 10*time.Second, "the recap to stop", func() bool {
				select {
				case <-done:
					return true
				default:
					return false
				}
			})
			close(release)
			testwait.Within(t, 10*time.Second, "the session to settle", func() bool {
				ls.mu.Lock()
				defer ls.mu.Unlock()
				return !ls.turnActive
			})

			if got := recapEmitted(ls); len(got) != 0 || slices.ContainsFunc(ls.agent.snapshotMessages(), func(m parallelworks.ChatMessage) bool { return messageRecap(m) != "" }) {
				t.Fatalf("kept a stopped recap: emitted %q", got)
			}
			if ls.recapFailures != 0 {
				t.Fatalf("a stopped recap counted as %d failures", ls.recapFailures)
			}
		})
	}
}

func TestCapRecapKeepsOneShortParagraph(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{name: "cut after the last whole word", text: strings.Repeat("recap words ", 50), want: strings.TrimSpace(strings.Repeat("recap words ", 33)) + "…"},
		{name: "a word ending at the cap is kept", text: strings.Repeat("abcd ", 79) + "abcde more", want: strings.Repeat("abcd ", 79) + "abcde…"},
		{name: "lines join into one paragraph", text: "  One line,\n\nthen the next.  ", want: "One line, then the next."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := capRecap(tc.text); got != tc.want {
				t.Fatalf("capRecap = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRequestedRecapReachesEveryWindow(t *testing.T) {
	model := httptest.NewServer(sseHandler(func(string) (int, string) { return http.StatusOK, sseText(testRecap) }))
	t.Cleanup(model.Close)
	rig := newClientTestRigWithModel(t, model.URL)
	id := rig.newSession(t)
	rig.server.get(id).agent.SetMessages(recapTestConversation(), nil)
	asker, other := rig.runner(t, id), rig.runner(t, id)

	asker.RequestRecap(t.Context())
	for name, window := range map[string]*ClientRunner{"asker": asker, "other": other} {
		testwait.Within(t, 10*time.Second, "the recap to reach the "+name, func() bool {
			for {
				select {
				case msg := <-window.UIEvents():
					if recap, ok := msg.(tui.RecapMsg); ok {
						return recap.Text == testRecap
					}
				default:
					return false
				}
			}
		})
	}
}

func TestRecapCommandAnswersWithoutKeepingTheRecap(t *testing.T) {
	const empty = "Nothing to recap yet. Send a message first."
	for _, tc := range []struct {
		name         string
		conversation []parallelworks.ChatMessage
		want         string
	}{
		{name: "a conversation", conversation: recapTestConversation(), want: testRecap},
		{name: "a goal without a typed prompt", conversation: []parallelworks.ChatMessage{
			{Role: "user", Content: goalTurnPrompt("run the tests", "")},
			{Role: "assistant", Content: "All tests passed."},
		}, want: testRecap},
		{name: "the prompt was compacted away", conversation: []parallelworks.ChatMessage{
			{Role: "user", Content: compactSummaryMarker + "\n\nThe user asked to run the tests."},
		}, want: testRecap},
		{name: "nothing said yet", conversation: recapTestConversation()[:1], want: empty},
		{name: "only reminders and tool activity", conversation: []parallelworks.ChatMessage{
			{Role: "user", Content: systemReminder("context")},
			{Role: "assistant", ToolCalls: recapTestConversation()[2].ToolCalls},
			{Role: "tool", Content: "tool output"},
		}, want: empty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls, _ := newRecapSession(t, func(string) (int, string) { return http.StatusOK, sseText(testRecap) })
			ls.agent.SetMessages(tc.conversation, nil)
			got, err := ls.agent.HandleSlashCommand(t.Context(), "recap", "")
			if err != nil || got != tc.want {
				t.Fatalf("/recap = %q, %v; want %q", got, err, tc.want)
			}
			if slices.ContainsFunc(ls.agent.snapshotMessages(), func(m parallelworks.ChatMessage) bool { return messageRecap(m) != "" }) {
				t.Fatal("/recap kept its recap in the conversation")
			}
		})
	}
}
