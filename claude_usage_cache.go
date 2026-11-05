package code

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// claudeUsageFresh spaces out the `claude -p` process a usage read costs per account; limits move over hours, not seconds.
const claudeUsageFresh = time.Minute

type claudeUsageEntry struct {
	account   serverapi.ClaudeAccount
	fetchedAt time.Time
	fetching  chan struct{}
}

type claudeUsageCache struct {
	ctx     context.Context
	fetch   func(context.Context, string) serverapi.ClaudeAccount
	now     func() time.Time
	slots   chan struct{}
	mu      sync.Mutex
	entries map[string]*claudeUsageEntry
}

func newClaudeUsageCache(ctx context.Context, fetch func(context.Context, string) serverapi.ClaudeAccount) *claudeUsageCache {
	return &claudeUsageCache{ctx: ctx, fetch: fetch, now: time.Now, slots: make(chan struct{}, 2), entries: map[string]*claudeUsageEntry{}}
}

func (c *claudeUsageCache) forget(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, claudecode.AccountName(name))
}

// accounts answers from the cache and refreshes stale entries in the background; wait holds the answer for every read in flight.
func (c *claudeUsageCache) accounts(ctx context.Context, names []string, wait, force bool) []serverapi.ClaudeAccount {
	c.mu.Lock()
	for name := range c.entries {
		if !slices.Contains(names, name) {
			delete(c.entries, name)
		}
	}
	entries := make([]*claudeUsageEntry, len(names))
	var pending []chan struct{}
	for i, name := range names {
		e := c.entries[name]
		// An error is no answer to keep showing once asked again, as after a sign-in.
		if e == nil || force && e.account.Error != "" && e.fetching == nil {
			e = &claudeUsageEntry{account: serverapi.ClaudeAccount{Name: name}}
			c.entries[name] = e
		}
		stale := force || !c.fresh(e, wait)
		if stale && e.fetching == nil {
			c.start(name, e)
		}
		if wait && e.fetching != nil {
			pending = append(pending, e.fetching)
		}
		entries[i] = e
	}
	c.mu.Unlock()
	for _, done := range pending {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]serverapi.ClaudeAccount, len(entries))
	for i, e := range entries {
		out[i] = e.account
		if !e.fetchedAt.IsZero() {
			out[i].FetchedAt = new(e.fetchedAt)
		}
		out[i].Refreshing = e.fetching != nil
	}
	return out
}

// fresh keeps an error only for cached reads: the panel polls while a row refreshes, so retrying one on every read never settles.
func (c *claudeUsageCache) fresh(e *claudeUsageEntry, wait bool) bool {
	return !e.fetchedAt.IsZero() && (e.account.Error == "" || !wait) && c.now().Sub(e.fetchedAt) < claudeUsageFresh
}

// start reads with the daemon's context, so a closed panel still leaves the answer for the next one.
func (c *claudeUsageCache) start(name string, e *claudeUsageEntry) {
	e.fetching = make(chan struct{})
	go func() {
		var account serverapi.ClaudeAccount
		select {
		case c.slots <- struct{}{}:
			account = c.fetch(c.ctx, name)
			<-c.slots
		case <-c.ctx.Done():
			account = serverapi.ClaudeAccount{Name: name, Error: c.ctx.Err().Error()}
		}
		c.mu.Lock()
		e.account, e.fetchedAt = account, c.now()
		done := e.fetching
		e.fetching = nil
		c.mu.Unlock()
		close(done)
	}()
}
