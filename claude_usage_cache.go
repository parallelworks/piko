package code

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// claudeUsageFresh spaces out the `claude -p` process a usage read costs per account; limits move over hours, not seconds.
const claudeUsageFresh = time.Minute

// claudeUsageReads bounds the `claude` processes, about 200 MB each, that a cold read starts at once; most account lists still load in one round.
const claudeUsageReads = 8

// claudeUsageRead is one usage read: info is Claude Code's whole answer, which /usage renders, noLimits an answer that carried none, and err why it failed.
type claudeUsageRead struct {
	account  serverapi.ClaudeAccount
	info     *claudecode.UsageInfo
	noLimits bool
	err      error
}

// claudeUsageEntry dates its limits with fetchedAt and its last answer with checkedAt, which differ once an answer with no limits keeps the last ones.
type claudeUsageEntry struct {
	claudeUsageRead
	fetchedAt time.Time
	checkedAt time.Time
	fetching  chan struct{}
}

type claudeUsageCache struct {
	ctx     context.Context
	fetch   func(context.Context, string) claudeUsageRead
	now     func() time.Time
	slots   chan struct{}
	mu      sync.Mutex
	entries map[string]*claudeUsageEntry
}

func newClaudeUsageCache(ctx context.Context, fetch func(context.Context, string) claudeUsageRead) *claudeUsageCache {
	return &claudeUsageCache{ctx: ctx, fetch: fetch, now: time.Now, slots: make(chan struct{}, claudeUsageReads), entries: map[string]*claudeUsageEntry{}}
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
	c.mu.Unlock()
	reads := c.read(ctx, names, func(*claudeUsageEntry) bool { return wait }, force)
	out := make([]serverapi.ClaudeAccount, len(reads))
	for i, r := range reads {
		out[i] = r.account
		if r.err != nil {
			out[i].Error, out[i].ErrorCode = r.err.Error(), string(claudeUsageFailure(r.err).Code)
		}
	}
	return out
}

// usage answers /usage for one account from the cache, refreshing a stale answer in the background; a first read, an error or force waits.
func (c *claudeUsageCache) usage(ctx context.Context, name string, force bool) claudeUsageRead {
	return c.read(ctx, []string{name}, func(e *claudeUsageEntry) bool {
		return force || e.checkedAt.IsZero() || e.err != nil
	}, force)[0]
}

func (c *claudeUsageCache) read(ctx context.Context, names []string, waitFor func(*claudeUsageEntry) bool, force bool) []claudeUsageRead {
	c.mu.Lock()
	entries := make([]*claudeUsageEntry, len(names))
	var pending []chan struct{}
	for i, name := range names {
		e := c.entries[name]
		// An error is no answer to keep showing once asked again, as after a sign-in.
		if e == nil || force && e.err != nil && e.fetching == nil {
			e = &claudeUsageEntry{}
			e.account.Name = name
			c.entries[name] = e
		}
		var reset time.Time
		e.claudeUsageRead, reset = withoutPassedResets(e.claudeUsageRead, c.now())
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
	out := make([]claudeUsageRead, len(entries))
	for i, e := range entries {
		e.claudeUsageRead, _ = withoutPassedResets(e.claudeUsageRead, c.now())
		out[i] = e.claudeUsageRead
		if !e.fetchedAt.IsZero() {
			out[i].account.FetchedAt = new(e.fetchedAt)
		}
		out[i].account.Refreshing = e.fetching != nil
	}
	return out
}

// fresh keeps an error only for cached reads: the panel polls while a row refreshes, so retrying one on every read never settles.
func (c *claudeUsageCache) fresh(e *claudeUsageEntry, wait bool) bool {
	return !e.checkedAt.IsZero() && (e.err == nil || !wait) && c.now().Sub(e.checkedAt) < claudeUsageFresh
}

// start reads with the daemon's context, so a closed panel still leaves the answer for the next one.
func (c *claudeUsageCache) start(name string, e *claudeUsageEntry) {
	e.fetching = make(chan struct{})
	go func() {
		var read claudeUsageRead
		select {
		case c.slots <- struct{}{}:
			read = c.fetch(c.ctx, name)
			<-c.slots
		case <-c.ctx.Done():
			read = claudeUsageRead{account: serverapi.ClaudeAccount{Name: name}, err: c.ctx.Err()}
		}
		c.mu.Lock()
		now := c.now()
		// Claude Code now and then answers with no limits for an account it reports limits for on the next read; the last ones stay, dated.
		if read.noLimits && !e.checkedAt.IsZero() && !e.noLimits && e.err == nil {
			e.account.Email, e.account.Plan = cmp.Or(read.account.Email, e.account.Email), cmp.Or(read.account.Plan, e.account.Plan)
		} else {
			e.claudeUsageRead, e.fetchedAt = read, now
		}
		e.checkedAt = now
		done := e.fetching
		e.fetching = nil
		c.mu.Unlock()
		close(done)
	}()
}

// withoutPassedResets shows a limit whose window has reset as unused, since an answer with no limits keeps the last percent past its reset; it returns the latest reset it cleared.
func withoutPassedResets(read claudeUsageRead, now time.Time) (claudeUsageRead, time.Time) {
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
	a := &read.account
	if passed(a.FiveHourResetsAt) {
		a.FiveHourUsedPercent, a.FiveHourResetsAt = new(0.0), nil
	}
	if passed(a.WeeklyResetsAt) {
		a.WeeklyUsedPercent, a.WeeklyResetsAt = new(0.0), nil
	}
	if read.info == nil || read.info.RateLimits == nil {
		return read, reset
	}
	limits := *read.info.RateLimits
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
	info := *read.info
	info.RateLimits = &limits
	read.info = &info
	if text, err := formatClaudeUsage(&info, absoluteReset(time.Local)); err == nil {
		a.Usage = text
	}
	return read, reset
}
