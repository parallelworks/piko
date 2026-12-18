package piko

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/tui"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// recordAttention swaps the platform call for a channel, with approvals pushed after delay.
func recordAttention(s *appServer, delay time.Duration) <-chan attentionRequest {
	got := make(chan attentionRequest, 8)
	s.attention.approvalDelay = delay
	s.attention.watchGrace = time.Millisecond
	s.attention.send = func(_ context.Context, _ *parallelworks.Client, req attentionRequest) { got <- req }
	return got
}

func attentionSession(t *testing.T, s *appServer, remoteControl bool) *liveSession {
	t.Helper()
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{
		Workspace: t.TempDir(), Model: "o:p/m", RemoteControl: &remoteControl,
	}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	skipModelMetadata(ls.agent)
	return ls
}

func askApproval(t *testing.T, ls *liveSession, kind string) serverapi.ApprovalRequest {
	t.Helper()
	go func() {
		_, _ = ls.requestApproval(t.Context(), serverapi.ApprovalRequest{Kind: kind, Command: "make deploy"}, nil)
	}()
	var pending []serverapi.ApprovalRequest
	testwait.Within(t, 5*time.Second, "an approval to be pending", func() bool {
		pending = ls.pendingApprovals()
		return len(pending) == 1
	})
	return pending[0]
}

func awaitAttention(t *testing.T, got <-chan attentionRequest) attentionRequest {
	t.Helper()
	select {
	case req := <-got:
		return req
	case <-time.After(10 * time.Second):
		t.Fatal("no push reached the platform")
		return attentionRequest{}
	}
}

// noAttention waits out every push the notifier armed, then checks none reached the platform.
func noAttention(t *testing.T, s *appServer, got <-chan attentionRequest) {
	t.Helper()
	attentionSettled(t, s)
	if len(got) > 0 {
		t.Fatalf("pushed %+v, and should not have", <-got)
	}
}

func attentionSettled(t *testing.T, s *appServer) {
	t.Helper()
	settled := make(chan struct{})
	go func() {
		s.attention.waits.Wait()
		close(settled)
	}()
	select {
	case <-settled:
	case <-time.After(10 * time.Second):
		t.Fatal("a push is still waiting")
	}
}

// watchAttention opens a feed on ls that reads everything sent to it, and returns closing it.
func watchAttention(t *testing.T, ls *liveSession) (leave func()) {
	t.Helper()
	ch, _, stop := ls.watch(0, false)
	left := make(chan struct{})
	go func() {
		for {
			select {
			case _, ok := <-ch:
				if !ok {
					return
				}
			case <-left:
				return
			}
		}
	}()
	var once sync.Once
	leave = func() {
		once.Do(func() {
			stop()
			close(left)
		})
	}
	t.Cleanup(leave)
	return leave
}

// awaitWaitingForWatchers holds until a push on ls waits for its watchers to leave.
func awaitWaitingForWatchers(t *testing.T, ls *liveSession) {
	t.Helper()
	testwait.Within(t, 10*time.Second, "a push to wait for the watchers to leave", func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return ls.unwatched != nil
	})
}

// awaitWatchGrace holds until a push on ls waits out the grace for a watcher to come back.
func awaitWatchGrace(t *testing.T, ls *liveSession) {
	t.Helper()
	testwait.Within(t, 10*time.Second, "a push to wait for a watcher to come back", func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return ls.rewatched != nil
	})
}

// heldModel answers chat requests with one chunk once release is called.
func heldModel(t *testing.T) (url string, release func()) {
	t.Helper()
	return heldModelFor(t, "")
}

// heldModelFor holds only the chat requests that carry prompt, answering the rest at once.
func heldModelFor(t *testing.T, prompt string) (url string, release func()) {
	t.Helper()
	url, releases, _ := heldModelForEach(t, prompt)
	return url, releases[0]
}

// heldModelForEach holds a chat request carrying one of prompts until that prompt's release, answering the rest at once. arrived[i]
// closes once the first request carrying prompts[i] is held: its turn has passed the opening boundary that delivers waiting
// direction, so direction sent after that waits for the turn's next one.
func heldModelForEach(t *testing.T, prompts ...string) (url string, releases []func(), arrived []<-chan struct{}) {
	t.Helper()
	held := make([]chan struct{}, len(prompts))
	arrivals := make([]func(), len(prompts))
	for i := range prompts {
		held[i] = make(chan struct{})
		releases = append(releases, sync.OnceFunc(func() { close(held[i]) }))
		came := make(chan struct{})
		arrived = append(arrived, came)
		arrivals[i] = sync.OnceFunc(func() { close(came) })
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if i := slices.IndexFunc(prompts, func(p string) bool { return strings.Contains(string(body), p) }); i >= 0 {
			arrivals[i]()
			<-held[i]
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"on it\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	for _, release := range releases {
		t.Cleanup(release)
	}
	return srv.URL, releases, arrived
}

// stepLimitedModel answers prompt's first request with a call, so at a step limit of 1 the turn's next request is its last,
// which it holds until release once atLimit fires; it answers every other request at once.
func stepLimitedModel(t *testing.T, prompt string) (url string, atLimit <-chan struct{}, release func()) {
	t.Helper()
	url, atLimit, release, _ = stepLimitedModelHolding(t, prompt, "")
	return url, atLimit, release
}

// stepLimitedModelHolding is stepLimitedModel that also holds the requests carrying hold, when set, until releaseHold.
func stepLimitedModelHolding(t *testing.T, prompt, hold string) (url string, atLimit <-chan struct{}, release, releaseHold func()) {
	t.Helper()
	reached, held, holding := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	var called atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case strings.Contains(string(body), limitSummaryInstruction):
			select {
			case reached <- struct{}{}:
			default:
			}
			<-held
		case hold != "" && strings.Contains(string(body), hold):
			<-holding
		case strings.Contains(string(body), prompt) && strings.Contains(string(body), `"tools"`) && called.CompareAndSwap(false, true):
			fmt.Fprint(w, sseCall(0, "call-1", "ListDir", "{}")+"data: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"on it\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	release, releaseHold = sync.OnceFunc(func() { close(held) }), sync.OnceFunc(func() { close(holding) })
	t.Cleanup(release)
	t.Cleanup(releaseHold)
	return srv.URL, reached, release, releaseHold
}

// heldRefusalFor holds the chat requests carrying prompt until release, signalling arrived as one comes in, and then refuses
// them; it answers every other request at once.
func heldRefusalFor(t *testing.T, prompt string) (url string, arrived <-chan struct{}, release func()) {
	t.Helper()
	came, held := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), prompt) {
			select {
			case came <- struct{}{}:
			default:
			}
			<-held
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"the model refused"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"on it\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	release = sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	return srv.URL, came, release
}

func awaitArrived(t *testing.T, arrived <-chan struct{}) {
	t.Helper()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the turn's request never reached the model")
	}
}

func awaitStepLimit(t *testing.T, atLimit <-chan struct{}) {
	t.Helper()
	select {
	case <-atLimit:
	case <-time.After(10 * time.Second):
		t.Fatal("the turn never reached its step limit")
	}
}

func runTurn(t *testing.T, ls *liveSession) {
	t.Helper()
	runPrompt(t, ls, turnPrompt{text: "fix the build", turnId: newTurnId()})
}

func runPrompt(t *testing.T, ls *liveSession, p turnPrompt) {
	t.Helper()
	if _, err := ls.submit(p); err != nil {
		t.Fatal(err)
	}
	waitTurnFlagCleared(t, ls)
}

// holdTakingUsersWork holds the running turn as it tells the session it takes the user's direction or work, until release,
// so a push for the last turn decides meanwhile.
func holdTakingUsersWork(t *testing.T, ls *liveSession) (awaitTaking, release func()) {
	t.Helper()
	taking, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release = sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(release)
	took := ls.agent.onUsersInput
	ls.agent.onUsersInput = func(task string) {
		once.Do(func() { close(taking) })
		<-goOn
		took(task)
	}
	awaitTaking = func() {
		t.Helper()
		select {
		case <-taking:
		case <-time.After(10 * time.Second):
			t.Fatal("the running turn never took the user's direction or work")
		}
	}
	return awaitTaking, release
}

func TestAttentionNamesQuestionsApartFromApprovals(t *testing.T) {
	for kind, want := range map[string]string{
		serverapi.ApprovalKindConfirm: attentionApproval,
		serverapi.ApprovalKindPlan:    attentionApproval,
		serverapi.ApprovalKindAsk:     attentionQuestion,
	} {
		t.Run(kind, func(t *testing.T) {
			s, _ := newTestServer(t)
			got := recordAttention(s, 0)
			ls := attentionSession(t, s, true)
			askApproval(t, ls, kind)
			req := awaitAttention(t, got)
			if req.Kind != want || req.Session != ls.id {
				t.Fatalf("push = %+v, want kind %q for session %s", req, want, ls.id)
			}
		})
	}
}

func TestAttentionSkipsAnApprovalAnsweredInTime(t *testing.T) {
	s, _ := newTestServer(t)
	got := recordAttention(s, 250*time.Millisecond)
	ls := attentionSession(t, s, true)
	req := askApproval(t, ls, serverapi.ApprovalKindConfirm)
	if _, err := ls.answerApproval(req.Id, serverapi.ApprovalAnswer{Allowed: true}); err != nil {
		t.Fatal(err)
	}
	noAttention(t, s, got)
}

func TestAttentionWaitsForAWatchedApprovalsWatchersToLeave(t *testing.T) {
	t.Run("and pushes it still unanswered", func(t *testing.T) {
		s, _ := newTestServer(t)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		askApproval(t, ls, serverapi.ApprovalKindAsk)
		awaitWaitingForWatchers(t, ls)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while watched", <-got)
		}
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionQuestion {
			t.Fatalf("push = %+v, want the question", req)
		}
		noAttention(t, s, got)
	})
	t.Run("and drops it answered first", func(t *testing.T) {
		s, _ := newTestServer(t)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		req := askApproval(t, ls, serverapi.ApprovalKindConfirm)
		awaitWaitingForWatchers(t, ls)
		if _, err := ls.answerApproval(req.Id, serverapi.ApprovalAnswer{Allowed: true}); err != nil {
			t.Fatal(err)
		}
		attentionSettled(t, s)
		leave()
		noAttention(t, s, got)
	})
	t.Run("and gives up when they stay too long", func(t *testing.T) {
		s, _ := newTestServer(t)
		got := recordAttention(s, 0)
		s.attention.approvalGiveUp = 20 * time.Millisecond
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		askApproval(t, ls, serverapi.ApprovalKindConfirm)
		attentionSettled(t, s)
		leave()
		noAttention(t, s, got)
	})
}

func TestAttentionWaitsForAWatchedTurnEndsWatchersToLeave(t *testing.T) {
	t.Run("and pushes when they leave in time", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while watched", <-got)
		}
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
	})
	t.Run("and stays quiet when they leave too late", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		s.attention.turnEndWait = 20 * time.Millisecond
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		attentionSettled(t, s)
		leave()
		noAttention(t, s, got)
	})
	t.Run("and a later end doesn't report it once they stayed too long", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		s.attention.turnEndWait = 20 * time.Millisecond
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		attentionSettled(t, s)
		leave()
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		noAttention(t, s, got)
	})
	t.Run("and reports only the latest turn", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		runTurn(t, ls)
		leave()
		awaitAttention(t, got)
		noAttention(t, s, got)
	})
}

func TestAttentionWaitsOutAWatchersReconnect(t *testing.T) {
	t.Run("and stays quiet when it comes back", func(t *testing.T) {
		s, _ := newTestServer(t)
		got := recordAttention(s, 0)
		s.attention.watchGrace = time.Hour
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		req := askApproval(t, ls, serverapi.ApprovalKindConfirm)
		awaitWaitingForWatchers(t, ls)
		leave()
		awaitWatchGrace(t, ls)
		leave = watchAttention(t, ls)
		awaitWaitingForWatchers(t, ls)
		leave()
		awaitWatchGrace(t, ls)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while the watcher reconnected", <-got)
		}
		if _, err := ls.answerApproval(req.Id, serverapi.ApprovalAnswer{Allowed: true}); err != nil {
			t.Fatal(err)
		}
		noAttention(t, s, got)
	})
	t.Run("and pushes once it stays gone", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		s.attention.watchGrace = 20 * time.Millisecond
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
}

// timedAttention swaps the platform call for one that records when each push went out.
func timedAttention(s *appServer) <-chan time.Time {
	sent := make(chan time.Time, 8)
	s.attention.send = func(context.Context, *parallelworks.Client, attentionRequest) { sent <- time.Now() }
	return sent
}

// awaitPushPastGrace checks the push went out no sooner than the grace after the last watcher left.
func awaitPushPastGrace(t *testing.T, s *appServer, ls *liveSession, sent <-chan time.Time) {
	t.Helper()
	var at time.Time
	select {
	case at = <-sent:
	case <-time.After(10 * time.Second):
		t.Fatal("no push reached the platform")
	}
	ls.mu.Lock()
	left := ls.unwatchedAt
	ls.mu.Unlock()
	if waited := at.Sub(left); waited < s.attention.watchGrace {
		t.Fatalf("pushed %s after the watcher left, within the %s grace", waited, s.attention.watchGrace)
	}
	attentionSettled(t, s)
	if len(sent) > 0 {
		t.Fatal("pushed more than once")
	}
}

func TestAttentionWaitsOutAReconnectBegunBeforeThePush(t *testing.T) {
	t.Run("a turn end with the watcher back in time stays quiet", func(t *testing.T) {
		url, release := heldModel(t)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		s.attention.watchGrace = time.Hour
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		leave()
		release()
		awaitWatchGrace(t, ls)
		watchAttention(t, ls)
		awaitWaitingForWatchers(t, ls)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while the watcher reconnected", <-got)
		}
		s.shutdownAll("other")
		noAttention(t, s, got)
	})
	t.Run("a turn end with the watcher gone pushes once the grace is out", func(t *testing.T) {
		url, release := heldModel(t)
		s, _ := newTestServerFor(t, url)
		recordAttention(s, 0)
		s.attention.watchGrace = 100 * time.Millisecond
		sent := timedAttention(s)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		leave()
		release()
		awaitPushPastGrace(t, s, ls, sent)
	})
	t.Run("an approval with the watcher back in time stays quiet", func(t *testing.T) {
		s, _ := newTestServer(t)
		got := recordAttention(s, 0)
		s.attention.watchGrace = time.Hour
		ls := attentionSession(t, s, true)
		watchAttention(t, ls)()
		req := askApproval(t, ls, serverapi.ApprovalKindConfirm)
		awaitWatchGrace(t, ls)
		watchAttention(t, ls)
		awaitWaitingForWatchers(t, ls)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while the watcher reconnected", <-got)
		}
		if _, err := ls.answerApproval(req.Id, serverapi.ApprovalAnswer{Allowed: true}); err != nil {
			t.Fatal(err)
		}
		noAttention(t, s, got)
	})
	t.Run("an approval with the watcher gone pushes once the grace is out", func(t *testing.T) {
		s, _ := newTestServer(t)
		recordAttention(s, 0)
		s.attention.watchGrace = 100 * time.Millisecond
		sent := timedAttention(s)
		ls := attentionSession(t, s, true)
		watchAttention(t, ls)()
		askApproval(t, ls, serverapi.ApprovalKindAsk)
		awaitPushPastGrace(t, s, ls, sent)
	})
}

func TestAttentionWhenAGoalEnds(t *testing.T) {
	goalSession := func(t *testing.T, verdicts ...string) (*appServer, *liveSession, <-chan attentionRequest) {
		t.Helper()
		handler, _ := verdictHandler(verdicts...)
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		s, _ := newTestServerFor(t, srv.URL)
		got := recordAttention(s, 0)
		return s, attentionSession(t, s, true), got
	}
	t.Run("met with nobody watching pushes done once", func(t *testing.T) {
		s, ls, got := goalSession(t, `{"ok": false, "reason": "1 of 2"}`, `{"ok": true, "reason": "both exist"}`)
		if _, err := ls.goalCommand("two files exist", false, ""); err != nil {
			t.Fatal(err)
		}
		if req := awaitAttention(t, got); req.Kind != attentionDone || req.Session != ls.id {
			t.Fatalf("push = %+v, want done for session %s", req, ls.id)
		}
		if ls.agent.GoalStatus().Active {
			t.Fatal("pushed while the goal was still pursued")
		}
		awaitGoalSettled(t, ls)
		noAttention(t, s, got)
	})
	t.Run("met while watched waits for the watcher to leave", func(t *testing.T) {
		s, ls, got := goalSession(t, `{"ok": true, "reason": "it exists"}`)
		leave := watchAttention(t, ls)
		if _, err := ls.goalCommand("DONE.md exists", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitGoalSettled(t, ls)
		awaitWaitingForWatchers(t, ls)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while watched", <-got)
		}
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a check that fails pushes failed", func(t *testing.T) {
		s, ls, got := goalSession(t, `not a verdict at all`)
		if _, err := ls.goalCommand("DONE.md exists", false, ""); err != nil {
			t.Fatal(err)
		}
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want failed", req)
		}
		noAttention(t, s, got)
	})
	t.Run("met after a scheduled run queued behind its turn pushes done", func(t *testing.T) {
		respond, _ := verdictResponder(`{"ok": true, "reason": "it exists"}`)
		answer := sseHandler(respond)
		held, release := make(chan struct{}, 1), make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.HasSuffix(r.URL.Path, "/chat/completions") && !strings.Contains(string(body), "completion checker") {
				select {
				case held <- struct{}{}:
					<-release
				default:
				}
			}
			r.Body = io.NopCloser(strings.NewReader(string(body)))
			answer(w, r)
		}))
		t.Cleanup(srv.Close)
		var once sync.Once
		releaseTurn := func() { once.Do(func() { close(release) }) }
		t.Cleanup(releaseTurn)
		s, _ := newTestServerFor(t, srv.URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.goalCommand("DONE.md exists", false, ""); err != nil {
			t.Fatal(err)
		}
		<-held
		if queued, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil || !queued {
			t.Fatalf("submit = %v, %v; want the scheduled run queued", queued, err)
		}
		releaseTurn()
		awaitGoalSettled(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the goal done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("met while a scheduled run runs pushes done", func(t *testing.T) {
		verdict := make(chan struct{})
		checks, _, checking := holdFirstCheck(verdict, `{"ok": true, "reason": "it exists"}`)
		url, endRun := holdScheduledRun(t, checks)
		meet := sync.OnceFunc(func() { close(verdict) })
		t.Cleanup(meet)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.goalCommand("DONE.md exists", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the goal's check to start", checking)
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the scheduled run to start", ls.agent.takingDirection)
		meet()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the goal done", req)
		}
		endRun()
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
	t.Run("set while a scheduled run runs and met at its first check pushes done", func(t *testing.T) {
		verdicts, _ := verdictHandler(`{"ok": true, "reason": "it exists"}`)
		url, endRun := holdScheduledRun(t, verdicts)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the scheduled run to start", ls.agent.takingDirection)
		if _, err := ls.goalCommand("DONE.md exists", false, ""); err != nil {
			t.Fatal(err)
		}
		endRun()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the goal done", req)
		}
		awaitGoalSettled(t, ls)
		noAttention(t, s, got)
	})
	t.Run("one a scheduled run set stays quiet when met", func(t *testing.T) {
		s, ls, got := goalSession(t, `{"ok": true, "reason": "healthy"}`)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		// As the scheduled run's turn calling the goal tool leaves it.
		if err := ls.agent.CreateGoal("the deploy is healthy"); err != nil {
			t.Fatal(err)
		}
		ls.armGoalCheck()
		awaitGoalSettled(t, ls)
		noAttention(t, s, got)
	})
	t.Run("one a scheduled run set stays quiet when met after another turn", func(t *testing.T) {
		s, ls, got := goalSession(t, `{"ok": false, "reason": "still rolling out"}`, `{"ok": true, "reason": "healthy"}`)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		if err := ls.agent.CreateGoal("the deploy is healthy"); err != nil {
			t.Fatal(err)
		}
		ls.armGoalCheck()
		awaitGoalSettled(t, ls)
		noAttention(t, s, got)
	})
	for name, verdicts := range map[string][]string{
		"met at once":                 {`{"ok": true, "reason": "healthy"}`},
		"met after a turn of its own": {`{"ok": false, "reason": "still rolling out"}`, `{"ok": true, "reason": "healthy"}`},
	} {
		t.Run("a turn of yours under one a scheduled run set pushes done once, "+name, func(t *testing.T) {
			s, ls, got := goalSession(t, verdicts...)
			runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
			if err := ls.agent.CreateGoal("the deploy is healthy"); err != nil {
				t.Fatal(err)
			}
			runTurn(t, ls)
			if req := awaitAttention(t, got); req.Kind != attentionDone {
				t.Fatalf("push = %+v, want your turn done", req)
			}
			awaitGoalSettled(t, ls)
			noAttention(t, s, got)
		})
	}
	t.Run("one you set as the session is renamed and then clear leaves a later scheduled run quiet", func(t *testing.T) {
		s, ls, got := goalSession(t)
		if err := ls.beginHeaderChange(); err != nil {
			t.Fatal(err)
		}
		if _, err := ls.goalCommand("DONE.md exists", false, ""); err != nil {
			t.Fatal(err)
		}
		ls.endFork()
		if _, err := ls.goalCommand("clear", false, ""); err != nil {
			t.Fatal(err)
		}
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		noAttention(t, s, got)
	})
	t.Run("a failed turn whose check fails too pushes once", func(t *testing.T) {
		url, _, _ := failingModel(t, http.StatusBadRequest, []byte(`{"error":{"message":"the model refused"}}`))
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.goalCommand("DONE.md exists", false, ""); err != nil {
			t.Fatal(err)
		}
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want failed", req)
		}
		// Checking clears only once the failed check has had its say.
		testwait.Within(t, 15*time.Second, "the check to fail", func() bool {
			for _, ev := range sessionEvents(ls) {
				if ev.Goal != nil && ev.Goal.Err != "" {
					return !ls.agent.GoalStatus().Checking
				}
			}
			return false
		})
		noAttention(t, s, got)
	})
}

// holdScheduledRun serves next, holding the requests of the scheduled run "check the deploy" until endRun.
func holdScheduledRun(t *testing.T, next http.Handler) (url string, endRun func()) {
	t.Helper()
	held := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "check the deploy") && !strings.Contains(string(body), "completion checker") {
			<-held
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	endRun = sync.OnceFunc(func() { close(held) })
	t.Cleanup(endRun)
	return srv.URL, endRun
}

func TestAttentionKeepsAGoalsOriginAcrossARestart(t *testing.T) {
	setTestHome(t)
	a := goalAgent(t, "http://unused.invalid")
	a.ensureSessionHeader()
	// As a scheduled run's turn calling the goal tool leaves it.
	a.scheduledWork.Store(true)
	if err := a.CreateGoal("the deploy is healthy"); err != nil {
		t.Fatal(err)
	}
	saved, _, _, err := LoadSession(a.sessionId)
	if err != nil {
		t.Fatal(err)
	}
	restarted := goalAgent(t, "http://unused.invalid")
	restarted.SeedSessionHeader(saved)
	if !restarted.goalScheduled() {
		t.Fatal("the scheduled run's goal came back as the user's, so meeting it would notify the user")
	}
	// A goal saved before goals kept their origin is the user's.
	saved.Goal.Scheduled = false
	restarted.SeedSessionHeader(saved)
	if restarted.goalScheduled() {
		t.Fatal("a goal with no recorded origin came back as a scheduled run's")
	}
}

// dispatchDuring runs p held at the model, leaves a call running in the background from it, and lets the turn end.
func dispatchDuring(t *testing.T, ls *liveSession, release func(), p turnPrompt) (finish func(string)) {
	t.Helper()
	if _, err := ls.submit(p); err != nil {
		t.Fatal(err)
	}
	finish = ls.agent.detachFunc()("call-1", "WebFetch")
	release()
	waitTurnFlagCleared(t, ls)
	return finish
}

func TestAttentionWhenBackgroundWorkWakesTheSession(t *testing.T) {
	t.Run("the user's work after a scheduled run pushes done", func(t *testing.T) {
		url, release := heldModel(t)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		finish := dispatchDuring(t, ls, release, turnPrompt{text: "fetch the docs", turnId: newTurnId()})
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the user's turn done", req)
		}
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		noAttention(t, s, got)
		finish("the docs")
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the work's wake done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a scheduled run's work after the user's turn stays quiet", func(t *testing.T) {
		url, release := heldModel(t)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		finish := dispatchDuring(t, ls, release, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		noAttention(t, s, got)
		runTurn(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the user's turn done", req)
		}
		finish("the deploy is healthy")
		testwait.Within(t, 10*time.Second, "the work's wake to read it", func() bool { return !ls.agent.PendingSubagentWork() })
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
	scheduledWork := subagentOutcome{id: "task-1", description: "check the deploy", content: "healthy", scheduled: true}
	usersWork := subagentOutcome{id: "task-1", description: "check the deploy", content: "healthy"}
	monitorEvents := subagentOutcome{id: "bash-1", description: "tail the log", monitorBatch: &monitorBatch{lines: []string{"ERROR disk full"}}}
	monitorEnd := subagentOutcome{id: "bash-1", description: "tail the log", monitorEnd: "exited with code 0"}
	// queueUnwoken leaves a result waiting as one that lands between a turn's last request and its end does, with no wake yet.
	queueUnwoken := func(ls *liveSession, r subagentOutcome) {
		ls.agent.subagentsMu.Lock()
		defer ls.agent.subagentsMu.Unlock()
		ls.agent.pendingResults = append(ls.agent.pendingResults, r)
	}
	// awaitTakesUsersWork holds until the running scheduled run has taken the user's work, which it counts before taking.
	awaitTakesUsersWork := func(t *testing.T, ls *liveSession) {
		t.Helper()
		testwait.Within(t, 10*time.Second, "the scheduled run to take the work", func() bool { return !ls.agent.PendingSubagentWork() })
	}
	for name, r := range map[string]subagentOutcome{"a scheduled run's work": scheduledWork, "a monitor's events": monitorEvents} {
		t.Run("the user's reply with only "+name+" waiting pushes done", func(t *testing.T) {
			s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
			got := recordAttention(s, 0)
			ls := attentionSession(t, s, true)
			leave := watchAttention(t, ls)
			runTurn(t, ls)
			awaitWaitingForWatchers(t, ls)
			queueUnwoken(ls, r)
			leave()
			if req := awaitAttention(t, got); req.Kind != attentionDone {
				t.Fatalf("push = %+v, want the user's turn done", req)
			}
		})
	}
	t.Run("the user's reply with their own work waiting leaves the push to its wake", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		queueUnwoken(ls, usersWork)
		leave()
		noAttention(t, s, got)
	})
	t.Run("a scheduled run that takes the user's work pushes done", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		queueUnwoken(ls, usersWork)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		if ls.agent.PendingSubagentWork() {
			t.Fatal("the scheduled run left the user's work to a wake")
		}
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the user's work done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a scheduled run that takes the user's work pushes once with the user's reply", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		queueUnwoken(ls, usersWork)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a scheduled run that takes the user's work pushes once when the user leaves while it runs", func(t *testing.T) {
		url, release := heldModelFor(t, "check the deploy")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		queueUnwoken(ls, usersWork)
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitTakesUsersWork(t, ls)
		leave()
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while the run that will report the user's work still ran", <-got)
		}
		release()
		waitTurnFlagCleared(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a scheduled run that takes the user's work pushes once when the user leaves as it takes it", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		queueUnwoken(ls, usersWork)
		awaitTaking, release := holdTakingUsersWork(t, ls)
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitTaking()
		leave()
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while the run that will report the user's work still ran", <-got)
		}
		release()
		waitTurnFlagCleared(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a scheduled run that took the user's work and resumes its usage-limit wait pushes done", func(t *testing.T) {
		url, limited, _ := usageLimitedModel(t)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		queueUnwoken(ls, usersWork)
		handOverFirstWait(t, s, ls, limited)
		// The run that hands its wait over reports nothing.
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		noAttention(t, s, got)
		// The handoff falls through, so this daemon goes on with the wait.
		s.handingOver.Store(false)
		s.handoff.Store(nil)
		if wait := ls.unloadRecord().limitWait; wait == nil || !wait.Scheduled || wait.UsersInput <= wait.ReportedInput {
			t.Fatalf("handed-off wait = %+v, want a scheduled run's work that reports", wait)
		}
		ls.keepHandedOffWaits()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the user's work done", req)
		}
		waitTurnFlagCleared(t, ls)
		if !ls.agent.scheduledWork.Load() {
			t.Fatal("work the resumed run starts counts as the user's")
		}
		noAttention(t, s, got)
	})
	t.Run("a goal met while a scheduled run that took the user's work runs pushes once", func(t *testing.T) {
		url, release := heldModel(t)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		queueUnwoken(ls, usersWork)
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitTakesUsersWork(t, ls)
		ls.goalEnded(attentionDone)
		attentionSettled(t, s)
		release()
		waitTurnFlagCleared(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	wakeFor := func(t *testing.T, r subagentOutcome) (*appServer, *liveSession, <-chan attentionRequest) {
		t.Helper()
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		ls.agent.queueSubagentOutcome(r, ls.agent.currentSubagentEpoch())
		testwait.Within(t, 10*time.Second, "the wake to read the result", func() bool { return !ls.agent.PendingSubagentWork() })
		waitTurnFlagCleared(t, ls)
		return s, ls, got
	}
	t.Run("a wake for a monitor's events stays quiet, and what it starts is the user's", func(t *testing.T) {
		s, ls, got := wakeFor(t, monitorEvents)
		noAttention(t, s, got)
		if ls.agent.scheduledWork.Load() {
			t.Fatal("work the wake started counts as a scheduled run's")
		}
	})
	t.Run("a goal met after a monitor's wake pushes done", func(t *testing.T) {
		verdict := make(chan struct{})
		handler, _, checking := holdFirstCheck(verdict, `{"ok": true, "reason": "it exists"}`)
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		meet := sync.OnceFunc(func() { close(verdict) })
		t.Cleanup(meet)
		s, _ := newTestServerFor(t, srv.URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.goalCommand("DONE.md exists", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the goal's check to start", checking)
		ls.agent.queueSubagentOutcome(monitorEvents, ls.agent.currentSubagentEpoch())
		testwait.Within(t, 10*time.Second, "the wake to read the events", func() bool { return !ls.agent.PendingSubagentWork() })
		waitTurnFlagCleared(t, ls)
		meet()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the goal done", req)
		}
		awaitGoalSettled(t, ls)
		noAttention(t, s, got)
	})
	t.Run("a wake for a monitor's end pushes done", func(t *testing.T) {
		s, _, got := wakeFor(t, monitorEnd)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the wake done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a monitor's wake that resumes its usage-limit wait stays quiet, and what it starts is the user's", func(t *testing.T) {
		s, ls, got := wakeFor(t, monitorEvents)
		noAttention(t, s, got)
		// As the wake leaves it when it hands its wait over for a handoff that then doesn't run.
		ls.agent.handedOffWait.Store(&waitHandoff{resumeAt: time.Now()})
		if wait := ls.unloadRecord().limitWait; wait.Scheduled || wait.UsersInput > wait.ReportedInput {
			t.Fatalf("handed-off wait = %+v, want quiet work of the user's", *wait)
		}
		ls.keepHandedOffWaits()
		if ls.agent.scheduledWork.Load() {
			t.Fatal("work the resumed wake starts counts as a scheduled run's")
		}
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
}

// handOverFirstWait has ls's daemon hand over, ending ls's first usage-limit wait for it as it does a turn doing nothing else;
// later waits pass at once, the limit reset.
func handOverFirstWait(t *testing.T, s *appServer, ls *liveSession, limited *atomic.Bool) {
	t.Helper()
	s.handingOver.Store(true)
	s.handoff.Store(&daemonHandoff{mainSocket: filepath.Join(t.TempDir(), "unused.sock")})
	waits := stubUsageLimitWait(t)
	stub := waitForUsageLimit
	waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
		if len(waits.at) == 0 {
			awaitShownWait(t, ls)
			ls.handOffLimitWait()
		} else {
			limited.Store(false)
		}
		return stub(ctx, at, keepWaiting)
	}
}

// resumeElsewhere sends ls's handed-off wait through the handoff record to a fresh session and resumes it there, as the next
// daemon does.
func resumeElsewhere(t *testing.T, s *appServer, ls *liveSession) *liveSession {
	t.Helper()
	sent, err := json.Marshal(handedOver(ls.unloadRecord()))
	if err != nil {
		t.Fatal(err)
	}
	var moved handedOverSession
	if err := json.Unmarshal(sent, &moved); err != nil || moved.LimitWait == nil {
		t.Fatalf("handed over %s, want the main turn's wait", sent)
	}
	next := attentionSession(t, s, true)
	next.resumeLimitWait(*moved.LimitWait)
	return next
}

// A session still busy stays on the daemon handing over until it settles, so what it asks or finishes meanwhile still pushes.
func TestAttentionWhileTheDaemonHandsOver(t *testing.T) {
	t.Run("a session still here pushes its approval", func(t *testing.T) {
		s, _ := newTestServer(t)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		s.handingOver.Store(true)
		askApproval(t, ls, serverapi.ApprovalKindConfirm)
		if req := awaitAttention(t, got); req.Kind != attentionApproval {
			t.Fatalf("push = %+v, want the approval", req)
		}
	})
	t.Run("a session still here pushes its turn's end", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		s.handingOver.Store(true)
		runTurn(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
	})
}

func TestAttentionCountsAMovedShortcutAsTheUsers(t *testing.T) {
	rig := newClientTestRigWithModel(t, newShellTurnServer(t).URL)
	id := rig.newSession(t)
	ran := rig.runner(t, id)
	ls := rig.server.get(id)
	t.Cleanup(func() { ls.agent.shellTasks.KillAllAndWait(t.Context()) })
	// As the last turn left it when that turn was a scheduled run.
	ls.agent.scheduledWork.Store(true)

	results := make(chan tui.ShellResult, 1)
	go func() {
		res, _ := ran.RunShellCommand(t.Context(), "sleep 30", nil)
		results <- res
	}()
	testwait.Within(t, 15*time.Second, "the command to start", func() bool {
		ls.agent.shortcutMu.Lock()
		defer ls.agent.shortcutMu.Unlock()
		return ls.agent.shortcutMove != nil
	})
	if err := ran.BackgroundCommands(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-results
	task := ls.agent.shellTasks.Get("bash-1")
	if task == nil {
		t.Fatal("the command did not move to the background")
	}
	if task.scheduled {
		t.Fatal("the moved command counts as a scheduled run's, so its end would never notify the user")
	}
}

func TestAttentionCountsAChildsWorkAsItsOwn(t *testing.T) {
	t.Run("a command it moves to the main session", func(t *testing.T) {
		printed := filepath.Join(t.TempDir(), "printed")
		root, _, _ := sendNowAgent(t, fmt.Sprintf("touch %q; sleep 30", printed))
		t.Cleanup(func() { root.shellTasks.KillAllAndWait(t.Context()) })
		child := root.newChildAgent(root, childSpec{taskId: "task-1", model: "m", workspace: root.workspace, mode: permissions.ModeBypass, ceiling: permissions.ModeBypass})
		// The user's task runs the command while a scheduled run has the main session.
		root.scheduledWork.Store(true)
		moveDuringTurn(t, child, root, printed)
		task := root.shellTasks.Get("bash-1")
		if task == nil {
			t.Fatal("the command did not move to the main session's background commands")
		}
		if task.scheduled {
			t.Fatal("the user's task's command counts as a scheduled run's, so its end would never notify the user")
		}
	})
	t.Run("a command it moves in a turn you prompt after a scheduled run's task", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("send now tests need bash")
		}
		setTestHome(t)
		printed := filepath.Join(t.TempDir(), "printed")
		var called atomic.Bool
		srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
			if strings.Contains(body, "build it") && called.CompareAndSwap(false, true) {
				return http.StatusOK, sseBashCall(fmt.Sprintf("touch %q; sleep 30", printed))
			}
			return http.StatusOK, sseText("on it")
		}))
		t.Cleanup(srv.Close)
		root := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "m", Workspace: t.TempDir(), Mode: permissions.ModeBypass})
		root.modelMetadataLoaded = true
		t.Cleanup(func() { root.shellTasks.KillAllAndWait(t.Context()) })
		root.scheduledWork.Store(true)
		if _, _, err := root.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "check the deploy", Prompt: "check the deploy"}); err != nil {
			t.Fatal(err)
		}
		root.scheduledWork.Store(false)
		moveDuringTurn(t, root.subagentById("task-1"), root, printed)
		task := root.shellTasks.Get("bash-1")
		if task == nil {
			t.Fatal("the command did not move to the main session's background commands")
		}
		if task.scheduled {
			t.Fatal("the command of a turn you prompted counts as the scheduled run's, so its end would never notify you")
		}
	})
	t.Run("a subagent it spawns", func(t *testing.T) {
		url, release := heldModelFor(t, "inspect the logs")
		root := NewAgent(AgentConfig{
			Client: parallelworks.NewClient(url), Model: "glm-4.6",
			Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, MaxSubagentDepth: 2,
		})
		root.modelMetadataLoaded = true
		if _, _, err := root.runSubagent(t.Context(), SubagentRequest{ID: "task-c", Description: "child", Prompt: "p"}); err != nil {
			t.Fatal(err)
		}
		child := root.subagentById("task-c")
		// A scheduled run's task, still running once the user has the main session.
		child.scheduledWork.Store(true)
		returned := make(chan error, 1)
		go func() {
			_, _, err := child.runSubagent(t.Context(), SubagentRequest{ID: "task-g", Description: "grandchild", Prompt: "inspect the logs"})
			returned <- err
		}()
		var grandchild *Agent
		testwait.Within(t, 10*time.Second, "the subagent to run", func() bool {
			grandchild = root.subagentById("task-g")
			return grandchild != nil && grandchild.takingDirection()
		})
		if !grandchild.sendToMain("the logs are clean") {
			t.Fatal("the subagent's message did not reach the session")
		}
		if !root.pendingWorkScheduled() {
			t.Fatal("the scheduled run's task's subagent counts as the user's, so what it tells the session would notify the user")
		}
		release()
		if err := <-returned; err != nil {
			t.Fatal(err)
		}
	})
}

func TestAttentionCountsASubtaskAsTheUsers(t *testing.T) {
	agent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(newShellTurnServer(t).URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits,
	})
	agent.modelMetadataLoaded = true
	// As the last turn left it when that turn was a scheduled run.
	agent.scheduledWork.Store(true)
	queued := make(chan struct{}, 1)
	agent.uiSend = func(msg any) bool {
		if _, ok := msg.(subagentWorkQueuedMsg); ok {
			select {
			case queued <- struct{}{}:
			default:
			}
		}
		return true
	}
	if _, err := handleSubtask(t.Context(), agent, "fix 1 and 2 in a separate pass"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-queued:
	case <-time.After(5 * time.Second):
		t.Fatal("the subtask never queued its result")
	}
	if !agent.PendingSubagentWork() {
		t.Fatal("the subtask's result is not pending")
	}
	if agent.pendingWorkScheduled() {
		t.Fatal("the subtask's result counts as a scheduled run's, so its end would never notify the user")
	}
}

func TestAttentionCountsYourDirectionToAScheduledRunsTask(t *testing.T) {
	// taskDuring has run, held at the model, start a task held there too, as the run's Task call does; before readies the session.
	taskDuring := func(t *testing.T, run turnPrompt, background bool, before func(*liveSession)) (s *appServer, ls *liveSession, got <-chan attentionRequest, endRun, endTask func(), returned <-chan struct{}) {
		t.Helper()
		url, releases, arrived := heldModelForEach(t, run.text, "inspect the logs")
		s, _ = newTestServerFor(t, url)
		got = recordAttention(s, 0)
		ls = attentionSession(t, s, true)
		if before != nil {
			before(ls)
		}
		if _, err := ls.submit(run); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the run to start", ls.agent.takingDirection)
		done := make(chan struct{})
		go func() {
			defer close(done)
			if _, _, err := ls.agent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "inspect the logs", Prompt: "inspect the logs", Background: background}); err != nil {
				t.Error(err)
			}
		}()
		awaitArrived(t, arrived[1])
		return s, ls, got, releases[0], releases[1], done
	}
	scheduledTask := func(t *testing.T, background bool, before func(*liveSession)) (s *appServer, ls *liveSession, got <-chan attentionRequest, endRun, endTask func(), returned <-chan struct{}) {
		t.Helper()
		return taskDuring(t, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}, background, before)
	}
	awaitReturned := func(t *testing.T, returned <-chan struct{}) {
		t.Helper()
		select {
		case <-returned:
		case <-time.After(10 * time.Second):
			t.Fatal("the task never returned to the run")
		}
	}
	t.Run("a foreground one makes the run's end push done", func(t *testing.T) {
		s, ls, got, endRun, endTask, returned := scheduledTask(t, false, nil)
		if _, delivered := ls.agent.DirectSubagent("task-1", "skip the vendored code"); !delivered {
			t.Fatal("the direction did not reach the task")
		}
		endTask()
		awaitReturned(t, returned)
		endRun()
		waitTurnFlagCleared(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the run you directed done", req)
		}
		if ls.agent.scheduledWork.Load() {
			t.Fatal("work the run starts after your direction to its task counts as the scheduled run's")
		}
		noAttention(t, s, got)
	})
	t.Run("a foreground one pushes once, in place of your reply, when you leave before it returns", func(t *testing.T) {
		var leave func()
		s, ls, got, endRun, endTask, returned := scheduledTask(t, false, func(ls *liveSession) {
			leave = watchAttention(t, ls)
			runTurn(t, ls)
			awaitWaitingForWatchers(t, ls)
		})
		if _, delivered := ls.agent.DirectSubagent("task-1", "skip the vendored code"); !delivered {
			t.Fatal("the direction did not reach the task")
		}
		leave()
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while the run you directed still ran", <-got)
		}
		endTask()
		awaitReturned(t, returned)
		endRun()
		waitTurnFlagCleared(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the run you directed done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a foreground one pushes once, in place of your reply, when you leave as it takes yours", func(t *testing.T) {
		var leave, awaitTaking, release func()
		s, ls, got, endRun, endTask, returned := scheduledTask(t, false, func(ls *liveSession) {
			leave = watchAttention(t, ls)
			runTurn(t, ls)
			awaitWaitingForWatchers(t, ls)
			awaitTaking, release = holdTakingUsersWork(t, ls)
		})
		if _, delivered := ls.agent.DirectSubagent("task-1", "skip the vendored code"); !delivered {
			t.Fatal("the direction did not reach the task")
		}
		endTask()
		awaitTaking()
		leave()
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while the run you directed still ran", <-got)
		}
		release()
		awaitReturned(t, returned)
		endRun()
		waitTurnFlagCleared(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the run you directed done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a foreground one you take back leaves the run quiet", func(t *testing.T) {
		s, ls, got, endRun, endTask, returned := scheduledTask(t, false, nil)
		id, delivered := ls.agent.DirectSubagent("task-1", "skip the vendored code")
		if !delivered {
			t.Fatal("the direction did not reach the task")
		}
		if taken := ls.agent.subagentById("task-1").withdrawUserNotes([]string{id}); len(taken) != 1 {
			t.Fatal("the direction could not be taken back")
		}
		endTask()
		awaitReturned(t, returned)
		endRun()
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
	// monitorNews leaves a monitor's events for the wake to deliver.
	monitorNews := func(ls *liveSession) {
		ls.agent.subagentsMu.Lock()
		defer ls.agent.subagentsMu.Unlock()
		ls.agent.pendingResults = append(ls.agent.pendingResults, subagentOutcome{id: "bash-1", description: "tail the log", monitorBatch: &monitorBatch{lines: []string{"ERROR disk full"}}})
	}
	t.Run("a foreground one of a monitor's wake that stops at its step limit with yours unread makes the wake's end push done", func(t *testing.T) {
		url, atLimit, endTask, endRun := stepLimitedModelHolding(t, "inspect the logs", "the log has news")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		ls.agent.subagentMaxTurns = 1
		monitorNews(ls)
		if _, err := ls.submit(turnPrompt{text: "the log has news", wake: true, turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the wake to start", ls.agent.takingDirection)
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			if _, _, err := ls.agent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "inspect the logs", Prompt: "inspect the logs"}); err != nil {
				t.Error(err)
			}
		}()
		awaitStepLimit(t, atLimit)
		if _, delivered := ls.agent.DirectSubagent("task-1", "skip the vendored code"); !delivered {
			t.Fatal("the direction did not reach the task")
		}
		endTask()
		awaitReturned(t, returned)
		if !ls.agent.subagentById("task-1").hasPendingNotes() {
			t.Fatal("the task read the direction past its step limit")
		}
		endRun()
		waitTurnFlagCleared(t, ls)
		attentionSettled(t, s)
		if len(got) != 1 {
			t.Fatalf("pushed %d times, want the wake you directed done once", len(got))
		}
		if req := <-got; req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the wake you directed done", req)
		}
	})
	t.Run("a foreground one of a monitor's wake makes the wake's end push done", func(t *testing.T) {
		wake := turnPrompt{text: "the log has news", wake: true, turnId: newTurnId()}
		s, ls, got, endRun, endTask, returned := taskDuring(t, wake, false, monitorNews)
		if _, delivered := ls.agent.DirectSubagent("task-1", "skip the vendored code"); !delivered {
			t.Fatal("the direction did not reach the task")
		}
		endTask()
		awaitReturned(t, returned)
		endRun()
		waitTurnFlagCleared(t, ls)
		attentionSettled(t, s)
		if len(got) != 1 {
			t.Fatalf("pushed %d times, want the wake you directed done once", len(got))
		}
		if req := <-got; req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the wake you directed done", req)
		}
	})
	t.Run("a background one that stops at its step limit with yours unread makes its result push done", func(t *testing.T) {
		url, atLimit, release := stepLimitedModel(t, "inspect the logs")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		ls.agent.subagentMaxTurns = 1
		// As a scheduled run leaves it once it starts the task.
		ls.agent.scheduledWork.Store(true)
		if _, _, err := ls.agent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "inspect the logs", Prompt: "inspect the logs", Background: true}); err != nil {
			t.Fatal(err)
		}
		awaitStepLimit(t, atLimit)
		if _, delivered := ls.agent.DirectSubagent("task-1", "skip the vendored code"); !delivered {
			t.Fatal("the direction did not reach the task")
		}
		release()
		testwait.Within(t, 10*time.Second, "the task's result to be read", func() bool { return ls.agent.pendingBackgroundAgents() == 0 })
		waitTurnFlagCleared(t, ls)
		if !ls.agent.subagentById("task-1").hasPendingNotes() {
			t.Fatal("the task read the direction past its step limit")
		}
		attentionSettled(t, s)
		if len(got) != 1 {
			t.Fatalf("pushed %d times, want the task's wake done once", len(got))
		}
		if req := <-got; req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the task's wake done", req)
		}
	})
	for _, c := range []struct {
		name   string
		direct func(*testing.T, *liveSession) bool
		pushes int
	}{
		{"yours makes its result push done", func(_ *testing.T, ls *liveSession) bool {
			_, delivered := ls.agent.DirectSubagent("task-1", "skip the vendored code")
			return delivered
		}, 1},
		{"the main session's leaves it quiet", func(t *testing.T, ls *liveSession) bool {
			out, _, err := ls.agent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Prompt: "skip the vendored code", Resume: true})
			return err == nil && strings.Contains(out, "mid-task")
		}, 0},
	} {
		t.Run("direction to a background one: "+c.name, func(t *testing.T) {
			s, ls, got, endRun, endTask, returned := scheduledTask(t, true, nil)
			awaitReturned(t, returned)
			endRun()
			testwait.Within(t, 10*time.Second, "the scheduled run to end with its task still running", func() bool {
				ls.mu.Lock()
				defer ls.mu.Unlock()
				return !ls.turnActive
			})
			noAttention(t, s, got)
			if !c.direct(t, ls) {
				t.Fatal("the direction did not reach the task")
			}
			endTask()
			testwait.Within(t, 10*time.Second, "the task's result to be read", func() bool { return ls.agent.pendingBackgroundAgents() == 0 })
			waitTurnFlagCleared(t, ls)
			attentionSettled(t, s)
			if len(got) != c.pushes {
				t.Fatalf("pushed %d times, want %d", len(got), c.pushes)
			}
			for range c.pushes {
				if req := <-got; req.Kind != attentionDone {
					t.Fatalf("push = %+v, want the task's wake done", req)
				}
			}
		})
	}
}

func TestAttentionWaitEndsWithTheSession(t *testing.T) {
	s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
	got := recordAttention(s, 0)
	ls := attentionSession(t, s, true)
	watchAttention(t, ls)
	runTurn(t, ls)
	askApproval(t, ls, serverapi.ApprovalKindConfirm)
	awaitWaitingForWatchers(t, ls)
	s.shutdownAll("other")
	noAttention(t, s, got)
}

func TestAttentionWaitEndsWithTheDaemon(t *testing.T) {
	setTestHome(t)
	ctx, cancel := context.WithCancel(t.Context())
	s := newAppServer(ctx, parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll("other") })
	got := recordAttention(s, 0)
	ls := attentionSession(t, s, true)
	watchAttention(t, ls)
	askApproval(t, ls, serverapi.ApprovalKindConfirm)
	awaitWaitingForWatchers(t, ls)
	cancel()
	noAttention(t, s, got)
}

func TestAttentionSkipsASessionWithRemoteControlOff(t *testing.T) {
	s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
	got := recordAttention(s, 0)
	ls := attentionSession(t, s, false)
	askApproval(t, ls, serverapi.ApprovalKindAsk)
	noAttention(t, s, got)
	runTurn(t, ls)
	noAttention(t, s, got)
}

func TestAttentionNeedsAPlatformSignIn(t *testing.T) {
	s, _ := newTestServer(t)
	got := recordAttention(s, 0)
	ls := attentionSession(t, s, true)
	ls.agent.clientMu.Lock()
	ls.agent.client = parallelworks.NewClient("")
	ls.agent.clientMu.Unlock()
	askApproval(t, ls, serverapi.ApprovalKindConfirm)
	noAttention(t, s, got)
}

func TestAttentionWhenTheMainTurnEnds(t *testing.T) {
	t.Run("done", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		runTurn(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone || req.Session != ls.id {
			t.Fatalf("push = %+v, want done for session %s", req, ls.id)
		}
	})
	t.Run("a scheduled run that succeeds stays quiet", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		runTurn(t, ls)
		awaitAttention(t, got)
		if len(got) != 0 {
			t.Fatalf("the scheduled run pushed too: %+v", <-got)
		}
	})
	t.Run("a scheduled run that resumes its usage-limit wait stays quiet", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		// As the run leaves it when it hands its wait over.
		ls.agent.handedOffWait.Store(&waitHandoff{resumeAt: time.Now()})
		ls.resumeLimitWait(*ls.unloadRecord().limitWait)
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
	t.Run("a turn of yours that resumes its usage-limit wait pushes", func(t *testing.T) {
		url, limited, _ := usageLimitedModel(t)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		handOverFirstWait(t, s, ls, limited)
		// The turn that hands its wait over reports nothing; the one going on with it in the next daemon does.
		runTurn(t, ls)
		noAttention(t, s, got)
		next := resumeElsewhere(t, s, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone || req.Session != next.id {
			t.Fatalf("push = %+v, want done for the session that went on with the wait", req)
		}
		waitTurnFlagCleared(t, next)
		noAttention(t, s, got)
	})
	t.Run("a scheduled run after your pushed reply that resumes its usage-limit wait in the next daemon stays quiet", func(t *testing.T) {
		url, limited, _ := usageLimitedModel(t)
		limited.Store(false)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		runTurn(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want your reply done", req)
		}
		limited.Store(true)
		handOverFirstWait(t, s, ls, limited)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		next := resumeElsewhere(t, s, ls)
		waitTurnFlagCleared(t, next)
		noAttention(t, s, got)
	})
	t.Run("a scheduled run's wake that fails pushes", func(t *testing.T) {
		url, _, _ := failingModel(t, http.StatusBadRequest, []byte(`{"error":{"message":"the model refused"}}`))
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want the scheduled run failed", req)
		}
		runPrompt(t, ls, turnPrompt{text: "the deploy check is back", wake: true, turnId: newTurnId()})
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want the wake failed", req)
		}
	})
	t.Run("a scheduled run you direct pushes done", func(t *testing.T) {
		url, release := heldModel(t)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the scheduled run to take direction", ls.agent.takingDirection)
		if _, delivered := ls.agent.Steer("and check the logs"); !delivered {
			t.Fatal("the direction did not reach the scheduled run")
		}
		release()
		waitTurnFlagCleared(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the run you directed done", req)
		}
		if ls.agent.scheduledWork.Load() {
			t.Fatal("work the run starts after your direction counts as the scheduled run's")
		}
		noAttention(t, s, got)
	})
	t.Run("a scheduled run you direct pushes once with your reply when you leave as it takes the direction", func(t *testing.T) {
		url, answer := heldModelFor(t, "check the deploy")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		awaitTaking, release := holdTakingUsersWork(t, ls)
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the scheduled run to take direction", ls.agent.takingDirection)
		if _, delivered := ls.agent.Steer("and check the logs"); !delivered {
			t.Fatal("the direction did not reach the scheduled run")
		}
		answer()
		awaitTaking()
		leave()
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while the run you directed still ran", <-got)
		}
		release()
		waitTurnFlagCleared(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a turn of yours that stops at its step limit with your direction unread pushes done", func(t *testing.T) {
		url, atLimit, release := stepLimitedModel(t, "fix the build")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		ls.agent.maxTurns = 1
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitStepLimit(t, atLimit)
		if _, delivered := ls.agent.Steer("and check the logs"); !delivered {
			t.Fatal("the direction did not reach the turn")
		}
		release()
		waitTurnFlagCleared(t, ls)
		if !ls.agent.hasPendingNotes() {
			t.Fatal("the turn read the direction past its step limit")
		}
		attentionSettled(t, s)
		if len(got) == 0 {
			t.Fatal("no push for a turn that left your direction for you to pick up")
		}
		if req := <-got; req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
	})
	t.Run("a scheduled run you direct that stops at its step limit unread pushes once in place of your reply", func(t *testing.T) {
		url, atLimit, release := stepLimitedModel(t, "check the deploy")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		ls.agent.maxTurns = 1
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitStepLimit(t, atLimit)
		if _, delivered := ls.agent.Steer("and check the logs"); !delivered {
			t.Fatal("the direction did not reach the scheduled run")
		}
		leave()
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while the run you directed still ran", <-got)
		}
		release()
		waitTurnFlagCleared(t, ls)
		if !ls.agent.hasPendingNotes() {
			t.Fatal("the scheduled run read the direction past its step limit")
		}
		attentionSettled(t, s)
		if len(got) == 0 {
			t.Fatal("no push for a run that left your direction for you to pick up")
		}
		if req := <-got; req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	// A promptless message, as after a `!` command, starts a turn of yours too.
	for name, text := range map[string]string{"message": "and update the docs", "promptless message": ""} {
		t.Run("your "+name+" queued behind a scheduled run pushes once, at its own end", func(t *testing.T) {
			url, release := heldModelFor(t, "check the deploy")
			s, _ := newTestServerFor(t, url)
			got := recordAttention(s, 0)
			ls := attentionSession(t, s, true)
			leave := watchAttention(t, ls)
			runTurn(t, ls)
			awaitWaitingForWatchers(t, ls)
			if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
				t.Fatal(err)
			}
			if queued, err := ls.submit(turnPrompt{text: text, turnId: newTurnId()}); err != nil || !queued {
				t.Fatalf("submit = %v, %v; want your message queued behind the scheduled run", queued, err)
			}
			leave()
			attentionSettled(t, s)
			if len(got) > 0 {
				t.Fatalf("pushed %+v while your message still waited", <-got)
			}
			release()
			waitTurnFlagCleared(t, ls)
			if req := awaitAttention(t, got); req.Kind != attentionDone {
				t.Fatalf("push = %+v, want your message's turn done", req)
			}
			noAttention(t, s, got)
		})
	}
	t.Run("a reply with a scheduled run queued behind it", func(t *testing.T) {
		url, release := heldModel(t)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		queued, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		if err != nil || !queued {
			t.Fatalf("submit = %v, %v; want the scheduled run queued", queued, err)
		}
		release()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the reply done", req)
		}
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
	t.Run("a scheduled run that answers your ! command in its place pushes done", func(t *testing.T) {
		model := newShellTurnServer(t)
		s, srv := newTestServerFor(t, model.URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		gate := filepath.Join(t.TempDir(), "gate")
		if err := exec.CommandContext(t.Context(), "mkfifo", gate).Run(); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
		ran := make(chan struct{})
		go func() {
			defer close(ran)
			body, _ := json.Marshal(serverapi.ShellRequest{Command: "cat " + gate})
			if status, out := do(t, http.MethodPost, srv.URL+"/v1/sessions/"+ls.id+"/shell", bytes.NewReader(body)); status != http.StatusOK {
				t.Errorf("shell = %d %s", status, out)
			}
		}()
		testwait.Within(t, 10*time.Second, "the command to start", func() bool {
			ls.agent.shortcutMu.Lock()
			defer ls.agent.shortcutMu.Unlock()
			return ls.agent.shortcutMove != nil
		})
		// The run starts behind the command, so it reads the command's record before anything of its own.
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		opened := make(chan error, 1)
		go func() { opened <- os.WriteFile(gate, []byte("open\n"), 0o600) }()
		select {
		case err := <-opened:
			if err != nil {
				t.Fatal(err)
			}
		case <-ran:
			t.Fatal("the command ended without reading its gate")
		case <-time.After(10 * time.Second):
			t.Fatal("the command never read its gate")
		}
		<-ran
		waitTurnFlagCleared(t, ls)
		if msgs := model.lastMessages(); !slices.ContainsFunc(msgs, func(m parallelworks.ChatMessage) bool {
			return strings.Contains(contentText(m.Content), "<shell-input>cat ")
		}) {
			t.Fatal("the scheduled run never read the command's record")
		}
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the run that answered your command done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a scheduled run you direct as you take the direction back reads it and pushes done", func(t *testing.T) {
		url, releases, arrived := heldModelForEach(t, "check the deploy")
		release := releases[0]
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitArrived(t, arrived[0])
		id, delivered := ls.agent.Steer("and check the logs")
		if !delivered {
			t.Fatal("the direction did not reach the scheduled run")
		}
		awaitTaking, taken := holdTakingUsersWork(t, ls)
		release()
		awaitTaking()
		if withdrawn := ls.agent.withdrawUserNotes([]string{id}); len(withdrawn) > 0 {
			t.Fatal("direction the run had counted as read was taken back")
		}
		taken()
		waitTurnFlagCleared(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the run you directed done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("your prompt as the next daemon takes over a scheduled run's wait pushes done", func(t *testing.T) {
		url, release := heldModel(t)
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		next := attentionSession(t, s, true)
		if _, err := next.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		// As a scheduled run after your reply, which pushed, hands its wait over.
		next.resumeLimitWait(handedOffLimitWait{ResumeAt: time.Now(), Scheduled: true, UsersInput: 1, ReportedInput: 1})
		release()
		waitTurnFlagCleared(t, next)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want your reply done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a turn whose archive fails pushes done", func(t *testing.T) {
		url, release := heldModelFor(t, "fix the build")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "your turn to start", ls.agent.takingDirection)
		// A directory where the session's view goes fails the archive the turn's end carries out.
		view, err := sessionViewPath(ls.id)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(view, 0o700); err != nil {
			t.Fatal(err)
		}
		if !ls.deferArchive(archiveAgent) {
			t.Fatal("no turn to archive the session after")
		}
		release()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		noAttention(t, s, got)
	})
	t.Run("one that fails with your direction unread pushes failed once you leave, though your window takes the direction back", func(t *testing.T) {
		url, arrived, release := heldRefusalFor(t, "fix the build")
		s, srv := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitArrived(t, arrived)
		id, delivered := ls.agent.Steer("and check the logs")
		if !delivered {
			t.Fatal("the direction did not reach your turn")
		}
		release()
		waitTurnFlagCleared(t, ls)
		if ls.failure() == "" || !ls.agent.hasPendingNotes() {
			t.Fatal("your turn was meant to fail with your direction unread")
		}
		awaitWaitingForWatchers(t, ls)
		// As the terminal hands back to your input the direction a failed turn left unread.
		status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/direction/withdraw", serverapi.DirectionWithdrawRequest{Ids: []string{id}})
		if status != http.StatusOK || !strings.Contains(string(body), id) {
			t.Fatalf("withdraw = %d %s", status, body)
		}
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want failed", req)
		}
		noAttention(t, s, got)
	})
	t.Run("one that fails with your direction unread pushes failed once you leave, though your window takes the direction back as a scheduled run starts", func(t *testing.T) {
		came, held := make(chan struct{}, 1), make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		t.Cleanup(release)
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			// Only your turn fails: the scheduled run's requests carry your prompt too.
			if strings.Contains(string(body), "fix the build") && !strings.Contains(string(body), "check the deploy") {
				select {
				case came <- struct{}{}:
				default:
				}
				<-held
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"message":"the model refused"}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"on it\"}}]}\n\ndata: [DONE]\n\n")
		}))
		t.Cleanup(model.Close)
		arrived := (<-chan struct{})(came)
		s, srv := newTestServerFor(t, model.URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitArrived(t, arrived)
		id, delivered := ls.agent.Steer("and check the logs")
		if !delivered {
			t.Fatal("the direction did not reach your turn")
		}
		// As a scheduled command, which starts its run as yours ends and expands before the run reads anything.
		expanding, expanded := make(chan struct{}), make(chan struct{})
		expand := sync.OnceFunc(func() { close(expanded) })
		t.Cleanup(expand)
		scheduled := turnPrompt{text: "/check-deploy", scheduleID: "sched-1", turnId: newTurnId(), resolve: func(context.Context) string {
			close(expanding)
			<-expanded
			return "check the deploy"
		}}
		if queued, err := ls.submit(scheduled); err != nil || !queued {
			t.Fatalf("submit = %v, %v; want the scheduled run queued behind your turn", queued, err)
		}
		release()
		select {
		case <-expanding:
		case <-time.After(10 * time.Second):
			t.Fatal("the scheduled run never started")
		}
		if !ls.agent.hasPendingNotes() {
			t.Fatal("your turn was meant to end with your direction unread")
		}
		awaitWaitingForWatchers(t, ls)
		// As the terminal hands back to your input the direction your failed turn left unread.
		status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/direction/withdraw", serverapi.DirectionWithdrawRequest{Ids: []string{id}})
		if status != http.StatusOK || !strings.Contains(string(body), id) {
			t.Fatalf("withdraw = %d %s", status, body)
		}
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want failed", req)
		}
		expand()
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
	t.Run("failed", func(t *testing.T) {
		url, _, _ := failingModel(t, http.StatusBadRequest, []byte(`{"error":{"message":"the model refused"}}`))
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		runTurn(t, ls)
		if ls.failure() == "" {
			t.Fatal("the turn was meant to fail")
		}
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want failed", req)
		}
	})
}

func TestAttentionPushesOncePerBatchOfYourInput(t *testing.T) {
	usersWork := subagentOutcome{id: "task-1", description: "check the deploy", content: "healthy"}
	queueUnwoken := func(ls *liveSession) {
		ls.agent.subagentsMu.Lock()
		defer ls.agent.subagentsMu.Unlock()
		ls.agent.pendingResults = append(ls.agent.pendingResults, usersWork)
	}
	t.Run("everything of yours read while you watch pushes once when you leave", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		runTurn(t, ls)
		ls.agent.queueSubagentOutcome(usersWork, ls.agent.currentSubagentEpoch())
		testwait.Within(t, 10*time.Second, "the wake to read your work", func() bool { return !ls.agent.PendingSubagentWork() })
		waitTurnFlagCleared(t, ls)
		awaitWaitingForWatchers(t, ls)
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("input read after a push pushes again", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		runTurn(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want your reply done", req)
		}
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		noAttention(t, s, got)
		queueUnwoken(ls)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the run that read your work done", req)
		}
		runTurn(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want your next reply done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("your work still unread holds the push for the turn that reads it", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		queueUnwoken(ls)
		leave()
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while your work waited to be read", <-got)
		}
		ls.scheduleAutoWake()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the wake that read your work done", req)
		}
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
}

func TestAttentionSkipsATurnYouStopAndWhatYouReadBeforeIt(t *testing.T) {
	url, release := heldModelFor(t, "and update the docs")
	s, _ := newTestServerFor(t, url)
	got := recordAttention(s, 0)
	ls := attentionSession(t, s, true)
	leave := watchAttention(t, ls)
	runTurn(t, ls)
	awaitWaitingForWatchers(t, ls)
	if _, err := ls.submit(turnPrompt{text: "and update the docs", turnId: newTurnId()}); err != nil {
		t.Fatal(err)
	}
	testwait.Within(t, 10*time.Second, "your turn to start", ls.agent.takingDirection)
	ls.interrupt()
	waitTurnFlagCleared(t, ls)
	release()
	leave()
	noAttention(t, s, got)
	runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
	noAttention(t, s, got)
}

// A prompt a hook blocks never reaches the model, so there is no reply to push, and it takes the place of nothing that waits to.
func TestAttentionSkipsAPromptAHookBlocks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hook needs bash")
	}
	blockPrompts := func(t *testing.T, ls *liveSession) {
		t.Helper()
		script := filepath.Join(t.TempDir(), "block.sh")
		if err := os.WriteFile(script, []byte("#!/bin/bash\necho \"blocked for testing\" >&2\nexit 2\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		settings := filepath.Join(ls.agent.workspace, ".agents", "settings.json")
		if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settings, []byte(`{"hooks":{"UserPromptSubmit":[{"hooks":[{"command":"`+script+`"}]}]}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		attachTrustedHooks(t, ls.agent.workspace, ls.agent)
	}
	runBlocked := func(t *testing.T, ls *liveSession) {
		t.Helper()
		runTurn(t, ls)
		if !ls.agent.promptDropped {
			t.Fatal("the hook did not block your prompt")
		}
	}
	t.Run("yours pushes nothing", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		blockPrompts(t, ls)
		runBlocked(t, ls)
		noAttention(t, s, got)
	})
	t.Run("yours leaves your reply before it to push once you leave", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		blockPrompts(t, ls)
		runBlocked(t, ls)
		awaitWaitingForWatchers(t, ls)
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want your reply done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("yours leaves a scheduled run's failure before it to push once you leave", func(t *testing.T) {
		url, _, _ := failingModel(t, http.StatusBadRequest, []byte(`{"error":{"message":"the model refused"}}`))
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		if ls.failure() == "" {
			t.Fatal("the scheduled run was meant to fail")
		}
		blockPrompts(t, ls)
		runBlocked(t, ls)
		awaitWaitingForWatchers(t, ls)
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want the scheduled run's failure", req)
		}
		noAttention(t, s, got)
	})
}

// An approval's own push goes in place of a reply's push due with it, though not a failure's; once it has gone, later ends push
// again.
func TestAttentionGivesWayToAnApprovalsOwnPush(t *testing.T) {
	t.Run("a reply after it pushes too", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		askApproval(t, ls, serverapi.ApprovalKindConfirm)
		if req := awaitAttention(t, got); req.Kind != attentionApproval {
			t.Fatalf("push = %+v, want the approval", req)
		}
		runTurn(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want your reply done", req)
		}
	})
	t.Run("a reply after one watched past its cap pushes", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		s.attention.approvalGiveUp = 0
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		askApproval(t, ls, serverapi.ApprovalKindConfirm)
		attentionSettled(t, s)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want your reply done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a reply that gives way to it goes with it", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		askApproval(t, ls, serverapi.ApprovalKindConfirm)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionApproval {
			t.Fatalf("push = %+v, want the approval", req)
		}
		noAttention(t, s, got)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		noAttention(t, s, got)
	})
	t.Run("a failure beside it pushes too", func(t *testing.T) {
		url, _, _ := failingModel(t, http.StatusBadRequest, []byte(`{"error":{"message":"the model refused"}}`))
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		askApproval(t, ls, serverapi.ApprovalKindConfirm)
		runTurn(t, ls)
		if ls.failure() == "" {
			t.Fatal("your turn was meant to fail")
		}
		awaitWaitingForWatchers(t, ls)
		leave()
		kinds := []string{awaitAttention(t, got).Kind, awaitAttention(t, got).Kind}
		slices.Sort(kinds)
		if !slices.Equal(kinds, []string{attentionApproval, attentionFailed}) {
			t.Fatalf("pushes = %v, want the approval and your turn's failure", kinds)
		}
		noAttention(t, s, got)
	})
}

// A person acting on what holds a reply's push back has the session in front of them, and what they removed may leave no end
// to report the reply, so a later scheduled run's end doesn't.
func TestAttentionCountsWhatYouActOnAsReported(t *testing.T) {
	scheduledRunStaysQuiet := func(t *testing.T, s *appServer, ls *liveSession, got <-chan attentionRequest) {
		t.Helper()
		noAttention(t, s, got)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		noAttention(t, s, got)
	}
	t.Run("pausing your goal as its check runs", func(t *testing.T) {
		verdict := make(chan struct{})
		judge := sync.OnceFunc(func() { close(verdict) })
		t.Cleanup(judge)
		checks, _, checking := holdFirstCheck(verdict, `{"ok": false, "reason": "not yet"}`)
		model := httptest.NewServer(checks)
		t.Cleanup(model.Close)
		s, _ := newTestServerFor(t, model.URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.goalCommand("DONE.md exists", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the goal's check to start", checking)
		noAttention(t, s, got)
		if _, err := ls.goalCommand("pause", false, ""); err != nil {
			t.Fatal(err)
		}
		judge()
		awaitGoalSettled(t, ls)
		scheduledRunStaysQuiet(t, s, ls, got)
	})
	t.Run("clearing the conversation your work waits in", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		// As your task's result lands between the turn's last request and its end, with no wake yet.
		ls.agent.subagentsMu.Lock()
		ls.agent.pendingResults = append(ls.agent.pendingResults, subagentOutcome{id: "task-1", description: "check the deploy", content: "healthy"})
		ls.agent.subagentsMu.Unlock()
		leave()
		noAttention(t, s, got)
		if _, _, err := s.clearLive(t.Context(), ls, "", nil); err != nil {
			t.Fatal(err)
		}
		scheduledRunStaysQuiet(t, s, ls, got)
	})
	t.Run("answering an approval", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		approval := askApproval(t, ls, serverapi.ApprovalKindConfirm)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		if _, err := ls.answerApproval(approval.Id, serverapi.ApprovalAnswer{Allowed: true}); err != nil {
			t.Fatal(err)
		}
		leave()
		scheduledRunStaysQuiet(t, s, ls, got)
	})
	t.Run("stopping a task", func(t *testing.T) {
		url, release := heldModelFor(t, "inspect the logs")
		s, srv := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		if _, _, err := ls.agent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "inspect the logs", Prompt: "inspect the logs", Background: true}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the task to start", func() bool {
			child := ls.agent.subagentById("task-1")
			return child != nil && child.takingDirection()
		})
		if status, body := do(t, http.MethodPost, srv.URL+"/v1/sessions/"+ls.id+"/subagents/task-1/stop", nil); status != http.StatusNoContent {
			t.Fatalf("stop = %d %s", status, body)
		}
		release()
		leave()
		scheduledRunStaysQuiet(t, s, ls, got)
	})
	t.Run("stopping every task", func(t *testing.T) {
		s, srv := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		if status, body := do(t, http.MethodPost, srv.URL+"/v1/sessions/"+ls.id+"/subagents/stop-all", nil); status != http.StatusNoContent {
			t.Fatalf("stop all = %d %s", status, body)
		}
		leave()
		scheduledRunStaysQuiet(t, s, ls, got)
	})
	t.Run("clearing the tasks your work waits in", func(t *testing.T) {
		s, srv := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		ls.agent.subagentsMu.Lock()
		ls.agent.pendingResults = append(ls.agent.pendingResults, subagentOutcome{id: "task-1", description: "check the deploy", content: "healthy"})
		ls.agent.subagentsMu.Unlock()
		leave()
		noAttention(t, s, got)
		if status, body := do(t, http.MethodPost, srv.URL+"/v1/sessions/"+ls.id+"/subagents/clear", nil); status != http.StatusNoContent {
			t.Fatalf("clear tasks = %d %s", status, body)
		}
		scheduledRunStaysQuiet(t, s, ls, got)
	})
	// scheduledRunHeld runs a scheduled run, held at the model, after your reply whose push waits for you to leave.
	scheduledRunHeld := func(t *testing.T, held ...string) (s *appServer, srv *httptest.Server, ls *liveSession, got <-chan attentionRequest, leave func(), releases []func(), arrived []<-chan struct{}) {
		t.Helper()
		url, releases, arrived := heldModelForEach(t, append([]string{"check the deploy"}, held...)...)
		s, srv = newTestServerFor(t, url)
		got = recordAttention(s, 0)
		ls = attentionSession(t, s, true)
		leave = watchAttention(t, ls)
		runTurn(t, ls)
		awaitWaitingForWatchers(t, ls)
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitArrived(t, arrived[0])
		return s, srv, ls, got, leave, releases, arrived
	}
	takeBack := func(t *testing.T, url, id string) {
		t.Helper()
		status, body := postJSON(t, url, serverapi.DirectionWithdrawRequest{Ids: []string{id}})
		if status != http.StatusOK || !strings.Contains(string(body), id) {
			t.Fatalf("withdraw = %d %s", status, body)
		}
	}
	t.Run("taking back your direction", func(t *testing.T) {
		s, srv, ls, got, leave, releases, _ := scheduledRunHeld(t)
		id, delivered := ls.agent.Steer("and check the logs")
		if !delivered {
			t.Fatal("the direction did not reach the scheduled run")
		}
		takeBack(t, srv.URL+"/v1/sessions/"+ls.id+"/direction/withdraw", id)
		leave()
		releases[0]()
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
	t.Run("taking back your direction to a task", func(t *testing.T) {
		s, srv, ls, got, leave, releases, arrived := scheduledRunHeld(t, "inspect the logs")
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			if _, _, err := ls.agent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "inspect the logs", Prompt: "inspect the logs"}); err != nil {
				t.Error(err)
			}
		}()
		awaitArrived(t, arrived[1])
		id, delivered := ls.agent.DirectSubagent("task-1", "skip the vendored code")
		if !delivered {
			t.Fatal("the direction did not reach the task")
		}
		takeBack(t, srv.URL+"/v1/sessions/"+ls.id+"/subagents/task-1/direction/withdraw", id)
		leave()
		releases[1]()
		<-returned
		releases[0]()
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
	t.Run("taking back a queued message", func(t *testing.T) {
		s, srv, ls, got, leave, releases, _ := scheduledRunHeld(t)
		queued := turnPrompt{text: "and update the docs", turnId: newTurnId()}
		if ok, err := ls.submit(queued); err != nil || !ok {
			t.Fatalf("submit = %v, %v; want your message queued behind the scheduled run", ok, err)
		}
		if status, body := do(t, http.MethodDelete, srv.URL+"/v1/sessions/"+ls.id+"/queued/"+queued.turnId, nil); status != http.StatusNoContent {
			t.Fatalf("withdraw = %d %s", status, body)
		}
		leave()
		releases[0]()
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
}

// registerTask registers an idle task on ls unless one is there.
func registerTask(t *testing.T, ls *liveSession) {
	t.Helper()
	if ls.agent.subagentById("task-1") != nil {
		return
	}
	child := ls.agent.newChildAgent(ls.agent, childSpec{taskId: "task-1", model: "o:p/m", workspace: ls.agent.workspace, mode: ls.agent.engine.Mode()})
	if !ls.agent.registerSubagent(t.Context(), "task-1", child, func() {}, ls.agent.currentSubagentEpoch()) {
		t.Fatal("the task was not registered")
	}
}

// promptTask registers an idle task on ls and prompts it as the agent switcher does.
func promptTask(t *testing.T, ls *liveSession, prompt string) {
	t.Helper()
	registerTask(t, ls)
	if _, err := ls.submitChildTurn("task-1", prompt, nil, nil, false); err != nil {
		t.Fatal(err)
	}
}

// besideAnotherTaskRun keeps a run of the registered task going beside the turn you prompt on it, as a wait of the task's resumed
// here does from the moment it queues behind that turn.
func besideAnotherTaskRun(t *testing.T, ls *liveSession) {
	t.Helper()
	ls.agent.beginSubagentRun("task-1")
	t.Cleanup(func() { ls.agent.endSubagentRun("task-1", serverapi.SubagentDone) })
}

func stopTask(t *testing.T, srv *httptest.Server, ls *liveSession) {
	t.Helper()
	if status, body := do(t, http.MethodPost, srv.URL+"/v1/sessions/"+ls.id+"/subagents/task-1/stop", nil); status != http.StatusNoContent {
		t.Fatalf("stop = %d %s", status, body)
	}
}

func awaitTaskTurnEnded(t *testing.T, ls *liveSession) {
	t.Helper()
	testwait.Within(t, 10*time.Second, "the turn you prompted on the task to end", func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return !ls.childTurns["task-1"]
	})
}

func TestAttentionWhenATurnYouPromptOnATaskEnds(t *testing.T) {
	t.Run("its reply pushes done", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		promptTask(t, ls, "inspect the logs")
		awaitTaskTurnEnded(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone || req.Session != ls.id {
			t.Fatalf("push = %+v, want done for session %s", req, ls.id)
		}
		noAttention(t, s, got)
	})
	t.Run("one that fails pushes failed", func(t *testing.T) {
		url, _, _ := failingModel(t, http.StatusBadRequest, []byte(`{"error":{"message":"the model refused"}}`))
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		promptTask(t, ls, "inspect the logs")
		awaitTaskTurnEnded(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want failed", req)
		}
		noAttention(t, s, got)
	})
	t.Run("its reply while a scheduled run runs pushes at once, and the run's end stays quiet", func(t *testing.T) {
		url, endRun := heldModelFor(t, "check the deploy")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.submit(turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the scheduled run to start", ls.agent.takingDirection)
		promptTask(t, ls, "inspect the logs")
		awaitTaskTurnEnded(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want the task's reply done", req)
		}
		endRun()
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
	t.Run("its reply while your turn runs waits for yours, and both push once", func(t *testing.T) {
		url, release := heldModelFor(t, "fix the build")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "your turn to start", ls.agent.takingDirection)
		promptTask(t, ls, "inspect the logs")
		awaitTaskTurnEnded(t, ls)
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while your turn still ran", <-got)
		}
		release()
		waitTurnFlagCleared(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("your reply while it runs waits for it, and both push once", func(t *testing.T) {
		url, release := heldModelFor(t, "inspect the logs")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		promptTask(t, ls, "inspect the logs")
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "your turn to end", func() bool {
			ls.mu.Lock()
			defer ls.mu.Unlock()
			return !ls.turnActive
		})
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while the turn you prompted on the task still ran", <-got)
		}
		release()
		awaitTaskTurnEnded(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("one you stop holds nothing back and leaves a later scheduled run quiet", func(t *testing.T) {
		url, _ := heldModelFor(t, "inspect the logs")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		promptTask(t, ls, "inspect the logs")
		testwait.Within(t, 10*time.Second, "the task's turn to start", ls.agent.subagentById("task-1").takingDirection)
		ls.agent.StopSubagent("task-1")
		awaitTaskTurnEnded(t, ls)
		noAttention(t, s, got)
		runPrompt(t, ls, turnPrompt{text: "check the deploy", scheduleID: "sched-1", turnId: newTurnId()})
		noAttention(t, s, got)
		runTurn(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want your reply done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("your direction to it while it runs pushes once, with its reply", func(t *testing.T) {
		url, release := heldModelFor(t, "inspect the logs")
		s, _ := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		promptTask(t, ls, "inspect the logs")
		task := ls.agent.subagentById("task-1")
		testwait.Within(t, 10*time.Second, "the task's turn to start", task.takingDirection)
		if _, delivered := ls.agent.DirectSubagent("task-1", "and the auth logs"); !delivered {
			t.Fatal("the direction did not reach the task")
		}
		release()
		awaitTaskTurnEnded(t, ls)
		if task.hasPendingNotes() {
			t.Fatal("the task's turn ended without reading your direction")
		}
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("one that fails while your turn runs pushes failed once yours ends", func(t *testing.T) {
		held := make(chan struct{})
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			switch {
			case strings.Contains(string(body), "inspect the logs"):
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"message":"the model refused"}}`)
				return
			case strings.Contains(string(body), "fix the build"):
				<-held
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"on it\"}}]}\n\ndata: [DONE]\n\n")
		}))
		t.Cleanup(model.Close)
		release := sync.OnceFunc(func() { close(held) })
		t.Cleanup(release)
		s, _ := newTestServerFor(t, model.URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "your turn to start", ls.agent.takingDirection)
		promptTask(t, ls, "inspect the logs")
		awaitTaskTurnEnded(t, ls)
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while your turn still ran", <-got)
		}
		release()
		waitTurnFlagCleared(t, ls)
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want the task's failure", req)
		}
		noAttention(t, s, got)
	})
	t.Run("your turn that fails beside it pushes failed, though it ends with your direction unread", func(t *testing.T) {
		atLimit, held := make(chan struct{}, 1), make(chan struct{})
		var called atomic.Bool
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			switch {
			case strings.Contains(string(body), "fix the build"):
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"message":"the model refused"}}`)
				return
			case strings.Contains(string(body), limitSummaryInstruction):
				select {
				case atLimit <- struct{}{}:
				default:
				}
				<-held
			case strings.Contains(string(body), `"tools"`) && called.CompareAndSwap(false, true):
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, sseCall(0, "call-1", "ListDir", "{}")+"data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"on it\"}}]}\n\ndata: [DONE]\n\n")
		}))
		t.Cleanup(model.Close)
		release := sync.OnceFunc(func() { close(held) })
		t.Cleanup(release)
		s, _ := newTestServerFor(t, model.URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		task := ls.agent.newChildAgent(ls.agent, childSpec{taskId: "task-1", model: "o:p/m", workspace: ls.agent.workspace, mode: ls.agent.engine.Mode(), maxTurns: 1})
		if !ls.agent.registerSubagent(t.Context(), "task-1", task, func() {}, ls.agent.currentSubagentEpoch()) {
			t.Fatal("the task was not registered")
		}
		promptTask(t, ls, "inspect the logs")
		awaitStepLimit(t, atLimit)
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "your turn to fail", func() bool {
			ls.mu.Lock()
			defer ls.mu.Unlock()
			return !ls.turnActive
		})
		if ls.failure() == "" {
			t.Fatal("your turn was meant to fail")
		}
		if _, delivered := ls.agent.DirectSubagent("task-1", "and the auth logs"); !delivered {
			t.Fatal("the direction did not reach the task")
		}
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while the turn you prompted on the task still ran", <-got)
		}
		release()
		awaitTaskTurnEnded(t, ls)
		if !task.hasPendingNotes() {
			t.Fatal("the task read your direction past its step limit")
		}
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want your turn's failure", req)
		}
		noAttention(t, s, got)
	})
	t.Run("its reply pushes once you leave, though your window stops the task as the turn ends", func(t *testing.T) {
		s, srv := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		promptTask(t, ls, "inspect the logs")
		awaitTaskTurnEnded(t, ls)
		awaitWaitingForWatchers(t, ls)
		// As the terminal does once a turn it prompted on a task ends, with nothing left to stop.
		if status, body := do(t, http.MethodPost, srv.URL+"/v1/sessions/"+ls.id+"/subagents/task-1/stop", nil); status != http.StatusNoContent {
			t.Fatalf("stop = %d %s", status, body)
		}
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionDone {
			t.Fatalf("push = %+v, want done", req)
		}
		noAttention(t, s, got)
	})
	t.Run("one that fails with your direction unread pushes failed once you leave, though your window takes the direction back", func(t *testing.T) {
		url, arrived, release := heldRefusalFor(t, "inspect the logs")
		s, srv := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		promptTask(t, ls, "inspect the logs")
		awaitArrived(t, arrived)
		id, delivered := ls.agent.DirectSubagent("task-1", "and the auth logs")
		if !delivered {
			t.Fatal("the direction did not reach the task")
		}
		release()
		awaitTaskTurnEnded(t, ls)
		if !ls.agent.subagentById("task-1").hasPendingNotes() {
			t.Fatal("the task's turn read your direction")
		}
		awaitWaitingForWatchers(t, ls)
		// As the terminal hands back to the task's input the direction its failed turn left unread.
		status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/subagents/task-1/direction/withdraw", serverapi.DirectionWithdrawRequest{Ids: []string{id}})
		if status != http.StatusOK || !strings.Contains(string(body), id) {
			t.Fatalf("withdraw = %d %s", status, body)
		}
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want failed", req)
		}
		noAttention(t, s, got)
	})
	t.Run("one that fails with your direction unread pushes failed once you leave, though your window takes the direction back beside another run of the task", func(t *testing.T) {
		url, arrived, release := heldRefusalFor(t, "inspect the logs")
		s, srv := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		promptTask(t, ls, "inspect the logs")
		awaitArrived(t, arrived)
		besideAnotherTaskRun(t, ls)
		id, delivered := ls.agent.DirectSubagent("task-1", "and the auth logs")
		if !delivered {
			t.Fatal("the direction did not reach the task")
		}
		release()
		awaitTaskTurnEnded(t, ls)
		if !ls.agent.subagentById("task-1").hasPendingNotes() {
			t.Fatal("the task's turn read your direction")
		}
		if !ls.agent.taskRunning("task-1") {
			t.Fatal("the task's other run ended with the turn")
		}
		awaitWaitingForWatchers(t, ls)
		status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/subagents/task-1/direction/withdraw", serverapi.DirectionWithdrawRequest{Ids: []string{id}})
		if status != http.StatusOK || !strings.Contains(string(body), id) {
			t.Fatalf("withdraw = %d %s", status, body)
		}
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want failed", req)
		}
		noAttention(t, s, got)
	})
	t.Run("one that fails pushes failed once you leave, though your window relays its end as a stop beside another run of the task", func(t *testing.T) {
		url, _, _ := failingModel(t, http.StatusBadRequest, []byte(`{"error":{"message":"the model refused"}}`))
		s, srv := newTestServerFor(t, url)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		registerTask(t, ls)
		besideAnotherTaskRun(t, ls)
		promptTask(t, ls, "inspect the logs")
		awaitTaskTurnEnded(t, ls)
		awaitWaitingForWatchers(t, ls)
		// As the terminal relays the end of a turn it prompted on a task.
		stopTask(t, srv, ls)
		leave()
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want failed", req)
		}
		noAttention(t, s, got)
	})
	t.Run("your stop beside another run of the task after your window's relay counts as you acting", func(t *testing.T) {
		s, srv := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		leave := watchAttention(t, ls)
		registerTask(t, ls)
		besideAnotherTaskRun(t, ls)
		promptTask(t, ls, "inspect the logs")
		awaitTaskTurnEnded(t, ls)
		awaitWaitingForWatchers(t, ls)
		stopTask(t, srv, ls)
		stopTask(t, srv, ls)
		leave()
		noAttention(t, s, got)
	})
	t.Run("one that fails while your turn runs pushes failed, though yours ends with your direction unread", func(t *testing.T) {
		atLimit, held := make(chan struct{}, 1), make(chan struct{})
		var called atomic.Bool
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			switch {
			case strings.Contains(string(body), "inspect the logs"):
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"message":"the model refused"}}`)
				return
			case strings.Contains(string(body), limitSummaryInstruction):
				select {
				case atLimit <- struct{}{}:
				default:
				}
				<-held
			case strings.Contains(string(body), `"tools"`) && called.CompareAndSwap(false, true):
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, sseCall(0, "call-1", "ListDir", "{}")+"data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"on it\"}}]}\n\ndata: [DONE]\n\n")
		}))
		t.Cleanup(model.Close)
		release := sync.OnceFunc(func() { close(held) })
		t.Cleanup(release)
		s, _ := newTestServerFor(t, model.URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		ls.agent.maxTurns = 1
		if _, err := ls.submit(turnPrompt{text: "fix the build", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitStepLimit(t, atLimit)
		promptTask(t, ls, "inspect the logs")
		awaitTaskTurnEnded(t, ls)
		attentionSettled(t, s)
		if len(got) > 0 {
			t.Fatalf("pushed %+v while your turn still ran", <-got)
		}
		if _, delivered := ls.agent.Steer("and check the logs"); !delivered {
			t.Fatal("the direction did not reach your turn")
		}
		release()
		waitTurnFlagCleared(t, ls)
		if !ls.agent.hasPendingNotes() {
			t.Fatal("your turn read your direction past its step limit")
		}
		if req := awaitAttention(t, got); req.Kind != attentionFailed {
			t.Fatalf("push = %+v, want the task's failure", req)
		}
		noAttention(t, s, got)
	})
	t.Run("a scheduled run's task turn stays quiet", func(t *testing.T) {
		s, _ := newTestServerFor(t, newShellTurnServer(t).URL)
		got := recordAttention(s, 0)
		ls := attentionSession(t, s, true)
		// As a scheduled run leaves it once it starts the task.
		ls.agent.scheduledWork.Store(true)
		if _, _, err := ls.agent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "inspect the logs", Prompt: "inspect the logs", Background: true}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 10*time.Second, "the task's result to be read", func() bool { return ls.agent.pendingBackgroundAgents() == 0 })
		waitTurnFlagCleared(t, ls)
		noAttention(t, s, got)
	})
}

func TestAttentionPostsTheSessionToThePlatform(t *testing.T) {
	type posted struct {
		method, contentType string
		body                []byte
	}
	got := make(chan posted, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == attentionPath:
			body, _ := io.ReadAll(r.Body)
			got <- posted{r.Method, r.Header.Get("Content-Type"), body}
			w.WriteHeader(http.StatusAccepted)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"on it\"}}]}\n\ndata: [DONE]\n\n")
		default:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
		}
	}))
	t.Cleanup(srv.Close)
	s, _ := newTestServerFor(t, srv.URL)
	ls := attentionSession(t, s, true)
	ls.agent.setSessionName("Release prep")
	runTurn(t, ls)

	var p posted
	select {
	case p = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("no push reached the platform")
	}
	if p.method != http.MethodPost || p.contentType != "application/json" {
		t.Fatalf("sent %s with Content-Type %q, want a JSON POST", p.method, p.contentType)
	}
	var body map[string]any
	if err := json.Unmarshal(p.body, &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"store": s.storeId(), "session": ls.id, "kind": "done"}
	if fmt.Sprint(body) != fmt.Sprint(want) {
		t.Fatalf("body = %s, want exactly %v", p.body, want)
	}
}
