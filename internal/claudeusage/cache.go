// Package claudeusage caches Claude Code subscription usage for the daemon.
package claudeusage

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/parallelworks/piko/internal/accountusage"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
)

const FreshFor = accountusage.FreshFor

// Read holds the account row, the full answer for /usage, whether Claude returned no limits, and any fetch error.
type Read struct {
	Account  serverapi.ClaudeAccount
	Info     *claudecode.UsageInfo
	NoLimits bool
	Err      error
}

type Cache struct{ rows *accountusage.Cache[Read] }

// New uses the daemon's context for fetches. It calls format to update the account row's text when a limit resets.
func New(ctx context.Context, fetch func(context.Context, string) Read, format func(*claudecode.UsageInfo) (string, error), now func() time.Time) *Cache {
	return &Cache{rows: accountusage.New(ctx, accountusage.Source[Read]{
		Fetch:   fetch,
		Pending: func(name string) Read { return Read{Account: serverapi.ClaudeAccount{Name: name}} },
		Failed: func(name string, err error) Read {
			return Read{Account: serverapi.ClaudeAccount{Name: name}, Err: err}
		},
		Err:    func(read Read) error { return read.Err },
		SignIn: func(err error) bool { return errors.Is(err, claudecode.ErrNotSubscribed) },
		Keep:   keepLimits,
		PassReset: func(read Read, now time.Time) (Read, time.Time) {
			return withoutPassedResets(read, now, format)
		},
	}, now)}
}

// keepLimits keeps the last limits over an answer with none, which Claude Code now and then gives for an account it reports limits for on the next read.
func keepLimits(last, next Read) (Read, bool) {
	if !next.NoLimits || last.NoLimits || last.Err != nil {
		return last, false
	}
	last.Account.Email, last.Account.Plan = cmp.Or(next.Account.Email, last.Account.Email), cmp.Or(next.Account.Plan, last.Account.Plan)
	return last, true
}

func (c *Cache) Forget(name string) { c.rows.Forget(name) }

// Accounts drops entries not in names and refreshes stale entries in the background; wait holds the answer for every read in flight.
func (c *Cache) Accounts(ctx context.Context, names []string, wait, force bool) []Read {
	rows := c.rows.Accounts(ctx, names, wait, force)
	reads := make([]Read, len(rows))
	for i, row := range rows {
		reads[i] = dated(row)
	}
	return reads
}

// Usage returns one account's usage and refreshes a stale answer in the background; a first read, an error or force waits.
func (c *Cache) Usage(ctx context.Context, name string, force bool) Read {
	return dated(c.rows.Usage(ctx, name, force))
}

func dated(row accountusage.Row[Read]) Read {
	read := row.Read
	if !row.FetchedAt.IsZero() {
		read.Account.FetchedAt = new(row.FetchedAt)
	}
	read.Account.Refreshing = row.Refreshing
	return read
}

// withoutPassedResets shows a limit whose window has reset as unused, since an answer with no limits keeps the last percent past its reset; it returns the latest reset it cleared.
func withoutPassedResets(read Read, now time.Time, format func(*claudecode.UsageInfo) (string, error)) (Read, time.Time) {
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
	if text, err := format(&info); err == nil {
		a.Usage = text
	}
	return read, reset
}
