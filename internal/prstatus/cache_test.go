package prstatus

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/assert"
)

const (
	mergedPR = "https://github.com/example/repo/pull/23459"
	closedPR = "https://github.com/parallelworks/foundation/pull/312"
)

func TestCache(t *testing.T) {
	var calls atomic.Int32
	state := serverapi.PullRequestOpen
	c := newCache(func(context.Context, string) string {
		calls.Add(1)
		return state
	})
	closedTTL, _ := recheck(serverapi.PullRequestClosed)
	age := func(by time.Duration) {
		c.mu.Lock()
		defer c.mu.Unlock()
		e := c.known[openPR]
		e.checked = time.Now().Add(-by)
		c.known[openPR] = e
	}

	assert.Equal(t, serverapi.PullRequestOpen, c.state(t.Context(), openPR))
	assert.Equal(t, serverapi.PullRequestOpen, c.state(t.Context(), openPR))
	assert.EqualValues(t, 1, calls.Load(), "a fresh answer should not run gh again")

	state = serverapi.PullRequestClosed
	age(2 * statusTTL)
	assert.Equal(t, serverapi.PullRequestClosed, c.state(t.Context(), openPR))
	assert.EqualValues(t, 2, calls.Load())

	age(2 * statusTTL)
	assert.Equal(t, serverapi.PullRequestClosed, c.state(t.Context(), openPR))
	assert.EqualValues(t, 2, calls.Load(), "a closed state stands longer than an open one")

	state = ""
	age(2 * closedTTL)
	assert.Equal(t, serverapi.PullRequestClosed, c.state(t.Context(), openPR), "a failed read should keep the last answer")
	assert.EqualValues(t, 3, calls.Load())
	assert.Equal(t, serverapi.PullRequestClosed, c.state(t.Context(), openPR))
	assert.EqualValues(t, 3, calls.Load(), "a failed read should wait out the TTL too")

	state = serverapi.PullRequestMerged
	age(2 * closedTTL)
	assert.Equal(t, serverapi.PullRequestMerged, c.state(t.Context(), openPR))
	assert.EqualValues(t, 4, calls.Load())

	state = serverapi.PullRequestOpen
	age(24 * time.Hour)
	assert.Equal(t, serverapi.PullRequestMerged, c.state(t.Context(), openPR), "merged is final")
	assert.EqualValues(t, 4, calls.Load())
}

func TestCacheRemembersStoredMergedStates(t *testing.T) {
	var calls atomic.Int32
	c := newCache(func(context.Context, string) string {
		calls.Add(1)
		return serverapi.PullRequestOpen
	})
	c.remember(map[string]string{mergedPR: serverapi.PullRequestMerged, closedPR: serverapi.PullRequestClosed})

	assert.Equal(t, serverapi.PullRequestMerged, c.state(t.Context(), mergedPR))
	assert.EqualValues(t, 0, calls.Load(), "a stored merged state needs no gh")
	c.state(t.Context(), closedPR)
	assert.EqualValues(t, 1, calls.Load(), "a stored closed state may have reopened, so it is asked once")
}

func TestCacheOverlappingRequestsShareLookupAndKeepURLOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		c := newCache(func(_ context.Context, url string) string {
			if url == openPR {
				calls.Add(1)
				<-release
				return serverapi.PullRequestOpen
			}
			return serverapi.PullRequestClosed
		})

		var first, second []serverapi.PullRequestStatus
		go func() { first = c.statuses(t.Context(), []string{openPR, closedPR}) }()
		synctest.Wait()
		go func() { second = c.statuses(t.Context(), []string{closedPR, openPR}) }()
		synctest.Wait()
		close(release)
		synctest.Wait()

		assert.EqualValues(t, 1, calls.Load(), "both requests should share the in-flight lookup")
		open := serverapi.PullRequestStatus{URL: openPR, State: serverapi.PullRequestOpen}
		closed := serverapi.PullRequestStatus{URL: closedPR, State: serverapi.PullRequestClosed}
		assert.Equal(t, []serverapi.PullRequestStatus{open, closed}, first)
		assert.Equal(t, []serverapi.PullRequestStatus{closed, open}, second)
	})
}
