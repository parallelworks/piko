package piko

import (
	"context"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/parallelworks/piko/internal/prstatus"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	openPR   = "https://github.com/example/repo/pull/23444"
	mergedPR = "https://github.com/example/repo/pull/23459"
	closedPR = "https://github.com/parallelworks/foundation/pull/312"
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

func newPullRequestTestServer(t *testing.T, states map[string]string) (*appServer, *httptest.Server, *fakeGh) {
	t.Helper()
	setTestHome(t)
	gh := &fakeGh{states: states, asked: map[string]int{}}
	app := newAppServerWithPullRequestLookup(t.Context(), parallelworks.NewClient("http://localhost:0"), "test", gh.ask)
	return app, startTestServer(t, app), gh
}

func TestPullRequestWatcherKeepsTheStateGhReports(t *testing.T) {
	setTestHome(t)
	const id = "20240101-000000-cdcd"
	seedSession(t, id, "origin")
	(&Agent{sessionId: id}).recordPullRequest(openPR)
	synctest.Test(t, func(t *testing.T) {
		s := &appServer{}
		s.pullRequests = prstatus.New(t.Context(), func(context.Context, string) string {
			return serverapi.PullRequestOpen
		}, s.sharePullRequestStates)
		sub, unsubscribe := s.lists.subscribe(false, false)
		defer unsubscribe()

		s.pullRequests.Watch([]serverapi.Session{{Id: id, PullRequests: []string{openPR}}})
		synctest.Wait()
		assert.Equal(t, serverapi.PullRequestOpen, readSessionView(id).PullRequestStates[openPR])
		assert.Equal(t, []string{id}, sub.take())
	})
}

func TestPullRequestWatcherSharesTheStateWithUnlistedSessions(t *testing.T) {
	setTestHome(t)
	const listed, unlisted = "20240101-000000-cd01", "20240101-000000-cd02"
	for _, id := range []string{listed, unlisted} {
		seedSession(t, id, "origin")
		(&Agent{sessionId: id}).recordPullRequest(mergedPR)
	}
	synctest.Test(t, func(t *testing.T) {
		s := &appServer{}
		s.pullRequests = prstatus.New(t.Context(), func(context.Context, string) string {
			return serverapi.PullRequestMerged
		}, s.sharePullRequestStates)
		sub, unsubscribe := s.lists.subscribe(false, false)
		defer unsubscribe()

		s.pullRequests.Watch([]serverapi.Session{{Id: listed, PullRequests: []string{mergedPR}}})
		synctest.Wait()
		assert.Equal(t, []string{listed, unlisted}, sub.take())
		assert.Equal(t, serverapi.PullRequestMerged, readSessionView(unlisted).PullRequestStates[mergedPR])
	})
}

func TestPullRequestWatcherDoesNotRecreateARemovedView(t *testing.T) {
	setTestHome(t)
	const id = "20240101-000000-abcd"
	seedSession(t, id, "origin")
	(&Agent{sessionId: id}).recordPullRequest(openPR)
	path, err := sessionViewPath(id)
	require.NoError(t, err)
	synctest.Test(t, func(t *testing.T) {
		s := &appServer{}
		asking, release := make(chan struct{}), make(chan struct{})
		w := prstatus.New(t.Context(), func(context.Context, string) string {
			close(asking)
			<-release
			return serverapi.PullRequestOpen
		}, s.sharePullRequestStates)
		w.Watch([]serverapi.Session{{Id: id, PullRequests: []string{openPR}}})
		<-asking
		err := os.Remove(path)
		close(release)
		synctest.Wait()
		require.NoError(t, err)
		assert.NoFileExists(t, path, "an answer for a session whose view is gone must not write it back")
	})
}

func TestServerListsThePullRequestStateGhReports(t *testing.T) {
	const id = "20240101-000000-efef"
	const url = "https://github.com/example/repo/pull/21218"
	_, srv, _ := newPullRequestTestServer(t, map[string]string{url: serverapi.PullRequestClosed})
	seedSession(t, id, "origin")
	(&Agent{sessionId: id}).recordPullRequest(url)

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

func TestServerPullRequestStatuses(t *testing.T) {
	_, srv, _ := newPullRequestTestServer(t, map[string]string{openPR: serverapi.PullRequestOpen, mergedPR: serverapi.PullRequestMerged})
	const id = "20240101-000000-beef"
	seedSession(t, id, "origin")
	agent := &Agent{sessionId: id}
	for _, url := range []string{openPR, mergedPR, closedPR} {
		agent.recordPullRequest(url)
	}

	got := getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/"+id+"/pull-requests")
	assert.Equal(t, []serverapi.PullRequestStatus{
		{URL: openPR, State: serverapi.PullRequestOpen},
		{URL: mergedPR, State: serverapi.PullRequestMerged},
		{URL: closedPR},
	}, got.PullRequests)

	empty := getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/20240101-000000-aaaa/pull-requests")
	assert.Empty(t, empty.PullRequests)
}

// The session page polls this route; a finished pull request must not cost a gh call per poll, even right after a daemon restart.
func TestServerPullRequestStatusesDoNotKeepAskingAboutFinishedOnes(t *testing.T) {
	_, srv, gh := newPullRequestTestServer(t, map[string]string{mergedPR: serverapi.PullRequestMerged, closedPR: serverapi.PullRequestClosed})
	const id = "20240101-000000-f00d"
	seedSession(t, id, "origin")
	agent := &Agent{sessionId: id}
	for _, url := range []string{mergedPR, closedPR} {
		agent.recordPullRequest(url)
	}
	require.True(t, storePullRequestStates(id, []serverapi.PullRequestStatus{
		{URL: mergedPR, State: serverapi.PullRequestMerged},
		{URL: closedPR, State: serverapi.PullRequestClosed},
	}))

	for range 5 {
		got := getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/"+id+"/pull-requests")
		assert.Equal(t, []serverapi.PullRequestStatus{
			{URL: mergedPR, State: serverapi.PullRequestMerged},
			{URL: closedPR, State: serverapi.PullRequestClosed},
		}, got.PullRequests)
	}
	assert.Zero(t, gh.count(mergedPR), "a stored merged state needs no gh")
	assert.Equal(t, 1, gh.count(closedPR), "a closed one is asked once, then not again within the hour")
}

// The session page reads states through this route and the sidebar through the listing; one must not lag the other.
func TestServerPullRequestStatusesKeepTheListingInStep(t *testing.T) {
	// gh now says the second one merged; it answers nothing for the first, which keeps its state.
	app, srv, _ := newPullRequestTestServer(t, map[string]string{mergedPR: serverapi.PullRequestMerged})
	const id = "20240101-000000-cafe"
	seedSession(t, id, "origin")
	agent := &Agent{sessionId: id}
	for _, url := range []string{openPR, mergedPR} {
		agent.recordPullRequest(url)
	}
	require.True(t, storePullRequestStates(id, []serverapi.PullRequestStatus{
		{URL: openPR, State: serverapi.PullRequestOpen},
		{URL: mergedPR, State: serverapi.PullRequestOpen},
	}))
	sub, unsubscribe := app.lists.subscribe(false, false)
	t.Cleanup(unsubscribe)

	getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/"+id+"/pull-requests")
	row, ok := listedSession(t, srv.URL, id)
	require.True(t, ok)
	assert.Equal(t, map[string]string{
		openPR:   serverapi.PullRequestOpen,
		mergedPR: serverapi.PullRequestMerged,
	}, row.PullRequestStates)
	assert.Contains(t, sub.take(), id, "open lists hear the change")

	getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/"+id+"/pull-requests")
	assert.Empty(t, sub.take(), "an unchanged state notifies nobody")
}

// Two sessions can link one pull request; reading it through either must not leave the other listing an older state.
func TestServerPullRequestStatusesReachEverySessionLinkingThem(t *testing.T) {
	app, srv, gh := newPullRequestTestServer(t, map[string]string{mergedPR: serverapi.PullRequestMerged})
	const viewed, other, unrelated = "20240101-000000-ab01", "20240101-000000-ab02", "20240101-000000-ab03"
	for _, id := range []string{viewed, other, unrelated} {
		seedSession(t, id, "origin")
	}
	(&Agent{sessionId: viewed}).recordPullRequest(mergedPR)
	(&Agent{sessionId: other}).recordPullRequest(mergedPR)
	(&Agent{sessionId: other}).recordPullRequest(openPR)
	(&Agent{sessionId: unrelated}).recordPullRequest(closedPR)
	require.True(t, storePullRequestStates(other, []serverapi.PullRequestStatus{
		{URL: mergedPR, State: serverapi.PullRequestOpen},
		{URL: openPR, State: serverapi.PullRequestOpen},
	}))
	sub, unsubscribe := app.lists.subscribe(false, false)
	t.Cleanup(unsubscribe)

	getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/"+viewed+"/pull-requests")
	assert.Zero(t, gh.count(openPR), "the detail request only looks up its own links")
	assert.Zero(t, gh.count(closedPR), "the detail request only looks up its own links")
	row, ok := listedSession(t, srv.URL, other)
	require.True(t, ok)
	assert.Equal(t, map[string]string{
		mergedPR: serverapi.PullRequestMerged,
		openPR:   serverapi.PullRequestOpen,
	}, row.PullRequestStates, "only the pull request that was read changes")
	assert.Equal(t, []string{viewed, other}, sub.take())
	assert.Empty(t, readSessionView(unrelated).PullRequestStates)
}
