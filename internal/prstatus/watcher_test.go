package prstatus

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/assert"
)

func TestWatchQueuesEachDueURLOnceAndLooksUpOneAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var asked []string
		var published []serverapi.PullRequestStatus
		w := New(t.Context(), func(_ context.Context, url string) string {
			asked = append(asked, url)
			<-release
			return serverapi.PullRequestOpen
		}, func(statuses []serverapi.PullRequestStatus) {
			published = append(published, statuses...)
		})
		rows := []serverapi.Session{
			{PullRequests: []string{openPR, "not a PR", openMR}},
			{PullRequests: []string{openPR, mergedPR}, PullRequestStates: map[string]string{mergedPR: serverapi.PullRequestMerged}},
		}
		w.Watch(rows)
		synctest.Wait()
		w.Watch(rows)
		synctest.Wait()
		assert.Equal(t, []string{openPR}, asked)
		assert.Empty(t, published)
		close(release)
		synctest.Wait()
		assert.Equal(t, []string{openPR, openMR}, asked)
		assert.Equal(t, []serverapi.PullRequestStatus{
			{URL: openPR, State: serverapi.PullRequestOpen},
			{URL: openMR, State: serverapi.PullRequestOpen},
		}, published)

		w.Statuses(t.Context(), []string{openPR}, nil)
		assert.Equal(t, []string{openPR, openMR}, asked, "the session page shares the listing's cache")
	})
}

func TestWatchRechecksOpenAndClosedButNotMerged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		states := map[string]string{openPR: serverapi.PullRequestOpen, closedPR: serverapi.PullRequestClosed, mergedPR: serverapi.PullRequestMerged}
		var asked []string
		w := New(t.Context(), func(_ context.Context, url string) string {
			asked = append(asked, url)
			return states[url]
		}, func([]serverapi.PullRequestStatus) {})
		check := func(after time.Duration, want ...string) {
			t.Helper()
			<-time.After(after)
			w.Watch([]serverapi.Session{{PullRequests: []string{openPR, closedPR, mergedPR}, PullRequestStates: states}})
			synctest.Wait()
			assert.Equal(t, want, asked)
			asked = nil
		}
		check(0, openPR, closedPR)
		check(9 * time.Minute)
		check(time.Minute, openPR)
		check(49*time.Minute, openPR)
		check(time.Minute, closedPR)
	})
}
