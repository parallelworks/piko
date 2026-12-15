// Package prstatus looks up and caches GitHub pull request and GitLab merge request states.
package prstatus

import (
	"context"
	"sync"
	"time"

	"github.com/parallelworks/piko/serverapi"
)

// Watcher shares a cache between on-demand reads and background refreshes from session listings.
type Watcher struct {
	ctx     context.Context
	cache   *cache
	publish func([]serverapi.PullRequestStatus)

	mu      sync.Mutex
	asked   map[string]time.Time
	queued  map[string]bool
	queue   []string
	running bool
}

// New uses ctx for background lookups. Both reads and refreshes call publish, possibly concurrently.
func New(ctx context.Context, lookup func(context.Context, string) string, publish func([]serverapi.PullRequestStatus)) *Watcher {
	return &Watcher{
		ctx:     ctx,
		cache:   newCache(lookup),
		publish: publish,
		asked:   map[string]time.Time{},
		queued:  map[string]bool{},
	}
}

// Statuses returns states in URL order, reusing any final answers the session already stored.
func (w *Watcher) Statuses(ctx context.Context, urls []string, stored map[string]string) []serverapi.PullRequestStatus {
	w.cache.remember(stored)
	statuses := w.cache.statuses(ctx, urls)
	w.publish(statuses)
	return statuses
}

// Watch queues due lookups one at a time without blocking the listing on the forge.
func (w *Watcher) Watch(rows []serverapi.Session) {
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

func (w *Watcher) due(url, state string, now time.Time) bool {
	after, ok := recheck(state)
	if !ok {
		return false
	}
	asked, seen := w.asked[url]
	return !seen || now.Sub(asked) >= after
}

func (w *Watcher) run() {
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
		w.publish([]serverapi.PullRequestStatus{{URL: url, State: w.cache.state(w.ctx, url)}})
	}
}
