// Package claudeusage caches Claude Code subscription usage for the daemon.
package claudeusage

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
)

// FreshFor spaces out the `claude -p` process a usage read costs per account; limits move over hours, not seconds.
const FreshFor = time.Minute

// maxReads bounds the `claude` processes, about 200 MB each, that a cold read starts at once; most account lists still load in one round.
const maxReads = 8

// Read holds the account row, the full answer for /usage, whether Claude returned no limits, and any fetch error.
type Read struct {
	Account  serverapi.ClaudeAccount
	Info     *claudecode.UsageInfo
	NoLimits bool
	Err      error
}

// entry dates its limits with fetchedAt and its last answer with checkedAt, which differ once an answer with no limits keeps the last ones.
type entry struct {
	Read
	fetchedAt time.Time
	checkedAt time.Time
	fetching  chan struct{}
}

type Cache struct {
	ctx     context.Context
	fetch   func(context.Context, string) Read
	format  func(*claudecode.UsageInfo) (string, error)
	now     func() time.Time
	slots   chan struct{}
	mu      sync.Mutex
	entries map[string]*entry
}

// New uses the daemon's context for fetches. It calls format to update the account row's text when a limit resets.
func New(ctx context.Context, fetch func(context.Context, string) Read, format func(*claudecode.UsageInfo) (string, error), now func() time.Time) *Cache {
	return &Cache{ctx: ctx, fetch: fetch, format: format, now: now, slots: make(chan struct{}, maxReads), entries: map[string]*entry{}}
}

func (c *Cache) Forget(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, claudecode.AccountName(name))
}

// Accounts drops entries not in names and refreshes stale entries in the background; wait holds the answer for every read in flight.
func (c *Cache) Accounts(ctx context.Context, names []string, wait, force bool) []Read {
	c.mu.Lock()
	for name := range c.entries {
		if !slices.Contains(names, name) {
			delete(c.entries, name)
		}
	}
	c.mu.Unlock()
	return c.read(ctx, names, func(*entry) bool { return wait }, force)
}

// Usage returns one account's usage and refreshes a stale answer in the background; a first read, an error or force waits.
func (c *Cache) Usage(ctx context.Context, name string, force bool) Read {
	return c.read(ctx, []string{name}, func(e *entry) bool {
		return force || e.checkedAt.IsZero() || e.Err != nil
	}, force)[0]
}

func (c *Cache) read(ctx context.Context, names []string, waitFor func(*entry) bool, force bool) []Read {
	c.mu.Lock()
	entries := make([]*entry, len(names))
	var pending []chan struct{}
	for i, name := range names {
		e := c.entries[name]
		// An error is no answer to keep showing once asked again, as after a sign-in.
		if e == nil || force && e.Err != nil && e.fetching == nil {
			e = &entry{}
			e.Account.Name = name
			c.entries[name] = e
		}
		var reset time.Time
		e.Read, reset = c.withoutPassedResets(e.Read, c.now())
		wait := waitFor(e)
		// Once a check has followed the reset, Claude Code's answer stands; asking again would loop on a stale reset time.
		stale := force || e.checkedAt.Before(reset) || !c.fresh(e, wait)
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
	out := make([]Read, len(entries))
	for i, e := range entries {
		e.Read, _ = c.withoutPassedResets(e.Read, c.now())
		out[i] = e.Read
		if !e.fetchedAt.IsZero() {
			out[i].Account.FetchedAt = new(e.fetchedAt)
		}
		out[i].Account.Refreshing = e.fetching != nil
	}
	return out
}

// fresh keeps an error only for cached reads: the panel polls while a row refreshes, so retrying one on every read never settles.
func (c *Cache) fresh(e *entry, wait bool) bool {
	return !e.checkedAt.IsZero() && (e.Err == nil || !wait) && c.now().Sub(e.checkedAt) < FreshFor
}

// start reads with the daemon's context, so a closed panel still leaves the answer for the next one.
func (c *Cache) start(name string, e *entry) {
	e.fetching = make(chan struct{})
	go func() {
		var read Read
		select {
		case c.slots <- struct{}{}:
			read = c.fetch(c.ctx, name)
			<-c.slots
		case <-c.ctx.Done():
			read = Read{Account: serverapi.ClaudeAccount{Name: name}, Err: c.ctx.Err()}
		}
		c.mu.Lock()
		now := c.now()
		// Claude Code now and then answers with no limits for an account it reports limits for on the next read; the last ones stay, dated.
		if read.NoLimits && !e.checkedAt.IsZero() && !e.NoLimits && e.Err == nil {
			e.Account.Email, e.Account.Plan = cmp.Or(read.Account.Email, e.Account.Email), cmp.Or(read.Account.Plan, e.Account.Plan)
		} else {
			e.Read, e.fetchedAt = read, now
		}
		e.checkedAt = now
		done := e.fetching
		e.fetching = nil
		c.mu.Unlock()
		close(done)
	}()
}

// withoutPassedResets shows a limit whose window has reset as unused, since an answer with no limits keeps the last percent past its reset; it returns the latest reset it cleared.
func (c *Cache) withoutPassedResets(read Read, now time.Time) (Read, time.Time) {
	var reset time.Time
	passed := func(at *time.Time) bool {
		if at != nil && !at.After(now) {
			if at.After(reset) {
				reset = *at
			}
			return true
		}
		return false
	}
	a := &read.Account
	if passed(a.FiveHourResetsAt) {
		a.FiveHourUsedPercent, a.FiveHourResetsAt = new(0.0), nil
	}
	if passed(a.WeeklyResetsAt) {
		a.WeeklyUsedPercent, a.WeeklyResetsAt = new(0.0), nil
	}
	if read.Info == nil || read.Info.RateLimits == nil {
		return read, reset
	}
	limits := *read.Info.RateLimits
	limits.Limits = slices.Clone(limits.Limits)
	for i := range limits.Limits {
		if passed(limits.Limits[i].ResetsAt) {
			limits.Limits[i].Percent, limits.Limits[i].ResetsAt = new(0.0), nil
		}
	}
	for _, w := range []**claudecode.UsageWindow{&limits.FiveHour, &limits.SevenDay, &limits.SevenDayOpus, &limits.SevenDaySonnet} {
		if *w != nil && passed((*w).ResetsAt) {
			*w = &claudecode.UsageWindow{Utilization: new(0.0)}
		}
	}
	limits.ModelScoped = slices.Clone(limits.ModelScoped)
	for i := range limits.ModelScoped {
		if passed(limits.ModelScoped[i].ResetsAt) {
			limits.ModelScoped[i].UsageWindow = claudecode.UsageWindow{Utilization: new(0.0)}
		}
	}
	if reset.IsZero() {
		return read, reset
	}
	info := *read.Info
	info.RateLimits = &limits
	read.Info = &info
	if text, err := c.format(&info); err == nil {
		a.Usage = text
	}
	return read, reset
}
