package prstatus

import (
	"context"
	"sync"
	"time"

	"github.com/parallelworks/piko/serverapi"
	"golang.org/x/sync/singleflight"
)

// statusTTL keeps a page left open from running gh or glab on every poll.
const statusTTL = time.Minute

// recheck is how long a state stands before a listing asks again; ok is false for one that never changes.
func recheck(state string) (after time.Duration, ok bool) {
	switch state {
	case serverapi.PullRequestMerged:
		return 0, false
	case serverapi.PullRequestClosed:
		return time.Hour, true
	}
	return 10 * time.Minute, true
}

type entry struct {
	state   string
	checked time.Time
}

// fresh reports whether the state still stands without asking again; a merged or closed one stands as long as a listing trusts it.
func (e entry) fresh() bool {
	if e.state == serverapi.PullRequestMerged || e.state == serverapi.PullRequestClosed {
		after, ok := recheck(e.state)
		return !ok || time.Since(e.checked) < after
	}
	return time.Since(e.checked) < statusTTL
}

type cache struct {
	lookup func(ctx context.Context, url string) string
	group  singleflight.Group
	mu     sync.Mutex
	known  map[string]entry
}

func newCache(lookup func(ctx context.Context, url string) string) *cache {
	return &cache{lookup: lookup, known: map[string]entry{}}
}

func (c *cache) state(ctx context.Context, url string) string {
	c.mu.Lock()
	prev, ok := c.known[url]
	c.mu.Unlock()
	if ok && prev.fresh() {
		return prev.state
	}
	state, _, _ := c.group.Do(url, func() (any, error) {
		state := c.lookup(ctx, url)
		if state == "" {
			state = prev.state
		}
		c.mu.Lock()
		c.known[url] = entry{state: state, checked: time.Now()}
		c.mu.Unlock()
		return state, nil
	})
	return state.(string)
}

// remember takes the merged states a session already stored, so a restarted daemon does not ask about them again.
func (c *cache) remember(states map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for url, state := range states {
		if _, ok := c.known[url]; !ok && state == serverapi.PullRequestMerged {
			c.known[url] = entry{state: state, checked: time.Now()}
		}
	}
}

func (c *cache) statuses(ctx context.Context, urls []string) []serverapi.PullRequestStatus {
	out := make([]serverapi.PullRequestStatus, len(urls))
	var wg sync.WaitGroup
	for i, url := range urls {
		out[i].URL = url
		wg.Go(func() { out[i].State = c.state(ctx, url) })
	}
	wg.Wait()
	return out
}
