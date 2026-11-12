package code

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	openPR   = "https://github.com/parallelworks/core/pull/23444"
	mergedPR = "https://github.com/parallelworks/core/pull/23459"
	closedPR = "https://github.com/parallelworks/foundation/pull/312"
)

// stubGh puts a gh on PATH that runs script and records its arguments.
func stubGh(t *testing.T, script string) (argsPath string) {
	t.Helper()
	dir := t.TempDir()
	argsPath = filepath.Join(dir, "args")
	body := "#!/bin/sh\necho \"$@\" >> " + argsPath + "\n" + script + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte(body), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsPath
}

func TestGhPullRequestState(t *testing.T) {
	for _, tt := range []struct {
		name   string
		script string
		want   string
	}{
		{"open", `echo '{"state":"OPEN","isDraft":false}'`, serverapi.PullRequestOpen},
		{"draft", `echo '{"state":"OPEN","isDraft":true}'`, serverapi.PullRequestDraft},
		{"merged draft", `echo '{"state":"MERGED","isDraft":true}'`, serverapi.PullRequestMerged},
		{"closed draft", `echo '{"state":"CLOSED","isDraft":true}'`, serverapi.PullRequestClosed},
		{"gh fails", "echo 'not logged in' >&2; exit 1", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := stubGh(t, tt.script)
			assert.Equal(t, tt.want, ghPullRequestState(t.Context(), openPR))
			got, err := os.ReadFile(args)
			require.NoError(t, err)
			assert.Equal(t, "pr view "+openPR+" --json state,isDraft\n", string(got))
		})
	}
}

func TestGhPullRequestStateRunsOnlyForAPlainPullRequestURL(t *testing.T) {
	args := stubGh(t, `echo '{"state":"OPEN"}'`)
	for _, url := range []string{
		"",
		"--repo=attacker/repo",
		"https://github.com/parallelworks/core",
		"https://example.com/parallelworks/core/pull/1",
		openPR + "/files",
		"x " + openPR,
	} {
		assert.Empty(t, ghPullRequestState(t.Context(), url), url)
	}
	assert.NoFileExists(t, args)
}

func TestGhPullRequestStateWithoutGhIsUnknown(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	assert.Empty(t, ghPullRequestState(t.Context(), openPR))
}

func TestPullRequestStatusCache(t *testing.T) {
	var calls atomic.Int32
	state := serverapi.PullRequestOpen
	cache := newPullRequestStatusCache(func(context.Context, string) string {
		calls.Add(1)
		return state
	})
	closedTTL, _ := pullRequestRecheck(serverapi.PullRequestClosed)
	age := func(by time.Duration) {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		entry := cache.known[openPR]
		entry.checked = time.Now().Add(-by)
		cache.known[openPR] = entry
	}

	assert.Equal(t, serverapi.PullRequestOpen, cache.state(t.Context(), openPR))
	assert.Equal(t, serverapi.PullRequestOpen, cache.state(t.Context(), openPR))
	assert.EqualValues(t, 1, calls.Load(), "a fresh answer should not run gh again")

	state = serverapi.PullRequestClosed
	age(2 * pullRequestStatusTTL)
	assert.Equal(t, serverapi.PullRequestClosed, cache.state(t.Context(), openPR))
	assert.EqualValues(t, 2, calls.Load())

	age(2 * pullRequestStatusTTL)
	assert.Equal(t, serverapi.PullRequestClosed, cache.state(t.Context(), openPR))
	assert.EqualValues(t, 2, calls.Load(), "a closed state stands longer than an open one")

	state = ""
	age(2 * closedTTL)
	assert.Equal(t, serverapi.PullRequestClosed, cache.state(t.Context(), openPR), "a failed read should keep the last answer")
	assert.EqualValues(t, 3, calls.Load())
	assert.Equal(t, serverapi.PullRequestClosed, cache.state(t.Context(), openPR))
	assert.EqualValues(t, 3, calls.Load(), "a failed read should wait out the TTL too")

	state = serverapi.PullRequestMerged
	age(2 * closedTTL)
	assert.Equal(t, serverapi.PullRequestMerged, cache.state(t.Context(), openPR))
	assert.EqualValues(t, 4, calls.Load())

	state = serverapi.PullRequestOpen
	age(24 * time.Hour)
	assert.Equal(t, serverapi.PullRequestMerged, cache.state(t.Context(), openPR), "merged is final")
	assert.EqualValues(t, 4, calls.Load())
}

func TestPullRequestStatusCacheRemembersStoredMergedStates(t *testing.T) {
	var calls atomic.Int32
	cache := newPullRequestStatusCache(func(context.Context, string) string {
		calls.Add(1)
		return serverapi.PullRequestOpen
	})
	cache.remember(map[string]string{mergedPR: serverapi.PullRequestMerged, closedPR: serverapi.PullRequestClosed})

	assert.Equal(t, serverapi.PullRequestMerged, cache.state(t.Context(), mergedPR))
	assert.EqualValues(t, 0, calls.Load(), "a stored merged state needs no gh")
	cache.state(t.Context(), closedPR)
	assert.EqualValues(t, 1, calls.Load(), "a stored closed state may have reopened, so it is asked once")
}

func TestServerPullRequestStatuses(t *testing.T) {
	app, srv := newTestServer(t)
	const id = "20240101-000000-beef"
	seedSession(t, id, "origin")
	agent := &Agent{sessionId: id}
	for _, url := range []string{openPR, mergedPR, closedPR} {
		agent.recordPullRequest(url)
	}
	states := map[string]string{openPR: serverapi.PullRequestOpen, mergedPR: serverapi.PullRequestMerged}
	app.pullRequestStatus = newPullRequestStatusCache(func(_ context.Context, url string) string { return states[url] })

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
	app, srv := newTestServer(t)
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
	gh := &fakeGh{states: map[string]string{mergedPR: serverapi.PullRequestMerged, closedPR: serverapi.PullRequestClosed}, asked: map[string]int{}}
	app.pullRequestStatus = newPullRequestStatusCache(gh.ask)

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
	app, srv := newTestServer(t)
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
	// gh now says the second one merged; it answers nothing for the first, which keeps its state.
	app.pullRequestStatus = newPullRequestStatusCache(func(_ context.Context, url string) string {
		if url == mergedPR {
			return serverapi.PullRequestMerged
		}
		return ""
	})
	sub, unsubscribe := app.lists.subscribe(false)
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
	app, srv := newTestServer(t)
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
	app.pullRequestStatus = newPullRequestStatusCache(func(context.Context, string) string { return serverapi.PullRequestMerged })
	sub, unsubscribe := app.lists.subscribe(false)
	t.Cleanup(unsubscribe)

	getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/"+viewed+"/pull-requests")
	row, ok := listedSession(t, srv.URL, other)
	require.True(t, ok)
	assert.Equal(t, map[string]string{
		mergedPR: serverapi.PullRequestMerged,
		openPR:   serverapi.PullRequestOpen,
	}, row.PullRequestStates, "only the pull request that was read changes")
	assert.Equal(t, []string{viewed, other}, sub.take())
	assert.Empty(t, readSessionView(unrelated).PullRequestStates)
}
