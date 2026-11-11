package code

import (
	"context"
	"encoding/json"
	"os/exec"
	"regexp"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"golang.org/x/sync/singleflight"
)

const (
	// pullRequestStatusTTL keeps a page left open from running gh on every poll.
	pullRequestStatusTTL     = time.Minute
	pullRequestLookupTimeout = 10 * time.Second
)

var plainPullRequestURL = regexp.MustCompile(`^` + pullRequestURL.String() + `$`)

type pullRequestStatusEntry struct {
	state   string
	checked time.Time
}

// fresh reports whether the state still stands without asking gh; a merged or closed one stands as long as a listing trusts it.
func (e pullRequestStatusEntry) fresh() bool {
	if e.state == serverapi.PullRequestMerged || e.state == serverapi.PullRequestClosed {
		after, ok := pullRequestRecheck(e.state)
		return !ok || time.Since(e.checked) < after
	}
	return time.Since(e.checked) < pullRequestStatusTTL
}

type pullRequestStatusCache struct {
	lookup func(ctx context.Context, url string) string
	group  singleflight.Group
	mu     sync.Mutex
	known  map[string]pullRequestStatusEntry
}

func newPullRequestStatusCache(lookup func(ctx context.Context, url string) string) *pullRequestStatusCache {
	return &pullRequestStatusCache{lookup: lookup, known: map[string]pullRequestStatusEntry{}}
}

func (c *pullRequestStatusCache) state(ctx context.Context, url string) string {
	c.mu.Lock()
	entry, ok := c.known[url]
	c.mu.Unlock()
	if ok && entry.fresh() {
		return entry.state
	}
	state, _, _ := c.group.Do(url, func() (any, error) {
		state := c.lookup(ctx, url)
		if state == "" {
			state = entry.state
		}
		c.mu.Lock()
		c.known[url] = pullRequestStatusEntry{state: state, checked: time.Now()}
		c.mu.Unlock()
		return state, nil
	})
	return state.(string)
}

// remember takes the merged states a session already stored, so a restarted daemon does not ask gh about them again.
func (c *pullRequestStatusCache) remember(states map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for url, state := range states {
		if _, ok := c.known[url]; !ok && state == serverapi.PullRequestMerged {
			c.known[url] = pullRequestStatusEntry{state: state, checked: time.Now()}
		}
	}
}

func (c *pullRequestStatusCache) statuses(ctx context.Context, urls []string) []serverapi.PullRequestStatus {
	out := make([]serverapi.PullRequestStatus, len(urls))
	var wg sync.WaitGroup
	for i, url := range urls {
		out[i].URL = url
		wg.Go(func() { out[i].State = c.state(ctx, url) })
	}
	wg.Wait()
	return out
}

// ghPullRequestState asks gh, whose login on this machine opened the pull request, so no token passes through here.
func ghPullRequestState(ctx context.Context, url string) string {
	// The URL comes from a file on disk and becomes an argument.
	if !plainPullRequestURL.MatchString(url) {
		return ""
	}
	// Requests share this lookup, so it must outlive the one that started it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pullRequestLookupTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "pr", "view", url, "--json", "state,isDraft").Output()
	if err != nil {
		return ""
	}
	var pr struct {
		State   string `json:"state"`
		IsDraft bool   `json:"isDraft"`
	}
	if json.Unmarshal(out, &pr) != nil {
		return ""
	}
	switch pr.State {
	case "OPEN":
		// A closed or merged draft keeps its state.
		if pr.IsDraft {
			return serverapi.PullRequestDraft
		}
		return serverapi.PullRequestOpen
	case "MERGED":
		return serverapi.PullRequestMerged
	case "CLOSED":
		return serverapi.PullRequestClosed
	}
	return ""
}
