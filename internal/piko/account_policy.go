package piko

import (
	"context"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// accountPolicyTTL is how long the account picker and its usage reads, two processes per account, trust the organization's last yes.
const accountPolicyTTL = 30 * time.Second

// accountPolicy asks the platform once for one CLI's account picker's routes and usage reads; turns and helpers still ask every time.
type accountPolicy struct {
	require func(context.Context) error
	// disabled is the user's own setting, which applies at once.
	disabled func() bool
	now      func() time.Time
	mu       sync.Mutex
	allowed  time.Time
	flight   singleflight.Group
}

func newAccountPolicy(require func(context.Context) error, disabled func() bool) *accountPolicy {
	return &accountPolicy{require: require, disabled: disabled, now: time.Now}
}

func (p *accountPolicy) allow(ctx context.Context) error {
	if p.recentlyAllowed() {
		return nil
	}
	answer := p.flight.DoChan("", func() (any, error) {
		if p.recentlyAllowed() {
			return nil, nil
		}
		started := p.now()
		err := p.require(context.WithoutCancel(ctx))
		p.mu.Lock()
		p.allowed = time.Time{}
		if err == nil {
			p.allowed = started
		}
		p.mu.Unlock()
		return nil, err
	})
	select {
	case result := <-answer:
		return result.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *accountPolicy) recentlyAllowed() bool {
	p.mu.Lock()
	allowed := p.allowed
	p.mu.Unlock()
	// Wall-clock age, since the monotonic clock stops while the computer sleeps.
	age := p.now().Round(0).Sub(allowed.Round(0))
	return !allowed.IsZero() && age >= 0 && age < accountPolicyTTL && !p.disabled()
}
