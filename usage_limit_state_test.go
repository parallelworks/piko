package code

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/internal/testwait"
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
