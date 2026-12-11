package code

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/stretchr/testify/require"
)

func newUsageLimitTestSession(t *testing.T) *liveSession {
	t.Helper()
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	ls.mu.Lock()
	ls.turnActive = true
	ls.turnId = "root-turn"
	ls.mu.Unlock()
	return ls
}

func TestUsageLimitWaitSessionDetail(t *testing.T) {
	for _, terminal := range []string{"done", "error"} {
		t.Run(terminal, func(t *testing.T) {
			ls := newUsageLimitTestSession(t)
			detail, err := ls.server.sessionDetail(ls.id)
			if err != nil {
				t.Fatal(err)
			}
			if detail.WaitingForUsageLimit {
				t.Fatal("a new turn is waiting for a usage limit")
			}
			seq := detail.LastSeq
			steps := []struct {
				name    string
				event   serverapi.StreamEvent
				waiting bool
				turnId  string
			}{
				{name: "stale turn starts waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "old-turn", Content: "waiting"}, turnId: "root-turn"},
				{name: "child starts waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Id: "task-1", Content: "waiting"}, turnId: "root-turn"},
				{name: "root starts waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: "waiting"}, waiting: true, turnId: "root-turn"},
				{name: "unrelated root event", event: serverapi.StreamEvent{Type: "chunk", TurnId: "root-turn"}, waiting: true, turnId: "root-turn"},
				{name: "stale turn stops waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "old-turn"}, waiting: true, turnId: "root-turn"},
				{name: "unscoped event", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait}, waiting: true, turnId: "root-turn"},
				{name: "child stops waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Id: "task-1"}, waiting: true, turnId: "root-turn"},
				{name: "child finishes", event: serverapi.StreamEvent{Type: terminal, TurnId: "root-turn", Id: "task-1"}, waiting: true, turnId: "root-turn"},
				{name: "stale turn finishes", event: serverapi.StreamEvent{Type: terminal, TurnId: "old-turn"}, waiting: true, turnId: "root-turn"},
				{name: "root stops waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn"}, turnId: "root-turn"},
				{name: "root waits again", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: "waiting again"}, waiting: true, turnId: "root-turn"},
				{name: "root finishes", event: serverapi.StreamEvent{Type: terminal, TurnId: "root-turn"}},
				{name: "finished turn starts waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: "late event"}},
			}
			for _, step := range steps {
				ls.emit(step.event)
				seq++
				detail, err := ls.server.sessionDetail(ls.id)
				if err != nil {
					t.Fatal(err)
				}
				if detail.LastSeq != seq || detail.WaitingForUsageLimit != step.waiting || detail.TurnId != step.turnId {
					t.Fatalf("%s: snapshot = (seq %d, waiting %t, turn %q), want (%d, %t, %q)", step.name, detail.LastSeq, detail.WaitingForUsageLimit, detail.TurnId, seq, step.waiting, step.turnId)
				}
			}
		})
	}
}

// The detail names when the root turn's wait ends, so a client that opens mid-wait can say so too.
func TestUsageLimitWaitSessionDetailNamesTheReset(t *testing.T) {
	ls := newUsageLimitTestSession(t)
	first := time.Date(2026, 11, 11, 21, 43, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	childs := first.Add(5 * time.Hour)
	steps := []struct {
		name  string
		event serverapi.StreamEvent
		want  *time.Time
	}{
		{name: "root starts waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: "waiting", ResumeAt: &first}, want: &first},
		{name: "child starts waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Id: "task-1", Content: "waiting", ResumeAt: &childs}, want: &first},
		{name: "root stops waiting", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn"}},
		{name: "root waits again", event: serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: "waiting", ResumeAt: &second}, want: &second},
		{name: "root finishes", event: serverapi.StreamEvent{Type: "done", TurnId: "root-turn"}},
	}
	for _, step := range steps {
		ls.emit(step.event)
		detail, err := ls.server.sessionDetail(ls.id)
		if err != nil {
			t.Fatal(err)
		}
		if got := detail.UsageLimitResumeAt; (got == nil) != (step.want == nil) || got != nil && !got.Equal(*step.want) {
			t.Fatalf("%s: detail resumes at %v, want %v", step.name, got, step.want)
		}
	}
}

// A listing row says its turn waits on a usage limit, so a list can tell it from a turn at work.
func TestUsageLimitWaitListingRow(t *testing.T) {
	ls := newUsageLimitTestSession(t)
	resumeAt := time.Date(2026, 11, 11, 21, 43, 0, 0, time.UTC)
	row := func() serverapi.Session { return ls.server.wireSession(ls.summary(), ls, nil) }
	if got := row(); got.WaitingForUsageLimit || got.UsageLimitResumeAt != nil {
		t.Fatalf("a turn at work lists as waiting until %v", got.UsageLimitResumeAt)
	}
	ls.emit(serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: "waiting", ResumeAt: &resumeAt})
	if got := row(); !got.WaitingForUsageLimit || got.UsageLimitResumeAt == nil || !got.UsageLimitResumeAt.Equal(resumeAt) {
		t.Fatalf("row = (waiting %t, resumes %v), want (true, %v)", got.WaitingForUsageLimit, got.UsageLimitResumeAt, resumeAt)
	}
	ls.mu.Lock()
	ls.turnActive = false
	ls.mu.Unlock()
	if got := row(); got.WaitingForUsageLimit || got.UsageLimitResumeAt != nil {
		t.Fatalf("a session with no turn running lists as waiting until %v", got.UsageLimitResumeAt)
	}
}

// A hosted turn at a usage limit tells its watchers when the limit resets, in the frame and in the detail.
func TestHostedUsageLimitWaitSendsItsReset(t *testing.T) {
	var limited atomic.Bool
	limited.Store(true)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") && limited.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write(codexUsageLimit.Body)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(model.Close)
	rig := newClientTestRigWithModel(t, model.URL)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	suppressAutoName(ls.agent)

	var resumeAt time.Time
	var during *serverapi.SessionDetail
	stubUsageLimitWait(t)
	stub := waitForUsageLimit
	waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
		resumeAt = at
		testwait.For(t, "the detail to report the wait", func() bool {
			detail, err := rig.server.sessionDetail(id)
			if err == nil && detail.WaitingForUsageLimit {
				during = detail
			}
			return during != nil
		})
		limited.Store(false)
		return stub(ctx, at, keepWaiting)
	}

	for range rig.runner(t, id).RunTurnStreaming(t.Context(), "summarize the build log", nil) {
	}

	if during.UsageLimitResumeAt == nil || !during.UsageLimitResumeAt.Equal(resumeAt) {
		t.Fatalf("the detail during the wait resumes at %v, want %v", during.UsageLimitResumeAt, resumeAt)
	}
	ls.mu.Lock()
	var frame *serverapi.StreamEvent
	for i := range ls.events {
		if ls.events[i].Type == serverapi.EventUsageLimitWait && ls.events[i].Content != "" {
			frame = &ls.events[i]
		}
	}
	ls.mu.Unlock()
	if frame == nil || frame.ResumeAt == nil || !frame.ResumeAt.Equal(resumeAt) {
		t.Fatalf("the wait frame = %+v, want one that resumes at %v", frame, resumeAt)
	}
	after, err := rig.server.sessionDetail(id)
	if err != nil {
		t.Fatal(err)
	}
	if after.WaitingForUsageLimit || after.UsageLimitResumeAt != nil {
		t.Fatalf("after the turn the detail still waits until %v", after.UsageLimitResumeAt)
	}
}

// A -p run's message fails at a usage limit, with nobody there to switch accounts or models; only a local client can ask for that.
func TestUnattendedMessageFailsAtAUsageLimit(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unattended bool
		remoteUser string
		waits      bool
	}{
		{name: "-p run", unattended: true},
		{name: "attended", waits: true},
		{name: "remote", unattended: true, remoteUser: "someone@example.com", waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var limited atomic.Bool
			limited.Store(true)
			var lastRequest atomic.Value
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/chat/completions") {
					body, _ := io.ReadAll(r.Body)
					lastRequest.Store(string(body))
				}
				if strings.HasSuffix(r.URL.Path, "/chat/completions") && limited.Load() {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write(codexUsageLimit.Body)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
			}))
			t.Cleanup(model.Close)
			rig := newClientTestRigWithModel(t, model.URL)
			conn := newDaemonConn(rig.dial)
			detail, err := conn.createSession(t.Context(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", PermissionMode: permissions.DefaultRemoteCeiling.String(), RemoteControl: new(true)})
			require.NoError(t, err)
			ls := rig.server.get(detail.Id)
			skipModelMetadata(ls.agent)
			suppressAutoName(ls.agent)
			waits := stubUsageLimitWait(t)
			stub := waitForUsageLimit
			waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
				limited.Store(false)
				return stub(ctx, at, keepWaiting)
			}

			message := serverapi.MessageRequest{Text: "summarize the build log", Unattended: tc.unattended}
			if tc.remoteUser == "" {
				_, err = conn.sendMessage(t.Context(), detail.Id, message)
			} else {
				header := http.Header{}
				header.Set(serverapi.UnattendedHeader, "true")
				header.Set("X-PW-User", tc.remoteUser)
				err = conn.callWithHeader(t.Context(), http.MethodPost, "/v1/sessions/"+detail.Id+"/messages", header, message, nil)
			}
			require.NoError(t, err)
			testwait.Within(t, 10*time.Second, "the turn to end", func() bool {
				ls.mu.Lock()
				defer ls.mu.Unlock()
				return !ls.turnActive
			})

			if tc.waits {
				require.Len(t, waits.at, 1, "the turn did not wait out the limit")
				require.Empty(t, ls.failure())
			} else {
				require.Empty(t, waits.at, "the unattended turn waited out the limit")
				require.Contains(t, ls.failure(), "usage limit")
			}
			require.Equal(t, 1, promptCount(ls.agent, "summarize the build log"), "the message the limit refused was dropped or repeated")
			if tc.waits {
				return
			}

			// Kept, so the next message, once the window resets, is answered with it.
			limited.Store(false)
			_, err = conn.sendMessage(t.Context(), detail.Id, serverapi.MessageRequest{Text: "and the test log", Unattended: true})
			require.NoError(t, err)
			testwait.Within(t, 10*time.Second, "the next turn to end", func() bool {
				ls.mu.Lock()
				defer ls.mu.Unlock()
				return !ls.turnActive
			})
			sent, _ := lastRequest.Load().(string)
			require.Contains(t, sent, "summarize the build log", "the next turn never sent the message the limit refused")
			require.Contains(t, sent, "and the test log")
		})
	}
}

func TestUsageLimitWaitSnapshotMatchesCursor(t *testing.T) {
	ls := newUsageLimitTestSession(t)
	detail, err := ls.server.sessionDetail(ls.id)
	if err != nil {
		t.Fatal(err)
	}
	baseSeq := detail.LastSeq
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
	})
	go func() {
		defer close(done)
		waiting := false
		for ctx.Err() == nil {
			waiting = !waiting
			content := ""
			if waiting {
				content = "waiting"
			}
			ls.emit(serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: content})
			runtime.Gosched()
		}
	}()
	for range 128 {
		detail, err := ls.server.sessionDetail(ls.id)
		if err != nil {
			t.Fatal(err)
		}
		waiting := (detail.LastSeq-baseSeq)%2 == 1
		if detail.WaitingForUsageLimit != waiting || detail.TurnId != "root-turn" {
			t.Fatalf("snapshot at cursor %d = (waiting %t, turn %q), want (waiting %t, root-turn)", detail.LastSeq, detail.WaitingForUsageLimit, detail.TurnId, waiting)
		}
	}
}

func TestUsageLimitWaitEventPump(t *testing.T) {
	for _, initial := range []struct {
		name    string
		waiting bool
	}{
		{name: "running"},
		{name: "waiting", waiting: true},
	} {
		t.Run(initial.name, func(t *testing.T) {
			p, runner := newTestPump(t)
			p.opened = make(chan struct{})
			p.cursor = 10
			p.start(&serverapi.SessionDetail{LastSeq: 10, TurnId: "root-turn", WaitingForUsageLimit: initial.waiting})
			started := awaitUI[tui.TurnStartedMsg](t, runner)
			if started.Session != tui.RootSessionID || started.WaitingForUsageLimit != initial.waiting {
				t.Fatalf("started turn = (session %q, waiting %t), want (%q, %t)", started.Session, started.WaitingForUsageLimit, tui.RootSessionID, initial.waiting)
			}
			for i, content := range []string{"waiting", ""} {
				p.dispatch(serverapi.StreamEvent{Seq: int64(11 + i), Type: serverapi.EventUsageLimitWait, TurnId: "root-turn", Content: content})
				select {
				case msg := <-started.Events:
					event, ok := msg.(tui.AgentEvent)
					if !ok || event.GetType() != serverapi.EventUsageLimitWait || event.GetContent() != content {
						t.Fatalf("live wait event = %#v, want usage_limit_wait with content %q", msg, content)
					}
				default:
					t.Fatalf("usage_limit_wait with content %q did not reach the adopted turn", content)
				}
			}
			select {
			case msg := <-runner.UIEvents():
				t.Fatalf("live wait events unexpectedly posted another UI message: %#v", msg)
			default:
			}
		})
	}
}

// usageLimitedModel answers chat requests with a reached usage limit while limited is set and with "answer" after, recording each request's body.
func usageLimitedModel(t *testing.T) (url string, limited *atomic.Bool, requests func() []string) {
	return failingModel(t, http.StatusTooManyRequests, codexUsageLimit.Body)
}

// failingModel answers chat requests with status and body while failing is set and with "answer" after, recording each request's body.
func failingModel(t *testing.T, status int, failure []byte) (url string, failing *atomic.Bool, requests func() []string) {
	t.Helper()
	failing = &atomic.Bool{}
	failing.Store(true)
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(body))
			mu.Unlock()
			if failing.Load() {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write(failure)
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv.URL, failing, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bodies)
	}
}

func sessionEvents(ls *liveSession) []serverapi.StreamEvent {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return slices.Clone(ls.events)
}

// endOfTurn is the event that ended the main turn named, or the first main turn other than one named by a leading "!".
func endOfTurn(ls *liveSession, turnId string) *serverapi.StreamEvent {
	other, ok := strings.CutPrefix(turnId, "!")
	for _, ev := range sessionEvents(ls) {
		if ev.Id != "" || ev.Type != "done" && ev.Type != "error" {
			continue
		}
		if ok && ev.TurnId != other || !ok && ev.TurnId == turnId {
			return &ev
		}
	}
	return nil
}

// awaitShownWait holds a stubbed wait until its session shows it, as a real one is shown long before it ends.
func awaitShownWait(t *testing.T, ls *liveSession) {
	t.Helper()
	testwait.Within(t, 5*time.Second, "the session to show the wait", func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return ls.waitingForUsageLimit
	})
}

// The daemon handing its sessions over ends a turn that is only waiting at a usage limit, keeping its prompt and
// when the wait resumes. Should the handoff fall through, the daemon that kept the session resumes the wait itself,
// and the task goes on once the limit resets.
func TestUsageLimitWaitResumesWhereAnAbandonedHandoffLeftIt(t *testing.T) {
	url, limited, requests := usageLimitedModel(t)
	rig := newClientTestRigWithModel(t, url)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	suppressAutoName(ls.agent)
	rig.server.handoff.Store(&daemonHandoff{mainSocket: filepath.Join(t.TempDir(), "unused.sock")})
	waits := stubUsageLimitWait(t)
	stub := waitForUsageLimit
	waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
		if len(waits.at) == 0 {
			awaitShownWait(t, ls)
			require.True(t, keepWaiting(), "the wait ended before the handoff")
			ls.handOffLimitWait()
			require.False(t, keepWaiting(), "handing the session over did not end its wait")
		} else {
			limited.Store(false)
		}
		return stub(ctx, at, keepWaiting)
	}

	sent, err := newDaemonConn(rig.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "summarize the build log"})
	require.NoError(t, err)
	var end *serverapi.StreamEvent
	testwait.Within(t, 10*time.Second, "the waiting turn to end", func() bool {
		end = endOfTurn(ls, sent.TurnId)
		return end != nil
	})
	require.Equal(t, "done", end.Type, "the handed-over turn ended with %q", end.Content)
	require.Nil(t, end.TurnEnd, "a turn going on elsewhere ended with a line of its own")
	record := ls.unloadRecord()
	require.NotNil(t, record.limitWait, "the session's record does not carry its wait")
	require.True(t, record.limitWait.ResumeAt.Equal(waits.at[0]), "handed over a wait until %v, want %v", record.limitWait.ResumeAt, waits.at[0])
	_, saved, _, err := LoadSession(id)
	require.NoError(t, err)
	require.Equal(t, 1, promptCountIn(saved, "summarize the build log"), "the handoff did not save the prompt")

	// The window opens first: once the handoff is let go, the turn that handed the wait over may
	// resume it itself on its way out, before this test does.
	runner := rig.runner(t, id)
	// The successor exited, so this daemon serves the session again.
	rig.server.handoff.Store(nil)
	ls.keepLimitWait()
	started := awaitUI[tui.TurnStartedMsg](t, runner)
	shownInWindow := false
	for ended := false; !ended; {
		select {
		case msg := <-started.Events:
			if ev, ok := msg.(tui.AgentEvent); ok {
				shownInWindow = shownInWindow || ev.GetType() == serverapi.EventUsageLimitWait && ev.GetContent() != ""
				ended = ev.GetType() == "done" || ev.GetType() == "error"
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the window never saw the resumed turn end")
		}
	}
	require.True(t, shownInWindow, "an open window did not show the resumed wait")
	var resumed *serverapi.StreamEvent
	testwait.Within(t, 10*time.Second, "the resumed turn to finish", func() bool {
		resumed = endOfTurn(ls, "!"+sent.TurnId)
		return resumed != nil
	})
	require.Equal(t, "done", resumed.Type, "the resumed turn ended with %q", resumed.Content)
	require.Len(t, waits.at, 2)
	require.True(t, waits.at[1].Equal(waits.at[0]), "the resumed turn waited until %v, want %v", waits.at[1], waits.at[0])
	bodies := requests()
	require.Len(t, bodies, 2, "the resumed turn sent nothing, or sent before the wait")
	require.Contains(t, bodies[1], "summarize the build log")
	shown, warned := 0, 0
	for _, ev := range sessionEvents(ls) {
		if ev.Type == serverapi.EventUsageLimitWait && ev.TurnId == resumed.TurnId && ev.ResumeAt != nil {
			require.True(t, ev.ResumeAt.Equal(waits.at[0]))
			shown++
		}
		if ev.Type == "warning" && strings.Contains(ev.Content, "Resuming at") {
			warned++
		}
	}
	require.Equal(t, 1, shown, "the resumed turn did not show its wait")
	require.Equal(t, 1, warned, "the resumed wait warned of the limit again")
	require.Equal(t, 1, promptCount(ls.agent, "summarize the build log"), "the move lost or repeated the prompt")
	require.Nil(t, ls.agent.handedOffWait.Load(), "a turn that finished left a wait to hand over")
}
