// Package accountusage caches what another program's CLI reports about its accounts' usage, for the daemon.
package accountusage

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/piko/internal/cliaccount"
)

// FreshFor spaces out the process a usage read costs per account; limits move over hours, not seconds.
const FreshFor = time.Minute

// MaxReads bounds the processes a cold read starts at once; most account lists still load in one round.
const MaxReads = 8

// Source reads one CLI's accounts and says what its answers, of type R, mean.
type Source[R any] struct {
	// Fetch reads an account's usage.
	Fetch func(ctx context.Context, name string) R
	// Pending is an account's row before its first answer, and Failed its row when the daemon stops first.
	Pending func(name string) R
	Failed  func(name string, err error) R
	Err     func(R) error
	// SignIn reports whether err says the account isn't signed in as its CLI needs, which a sign-in made since the read began would change.
	SignIn func(err error) bool
	// Keep is the row last with what next adds to it, when next is no answer to replace last's limits with. Nil replaces every answer.
	Keep func(last, next R) (R, bool)
	// PassReset is the row at now, with the limits whose window has reset shown as unused, and the latest reset it passed.
	PassReset func(row R, now time.Time) (R, time.Time)
}

// Row is an account's last answer, when its limits were read and whether a newer read is under way.
type Row[R any] struct {
	Read       R
	FetchedAt  time.Time
	Refreshing bool
}

// entry dates its limits with fetchedAt and its last answer with checkedAt, which differ once Keep holds on to the last limits.
type entry[R any] struct {
	read      R
	fetchedAt time.Time
	checkedAt time.Time
	fetching  chan struct{}
	// answered is the read that gave the last answer, by the channel fetching held while it ran.
	answered chan struct{}
	// refreshed marks a running read that a refresh joined without waiting for it, and superseded a signed-out answer that such a refresh has a further read follow.
	refreshed, superseded bool
}

type Cache[R any] struct {
	ctx     context.Context
	source  Source[R]
	now     func() time.Time
	slots   chan struct{}
	mu      sync.Mutex
	entries map[string]*entry[R]
}

// New uses the daemon's context for fetches.
func New[R any](ctx context.Context, source Source[R], now func() time.Time) *Cache[R] {
	return &Cache[R]{ctx: ctx, source: source, now: now, slots: make(chan struct{}, MaxReads), entries: map[string]*entry[R]{}}
}

// Forget drops the account's row, whichever spelling of its name each was read under.
func (c *Cache[R]) Forget(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.entries, func(account string, _ *entry[R]) bool { return cliaccount.Key(account) == cliaccount.Key(name) })
}

// Accounts drops entries not in names and refreshes stale entries in the background; wait holds the answer for every read in flight.
func (c *Cache[R]) Accounts(ctx context.Context, names []string, wait, force bool) []Row[R] {
	c.mu.Lock()
	for name := range c.entries {
		if !slices.Contains(names, name) {
			delete(c.entries, name)
		}
	}
	c.mu.Unlock()
	return c.read(ctx, names, func(*entry[R]) bool { return wait }, force)
}

// Usage returns one account's usage and refreshes a stale answer in the background; a first read, an error or force waits.
func (c *Cache[R]) Usage(ctx context.Context, name string, force bool) Row[R] {
	return c.read(ctx, []string{name}, func(e *entry[R]) bool {
		return force || e.checkedAt.IsZero() || c.source.Err(e.read) != nil
	}, force)[0]
}

func (c *Cache[R]) read(ctx context.Context, names []string, waitFor func(*entry[R]) bool, force bool) []Row[R] {
	c.mu.Lock()
	entries := make([]*entry[R], len(names))
	joined, waits := make([]chan struct{}, len(names)), make([]bool, len(names))
	var pending []chan struct{}
	for i, name := range names {
		e := c.entries[name]
		// An error is no answer to keep showing once asked again, as after a sign-in.
		if e == nil || force && c.source.Err(e.read) != nil && e.fetching == nil {
			e = c.add(name)
		}
		var reset time.Time
		e.read, reset = c.source.PassReset(e.read, c.now())
		wait := waitFor(e)
		// Once a check has followed the reset, the CLI's answer stands; asking again would loop on a stale reset time.
		stale := force || e.checkedAt.Before(reset) || !c.fresh(e, wait)
		if wait {
			joined[i] = e.fetching
		} else if force && e.fetching != nil {
			e.refreshed = true
		}
		if stale && e.fetching == nil {
			c.start(name, e)
		}
		if wait && e.fetching != nil {
			pending = append(pending, e.fetching)
		}
		entries[i], waits[i] = e, wait
	}
	c.mu.Unlock()
	await(ctx, pending)
	await(ctx, c.readAgain(ctx, names, entries, joined))
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Row[R], len(entries))
	for i, e := range entries {
		e.read, _ = c.source.PassReset(e.read, c.now())
		out[i] = Row[R]{Read: e.read, FetchedAt: e.fetchedAt, Refreshing: e.fetching != nil}
		if e.superseded && !waits[i] {
			out[i] = Row[R]{Read: c.source.Pending(names[i]), Refreshing: true}
		}
	}
	return out
}

func await(ctx context.Context, reads []chan struct{}) {
	for _, done := range reads {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
}

// readAgain answers the accounts whose joined read found them signed out from a read begun after the request, as they may have signed in between the two. Requests that joined together share it, and other failures stand, since a sign-in doesn't explain them.
func (c *Cache[R]) readAgain(ctx context.Context, names []string, entries []*entry[R], joined []chan struct{}) []chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	var pending []chan struct{}
	for i, name := range names {
		e, read := entries[i], joined[i]
		if ctx.Err() != nil || read == nil || e.answered != read || !c.source.SignIn(c.source.Err(e.read)) {
			continue
		}
		// Forget or a refresh may have replaced the entry since, so any read of the new one began after this request.
		if e = c.entries[name]; e == nil {
			e = c.add(name)
		}
		entries[i] = e
		if e.fetching == nil && (e.answered == nil || e.answered == read) {
			c.start(name, e)
		}
		if e.fetching != nil {
			pending = append(pending, e.fetching)
		}
	}
	return pending
}

func (c *Cache[R]) add(name string) *entry[R] {
	e := &entry[R]{read: c.source.Pending(name)}
	c.entries[name] = e
	return e
}

// fresh keeps an error only for cached reads: the panel polls while a row refreshes, so retrying one on every read never settles.
func (c *Cache[R]) fresh(e *entry[R], wait bool) bool {
	return !e.checkedAt.IsZero() && (c.source.Err(e.read) == nil || !wait) && c.now().Sub(e.checkedAt) < FreshFor
}

// start reads with the daemon's context, so a closed panel still leaves the answer for the next one.
func (c *Cache[R]) start(name string, e *entry[R]) {
	e.fetching = make(chan struct{})
	go func() {
		var read R
		select {
		case c.slots <- struct{}{}:
			read = c.source.Fetch(c.ctx, name)
			<-c.slots
		case <-c.ctx.Done():
			read = c.source.Failed(name, c.ctx.Err())
		}
		c.mu.Lock()
		now := c.now()
		kept := false
		if c.source.Keep != nil && !e.checkedAt.IsZero() {
			var row R
			if row, kept = c.source.Keep(e.read, read); kept {
				e.read = row
			}
		}
		if !kept {
			e.read, e.fetchedAt = read, now
		}
		e.checkedAt = now
		done := e.fetching
		e.answered, e.fetching = done, nil
		// The account may have signed in after this read began and before the refresh.
		e.superseded = e.refreshed && c.source.SignIn(c.source.Err(read)) && c.entries[name] == e
		e.refreshed = false
		if e.superseded {
			c.start(name, e)
		}
		c.mu.Unlock()
		close(done)
	}()
}
