package code

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// settledClaudeAccounts reads as the TUI does, then waits out the daemon's background refresh and reads again.
func settledClaudeAccounts(t *testing.T, rig *clientTestRig, runner *ClientRunner) ([]serverapi.ClaudeAccount, error) {
	t.Helper()
	if _, err := runner.ClaudeAccounts(t.Context(), false); err != nil {
		return nil, err
	}
	names, err := claudecode.Accounts()
	if err != nil {
		t.Fatal(err)
	}
	rig.server.claudeUsage.accounts(t.Context(), names, true, false)
	return runner.ClaudeAccounts(t.Context(), false)
}

type slowUsage struct {
	mu    sync.Mutex
	calls map[string]int
	fail  map[string]bool
}

func (u *slowUsage) fetch(_ context.Context, name string) serverapi.ClaudeAccount {
	time.Sleep(4 * time.Second) //nolint:forbidigo // synctest's fake clock: the delay is Claude's slow usage read
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls[name]++
	if u.fail[name] {
		return serverapi.ClaudeAccount{Name: name, Error: "usage unavailable"}
	}
	return serverapi.ClaudeAccount{Name: name, WeeklyUsedPercent: new(float64(u.calls[name]))}
}

func (u *slowUsage) count(name string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls[name]
}

// finishReads lets the reads in flight land on synctest's fake clock.
func finishReads() {
	synctest.Wait()
	time.Sleep(5 * time.Second) //nolint:forbidigo // synctest's fake clock: outlasting slowUsage's read
	synctest.Wait()
}

func weekly(a serverapi.ClaudeAccount) float64 {
	if a.WeeklyUsedPercent == nil {
		return -1
	}
	return *a.WeeklyUsedPercent
}

func TestClaudeUsageCacheAnswersAtOnceAndRefreshesInTheBackground(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{}}
		cache := newClaudeUsageCache(t.Context(), usage.fetch)
		names := []string{"default", "work"}

		start := time.Now()
		first := cache.accounts(t.Context(), names, false, false)
		if time.Since(start) != 0 || !first[0].Refreshing || first[0].WeeklyUsedPercent != nil || first[0].FetchedAt != nil {
			t.Fatalf("a cold cached read waited or invented usage: %+v", first[0])
		}
		if again := cache.accounts(t.Context(), names, false, false); !again[1].Refreshing || usage.count("work") != 0 {
			t.Fatal("a second read while refreshing started another read")
		}
		finishReads()
		fetched := time.Now()
		warm := cache.accounts(t.Context(), names, false, false)
		if warm[0].Refreshing || weekly(warm[0]) != 1 || warm[0].FetchedAt == nil || usage.count("default") != 1 || usage.count("work") != 1 {
			t.Fatalf("the background read was not kept or ran twice: %+v", warm[0])
		}

		time.Sleep(claudeUsageFresh) //nolint:forbidigo // synctest's fake clock: outlasting the freshness window is the test
		stale := cache.accounts(t.Context(), names, false, false)
		if !stale[0].Refreshing || weekly(stale[0]) != 1 || stale[0].FetchedAt.After(fetched) {
			t.Fatalf("a stale read did not answer with the last usage while refreshing: %+v", stale[0])
		}
		start = time.Now()
		waited := cache.accounts(t.Context(), names, true, false)
		if time.Since(start) == 0 || waited[0].Refreshing || weekly(waited[0]) != 2 || usage.count("default") != 2 {
			t.Fatalf("a waiting read did not share the refresh in flight: %+v calls=%d", waited[0], usage.count("default"))
		}

		forced := cache.accounts(t.Context(), names, true, true)
		if weekly(forced[0]) != 3 || usage.count("default") != 3 {
			t.Fatal("refresh did not read fresh usage")
		}
	})
}

func TestClaudeUsageCacheForgetsRemovedAndSignedInAccounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{"work": true}}
		cache := newClaudeUsageCache(t.Context(), usage.fetch)
		cache.accounts(t.Context(), []string{"default", "work"}, true, false)

		cache.accounts(t.Context(), []string{"default"}, true, false)
		cache.mu.Lock()
		_, kept := cache.entries["work"]
		cache.mu.Unlock()
		if kept {
			t.Fatal("a removed account kept its usage")
		}

		cache.accounts(t.Context(), []string{"default", "work"}, true, false)
		if failed := cache.accounts(t.Context(), []string{"default", "work"}, false, false); failed[1].Error == "" || failed[1].Refreshing {
			t.Fatalf("a cached read retried an error at once, which the panel's polling repeats forever: %+v", failed[1])
		}
		failures := usage.count("work")
		if waited := cache.accounts(t.Context(), []string{"default", "work"}, true, false); waited[1].Error == "" || usage.count("work") != failures+1 {
			t.Fatalf("a waiting read kept an error as a fresh answer: %+v", waited[1])
		}
		usage.mu.Lock()
		usage.fail["work"] = false
		usage.mu.Unlock()
		if retried := cache.accounts(t.Context(), []string{"default", "work"}, false, true); retried[1].Error != "" || !retried[1].Refreshing {
			t.Fatalf("an explicit refresh kept showing the old error: %+v", retried[1])
		}
		finishReads()

		before := usage.count("default")
		cache.forget("default")
		if signedIn := cache.accounts(t.Context(), []string{"default", "work"}, false, false); signedIn[0].WeeklyUsedPercent != nil || !signedIn[0].Refreshing {
			t.Fatalf("a signed-in account kept the usage from before: %+v", signedIn[0])
		}
		finishReads()
		if usage.count("default") != before+1 {
			t.Fatal("a forgotten account was not read again")
		}
	})
}

func TestClaudeAccountsRouteServesCachedUsage(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_USAGE_JSON", claudeUsageFixture)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "native"}, rig.ws, false)
	defer runner.Close()
	first, err := runner.ClaudeAccounts(t.Context(), false)
	if err != nil || len(first) != 1 || !first[0].Refreshing || first[0].WeeklyUsedPercent != nil {
		t.Fatalf("the first read waited for usage: %+v %v", first, err)
	}
	settled, err := settledClaudeAccounts(t, rig, runner)
	if err != nil || len(settled) != 1 || settled[0].Refreshing || settled[0].FetchedAt == nil || weekly(settled[0]) != 99 {
		t.Fatalf("the background read never reached the route: %+v %v", settled, err)
	}
	t.Setenv("PW_CLAUDE_USAGE_JSON", `{"rate_limits_available":true,"rate_limits":{"limits":[{"kind":"weekly_all","percent":41}]}}`)
	if cached, err := runner.ClaudeAccounts(t.Context(), false); err != nil || weekly(cached[0]) != 99 || cached[0].Refreshing {
		t.Fatalf("a fresh answer was read again: %+v %v", cached, err)
	}
	if refreshing, err := runner.ClaudeAccounts(t.Context(), true); err != nil || weekly(refreshing[0]) != 99 || !refreshing[0].Refreshing {
		t.Fatalf("ctrl+r did not keep the last usage while refreshing: %+v %v", refreshing, err)
	}
	names, _ := claudecode.Accounts()
	if fresh := rig.server.claudeUsage.accounts(t.Context(), names, true, false); weekly(fresh[0]) != 41 {
		t.Fatalf("the forced refresh was lost: %+v", fresh)
	}
}
