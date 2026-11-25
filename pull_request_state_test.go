package code

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/testwait"
)

// Tests never ask GitHub: a listing that shows a linked pull request would otherwise run gh.
func init() {
	lookupPullRequestState = func(context.Context, string) string { return "" }
}

// fakeGh answers with the state given per URL and counts what it was asked.
type fakeGh struct {
	mu     sync.Mutex
	states map[string]string
	asked  map[string]int
}

func (f *fakeGh) ask(_ context.Context, url string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked[url]++
	return f.states[url]
}

func (f *fakeGh) count(url string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[url]
}

func idle(w *pullRequestWatcher) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.running
}

func TestPullRequestWatcherKeepsTheStateGhReports(t *testing.T) {
	setTestHome(t)
	const id = "20240101-000000-cdcd"
	const url = "https://github.com/parallelworks/core/pull/23272"
	seedSession(t, id, "origin")
	(&Agent{sessionId: id}).recordPullRequest(url)
	gh := &fakeGh{states: map[string]string{url: serverapi.PullRequestOpen}, asked: map[string]int{}}
	var notified atomic.Int32
	w := newPullRequestWatcher(t.Context(), gh.ask, func(...string) { notified.Add(1) })

	w.watch([]serverapi.Session{{Id: id, PullRequests: []string{url}}})
	testwait.For(t, "the state to be kept", func() bool {
		return readSessionView(id).PullRequestStates[url] == serverapi.PullRequestOpen
	})
	// The state is written before the list is notified, so the count is read once the watcher is done.
	testwait.For(t, "the watcher to settle", func() bool { return idle(w) })
	if notified.Load() != 1 {
		t.Errorf("list notified %d times, want 1", notified.Load())
	}

	// A listing right after does not ask again; the state is not due for another look yet.
	open := map[string]string{url: serverapi.PullRequestOpen}
	w.watch([]serverapi.Session{{Id: id, PullRequests: []string{url}, PullRequestStates: open}})
	testwait.For(t, "the watcher to settle", func() bool { return idle(w) })
	if got := gh.count(url); got != 1 {
		t.Fatalf("gh asked %d times, want 1", got)
	}

	// A merged pull request never changes, so it is never asked about again.
	w.mu.Lock()
	w.asked = map[string]time.Time{}
	w.mu.Unlock()
	merged := map[string]string{url: serverapi.PullRequestMerged}
	w.watch([]serverapi.Session{{Id: id, PullRequests: []string{url}, PullRequestStates: merged}})
	testwait.For(t, "the watcher to settle", func() bool { return idle(w) })
	if got := gh.count(url); got != 1 {
		t.Fatalf("gh asked about a merged pull request: %d calls", got)
	}
}

func TestPullRequestWatcherSharesTheStateWithUnlistedSessions(t *testing.T) {
	setTestHome(t)
	const listed, unlisted = "20240101-000000-cd01", "20240101-000000-cd02"
	const url = "https://github.com/parallelworks/core/pull/23679"
	for _, id := range []string{listed, unlisted} {
		seedSession(t, id, "origin")
		(&Agent{sessionId: id}).recordPullRequest(url)
	}
	gh := &fakeGh{states: map[string]string{url: serverapi.PullRequestMerged}, asked: map[string]int{}}
	notified := make(chan []string, 1)
	w := newPullRequestWatcher(t.Context(), gh.ask, func(ids ...string) { notified <- ids })

	w.watch([]serverapi.Session{{Id: listed, PullRequests: []string{url}}})
	select {
	case got := <-notified:
		if !slices.Equal(got, []string{listed, unlisted}) {
			t.Fatalf("notified %v, want both sessions", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the list was never notified")
	}
	if got := readSessionView(unlisted).PullRequestStates[url]; got != serverapi.PullRequestMerged {
		t.Fatalf("unlisted session's state = %q, want merged", got)
	}
}

func TestPullRequestWatcherDoesNotRecreateARemovedView(t *testing.T) {
	setTestHome(t)
	const id = "20240101-000000-abcd"
	const url = "https://github.com/parallelworks/core/pull/3"
	seedSession(t, id, "origin")
	(&Agent{sessionId: id}).recordPullRequest(url)
	asking, release := make(chan struct{}), make(chan struct{})
	w := newPullRequestWatcher(t.Context(), func(context.Context, string) string {
		close(asking)
		<-release
		return serverapi.PullRequestOpen
	}, func(...string) {})

	w.watch([]serverapi.Session{{Id: id, PullRequests: []string{url}}})
	<-asking
	path, err := sessionViewPath(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	close(release)
	testwait.For(t, "the watcher to settle", func() bool { return idle(w) })
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an answer for a session whose view is gone wrote it back: %v", err)
	}
}

func TestServerListsThePullRequestStateGhReports(t *testing.T) {
	s, srv := newTestServer(t)
	const id = "20240101-000000-efef"
	const url = "https://github.com/parallelworks/core/pull/21218"
	seedSession(t, id, "origin")
	(&Agent{sessionId: id}).recordPullRequest(url)
	s.pullRequests.ask = (&fakeGh{states: map[string]string{url: serverapi.PullRequestClosed}, asked: map[string]int{}}).ask

	if row, _ := listedSession(t, srv.URL, id); row.PullRequestStates[url] != "" {
		t.Fatalf("state before gh answered = %q", row.PullRequestStates[url])
	}
	testwait.For(t, "the listing to show the state gh reported", func() bool {
		row, _ := listedSession(t, srv.URL, id)
		return row.PullRequestStates[url] == serverapi.PullRequestClosed
	})
	if detail := getJSON[serverapi.SessionDetail](t, srv.URL+"/v1/sessions/"+id); detail.PullRequestStates[url] != serverapi.PullRequestClosed {
		t.Errorf("detail state = %q, want closed", detail.PullRequestStates[url])
	}
}
