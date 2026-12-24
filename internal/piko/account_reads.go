package piko

import (
	"context"
	"sync"

	"github.com/parallelworks/piko/internal/cliaccount"
)

// accountReads are the runs of one CLI that only read an account, which a client polling its usage starts. They aren't use of the account, so they never refuse a change to it, but they run in its folder, where one that outlives a removal or a sign-in could save the login it started with. A change to the login stops them first.
type accountReads struct {
	mu      sync.Mutex
	stopped map[string]int
	running map[*accountRead]struct{}
}

type accountRead struct {
	key    string
	cancel context.CancelFunc
	done   chan struct{}
}

// start is the context to read the account with until end, or false while its login changes.
func (r *accountReads) start(ctx context.Context, name string) (_ context.Context, end func(), ok bool) {
	key := cliaccount.Key(name)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped[key] > 0 {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(ctx)
	read := &accountRead{key: key, cancel: cancel, done: make(chan struct{})}
	if r.running == nil {
		r.running = map[*accountRead]struct{}{}
	}
	r.running[read] = struct{}{}
	return ctx, func() {
		cancel()
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.running, read)
		close(read.done)
	}, true
}

// stop ends the account's reads and keeps new ones from starting until resume.
func (r *accountReads) stop(ctx context.Context, name string) (resume func(), err error) {
	key := cliaccount.Key(name)
	r.mu.Lock()
	if r.stopped == nil {
		r.stopped = map[string]int{}
	}
	r.stopped[key]++
	var running []*accountRead
	for read := range r.running {
		if read.key == key {
			running = append(running, read)
		}
	}
	r.mu.Unlock()
	resume = sync.OnceFunc(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.stopped[key]--; r.stopped[key] == 0 {
			delete(r.stopped, key)
		}
	})
	for _, read := range running {
		read.cancel()
	}
	for _, read := range running {
		select {
		case <-read.done:
		case <-ctx.Done():
			resume()
			return nil, ctx.Err()
		}
	}
	return resume, nil
}
