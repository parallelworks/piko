package code

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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
	mu       sync.Mutex
	calls    map[string]int
	fail     map[string]bool
	noLimits map[string]bool
	resetsIn time.Duration
}

func (u *slowUsage) fetch(_ context.Context, name string) claudeUsageRead {
	time.Sleep(4 * time.Second) //nolint:forbidigo // synctest's fake clock: the delay is Claude's slow usage read
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls[name]++
	if u.fail[name] {
		return claudeUsageRead{account: serverapi.ClaudeAccount{Name: name, Error: "usage unavailable"}}
	}
	if u.noLimits[name] {
		return claudeUsageRead{account: serverapi.ClaudeAccount{Name: name, Email: "new@example.com"}, noLimits: true}
	}
	read := claudeUsageRead{account: serverapi.ClaudeAccount{Name: name, WeeklyUsedPercent: new(float64(u.calls[name]))}}
	if u.resetsIn != 0 {
		at := time.Now().Add(u.resetsIn)
		read.account.WeeklyResetsAt = &at
		read.info = &claudecode.UsageInfo{}
		raw := fmt.Sprintf(`{"rate_limits":{"seven_day":{"utilization":%d,"resets_at":%q}}}`, u.calls[name], at.Format(time.RFC3339))
		if err := json.Unmarshal([]byte(raw), read.info); err != nil {
			panic(err)
		}
		read.account.Usage, _ = formatClaudeUsage(read.info, absoluteReset(time.UTC))
	}
	return read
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

func TestClaudeUsageCacheReadsAccountsTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{}}
		cache := newClaudeUsageCache(t.Context(), usage.fetch)
		names := []string{"default", "a", "b", "c", "d", "e"}
		start := time.Now()
		for _, got := range cache.accounts(t.Context(), names, true, false) {
			if weekly(got) != 1 {
				t.Fatalf("a waited read did not land: %+v", got)
			}
		}
		if took := time.Since(start); took != 4*time.Second {
			t.Fatalf("%d accounts took %s, want one 4s read", len(names), took)
		}

		many := make([]string, claudeUsageReads+1)
		for i := range many {
			many[i] = fmt.Sprint("account", i)
		}
		start = time.Now()
		cache.accounts(t.Context(), many, true, false)
		if took := time.Since(start); took != 8*time.Second {
			t.Fatalf("%d accounts took %s, want a second round past %d reads at once", len(many), took, claudeUsageReads)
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

func TestClaudeUsageCacheKeepsLastLimitsOverAnAnswerWithNone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{}, noLimits: map[string]bool{"empty": true}}
		cache := newClaudeUsageCache(t.Context(), usage.fetch)

		if first := cache.usage(t.Context(), "empty", false); !first.noLimits || first.account.Error != "" || first.account.Refreshing {
			t.Fatalf("a first answer with no limits was not waited for or became an error: %+v", first)
		}
		first := cache.usage(t.Context(), "work", false)
		fetched := time.Now()
		if weekly(first.account) != 1 || first.account.Refreshing {
			t.Fatalf("the first /usage did not wait for a read: %+v", first.account)
		}
		if cached := cache.usage(t.Context(), "work", false); usage.count("work") != 1 || weekly(cached.account) != 1 {
			t.Fatal("a fresh answer was read again")
		}
		if names := cache.accounts(t.Context(), []string{"empty", "work"}, false, false); len(names) != 2 {
			t.Fatal("the panel lost an account /usage read")
		}

		time.Sleep(claudeUsageFresh) //nolint:forbidigo // synctest's fake clock: outlasting the freshness window is the test
		usage.mu.Lock()
		usage.noLimits["work"] = true
		usage.mu.Unlock()
		start := time.Now()
		stale := cache.usage(t.Context(), "work", false)
		if time.Since(start) != 0 || !stale.account.Refreshing || weekly(stale.account) != 1 {
			t.Fatalf("a stale /usage waited instead of answering with the last limits: %+v", stale.account)
		}
		finishReads()
		kept := cache.usage(t.Context(), "work", false)
		if weekly(kept.account) != 1 || kept.noLimits || kept.account.Refreshing || !kept.account.FetchedAt.Equal(fetched) || kept.account.Email != "new@example.com" || usage.count("work") != 2 {
			t.Fatalf("an answer with no limits replaced the last ones or redated them: %+v", kept.account)
		}

		forced := cache.usage(t.Context(), "work", true)
		if usage.count("work") != 3 || weekly(forced.account) != 1 {
			t.Fatalf("ctrl+r did not read again, or dropped the last limits: %+v", forced.account)
		}
	})
}

func TestClaudeUsageCacheShowsAKeptLimitPastItsResetAsUnused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{}, noLimits: map[string]bool{}, resetsIn: time.Hour}
		cache := newClaudeUsageCache(t.Context(), usage.fetch)
		if got := cache.accounts(t.Context(), []string{"default"}, true, false)[0]; weekly(got) != 1 || got.WeeklyResetsAt == nil || !strings.Contains(got.Usage, "Resets") {
			t.Fatalf("first read: %+v", got)
		}
		usage.mu.Lock()
		usage.noLimits["default"] = true
		usage.mu.Unlock()

		time.Sleep(2 * time.Hour) //nolint:forbidigo // synctest's fake clock: past the weekly reset
		got := cache.accounts(t.Context(), []string{"default"}, false, false)[0]
		if weekly(got) != 0 || got.WeeklyResetsAt != nil || !got.Refreshing {
			t.Fatalf("a kept limit past its reset should read as unused and refresh: %+v", got)
		}
		if strings.Contains(got.Usage, "Resets") {
			t.Fatalf("usage text still names a passed reset: %q", got.Usage)
		}
		finishReads()
		if got := cache.accounts(t.Context(), []string{"default"}, false, false)[0]; weekly(got) != 0 || got.WeeklyResetsAt != nil || usage.count("default") != 2 {
			t.Fatalf("after the refresh with no limits: %+v, %d reads", got, usage.count("default"))
		}
	})
}

// Claude Code may answer with a reset time already passed; one read after it stands rather than asking again on every poll.
func TestClaudeUsageCacheTakesAPassedResetFromClaudeOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{}, resetsIn: -time.Minute}
		cache := newClaudeUsageCache(t.Context(), usage.fetch)
		for range 3 {
			if got := cache.accounts(t.Context(), []string{"default"}, true, false)[0]; weekly(got) != 0 || got.WeeklyResetsAt != nil {
				t.Fatalf("a passed reset showed its percent: %+v", got)
			}
		}
		synctest.Wait()
		if n := usage.count("default"); n != 1 {
			t.Errorf("read %d times, want the one answer to stand", n)
		}
	})
}

func TestClaudeUsageCacheReadsAgainAfterAnErrorForUsage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{"work": true}}
		cache := newClaudeUsageCache(t.Context(), usage.fetch)
		if failed := cache.usage(t.Context(), "work", false); failed.account.Error == "" {
			t.Fatalf("a failed read was not reported: %+v", failed.account)
		}
		usage.mu.Lock()
		usage.fail["work"] = false
		usage.mu.Unlock()
		if retried := cache.usage(t.Context(), "work", false); retried.account.Error != "" || retried.account.Refreshing || weekly(retried.account) != 2 {
			t.Fatalf("/usage answered a cached error instead of reading again: %+v", retried.account)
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
