package code

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// lookupPullRequestState reads a pull request's state; tests swap it so listing a session never runs gh or glab.
var lookupPullRequestState = cliPullRequestState

// pullRequestRecheck is how long a state stands before a listing asks again; ok is false for one that never changes.
func pullRequestRecheck(state string) (after time.Duration, ok bool) {
	switch state {
	case serverapi.PullRequestMerged:
		return 0, false
	case serverapi.PullRequestClosed:
		return time.Hour, true
	}
	return 10 * time.Minute, true
}

// pullRequestWatcher keeps the state of the pull requests listed sessions link current, one lookup at a time and only while someone lists them.
type pullRequestWatcher struct {
	ctx    context.Context
	ask    func(ctx context.Context, url string) string
	notify func(ids ...string)

	mu      sync.Mutex
	asked   map[string]time.Time
	queued  map[string]bool
	queue   []string
	running bool
}

func newPullRequestWatcher(ctx context.Context, ask func(ctx context.Context, url string) string, notify func(ids ...string)) *pullRequestWatcher {
	return &pullRequestWatcher{ctx: ctx, ask: ask, notify: notify, asked: map[string]time.Time{}, queued: map[string]bool{}}
}

// watch queues a lookup for each pull request of each row whose state is due one; it never blocks the listing.
func (w *pullRequestWatcher) watch(rows []serverapi.Session) {
	if w == nil {
		return
	}
	now := time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, row := range rows {
		for _, url := range row.PullRequests {
			if _, ok := serverapi.ParsePullRequestURL(url); !ok || !w.due(url, row.PullRequestStates[url], now) {
				continue
			}
			if !w.queued[url] {
				w.queued[url] = true
				w.queue = append(w.queue, url)
			}
		}
	}
	if len(w.queue) > 0 && !w.running {
		w.running = true
		go w.run()
	}
}

func (w *pullRequestWatcher) due(url, state string, now time.Time) bool {
	after, ok := pullRequestRecheck(state)
	if !ok {
		return false
	}
	asked, seen := w.asked[url]
	return !seen || now.Sub(asked) >= after
}

func (w *pullRequestWatcher) run() {
	for {
		w.mu.Lock()
		if len(w.queue) == 0 {
			w.running = false
			w.mu.Unlock()
			return
		}
		url := w.queue[0]
		w.queue = w.queue[1:]
		delete(w.queued, url)
		// Stamped before the call, so listings while it runs do not queue it again.
		w.asked[url] = time.Now()
		w.mu.Unlock()
		w.refresh(url)
	}
}

func (w *pullRequestWatcher) refresh(url string) {
	if changed := sharePullRequestStates([]serverapi.PullRequestStatus{{URL: url, State: w.ask(w.ctx, url)}}); len(changed) > 0 {
		w.notify(changed...)
	}
}

// sharePullRequestStates stores each known state on every session that links the pull request, not just the one it was asked for, so every place it shows agrees; it reports the sessions it changed.
func sharePullRequestStates(statuses []serverapi.PullRequestStatus) []string {
	known := slices.DeleteFunc(slices.Clone(statuses), func(s serverapi.PullRequestStatus) bool { return s.State == "" })
	if len(known) == 0 {
		return nil
	}
	dir, entries, err := readSessionDir()
	if err != nil {
		return nil
	}
	var changed []string
	for id, v := range viewsIn(dir, entries) {
		links := slices.ContainsFunc(known, func(s serverapi.PullRequestStatus) bool {
			return slices.Contains(v.PullRequests, s.URL)
		})
		if links && storePullRequestStates(id, known) {
			changed = append(changed, id)
		}
	}
	slices.Sort(changed)
	return changed
}

// storePullRequestStates keeps each known state of a pull request the session still links, reporting whether any changed.
func storePullRequestStates(id string, statuses []serverapi.PullRequestStatus) bool {
	changed, err := updateSessionView(id, func(v *SessionView) {
		for _, status := range statuses {
			if status.State == "" || !slices.Contains(v.PullRequests, status.URL) {
				continue
			}
			if v.PullRequestStates == nil {
				v.PullRequestStates = map[string]string{}
			}
			v.PullRequestStates[status.URL] = status.State
		}
	})
	return err == nil && changed
}
