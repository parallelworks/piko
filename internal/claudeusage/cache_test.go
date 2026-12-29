package claudeusage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/accountusage"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
)

type slowUsage struct {
	mu       sync.Mutex
	calls    map[string]int
	fail     map[string]bool
	noLimits map[string]bool
	resetsIn time.Duration
}

func (u *slowUsage) fetch(_ context.Context, name string) Read {
	time.Sleep(4 * time.Second) //nolint:forbidigo // synctest's fake clock: the delay is Claude's slow usage read
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls[name]++
	if u.fail[name] {
		return Read{Account: serverapi.ClaudeAccount{Name: name}, Err: errors.New("usage unavailable")}
	}
	if u.noLimits[name] {
		return Read{Account: serverapi.ClaudeAccount{Name: name, Email: "new@example.com"}, NoLimits: true}
	}
	read := Read{Account: serverapi.ClaudeAccount{Name: name, WeeklyUsedPercent: new(float64(u.calls[name]))}}
	if u.resetsIn != 0 {
		at := time.Now().Add(u.resetsIn)
		read.Account.WeeklyResetsAt = &at
		read.Info = &claudecode.UsageInfo{}
		raw := fmt.Sprintf(`{"rate_limits":{"seven_day":{"utilization":%d,"resets_at":%q}}}`, u.calls[name], at.Format(time.RFC3339))
		if err := json.Unmarshal([]byte(raw), read.Info); err != nil {
			panic(err)
		}
		read.Account.Usage, _ = formatTestUsage(read.Info)
	}
	return read
}

func formatTestUsage(info *claudecode.UsageInfo) (string, error) {
	window := info.RateLimits.SevenDay
	text := fmt.Sprintf("%.1f%% used", *window.Utilization)
	if window.ResetsAt != nil {
		text += " until " + window.ResetsAt.Format(time.RFC3339)
	}
	return text, nil
}

func newTestCache(t *testing.T, usage *slowUsage) *Cache {
	t.Helper()
	return New(t.Context(), usage.fetch, formatTestUsage, time.Now)
}

func (u *slowUsage) count(name string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls[name]
}

// finishReads lets the reads in flight land on synctest's fake clock.
func finishReads() {
	synctest.Wait()
	synctest.Sleep(5 * time.Second)
}

func weekly(r Read) float64 {
	if r.Account.WeeklyUsedPercent == nil {
		return -1
	}
	return *r.Account.WeeklyUsedPercent
}

func TestClaudeUsageCacheAnswersAtOnceAndRefreshesInTheBackground(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{}}
		cache := newTestCache(t, usage)
		names := []string{"default", "work"}

		start := time.Now()
		first := cache.Accounts(t.Context(), names, false, false)
		if time.Since(start) != 0 || !first[0].Account.Refreshing || first[0].Account.WeeklyUsedPercent != nil || first[0].Account.FetchedAt != nil {
			t.Fatalf("a cold cached read waited or invented usage: %+v", first[0])
		}
		if again := cache.Accounts(t.Context(), names, false, false); !again[1].Account.Refreshing || usage.count("work") != 0 {
			t.Fatal("a second read while refreshing started another read")
		}
		finishReads()
		fetched := time.Now()
		warm := cache.Accounts(t.Context(), names, false, false)
		if warm[0].Account.Refreshing || weekly(warm[0]) != 1 || warm[0].Account.FetchedAt == nil || usage.count("default") != 1 || usage.count("work") != 1 {
			t.Fatalf("the background read was not kept or ran twice: %+v", warm[0])
		}

		time.Sleep(FreshFor) //nolint:forbidigo // synctest's fake clock: outlasting the freshness window is the test
		stale := cache.Accounts(t.Context(), names, false, false)
		if !stale[0].Account.Refreshing || weekly(stale[0]) != 1 || stale[0].Account.FetchedAt.After(fetched) {
			t.Fatalf("a stale read did not answer with the last usage while refreshing: %+v", stale[0])
		}
		start = time.Now()
		waited := cache.Accounts(t.Context(), names, true, false)
		if time.Since(start) == 0 || waited[0].Account.Refreshing || weekly(waited[0]) != 2 || usage.count("default") != 2 {
			t.Fatalf("a waiting read did not share the refresh in flight: %+v calls=%d", waited[0], usage.count("default"))
		}

		forced := cache.Accounts(t.Context(), names, true, true)
		if weekly(forced[0]) != 3 || usage.count("default") != 3 {
			t.Fatal("refresh did not read fresh usage")
		}
	})
}

func TestClaudeUsageCacheCancellationSeparatesWaitAndFetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		daemon, stopDaemon := context.WithCancel(t.Context())
		defer stopDaemon()
		request, stopWaiting := context.WithCancel(t.Context())
		defer stopWaiting()
		cache := New(daemon, func(ctx context.Context, name string) Read {
			<-ctx.Done()
			return Read{Account: serverapi.ClaudeAccount{Name: name}, Err: ctx.Err()}
		}, formatTestUsage, time.Now)

		returned := make(chan Read, 1)
		go func() { returned <- cache.Usage(request, "default", false) }()
		synctest.Wait()
		stopWaiting()
		synctest.Wait()
		select {
		case got := <-returned:
			if !got.Account.Refreshing || got.Err != nil {
				t.Fatalf("canceling the request stopped the shared refresh: %+v", got)
			}
		default:
			t.Fatal("a canceled request kept waiting for the shared refresh")
		}

		got := cache.Accounts(t.Context(), []string{"default"}, false, false)[0]
		if !got.Account.Refreshing || got.Err != nil {
			t.Fatalf("the shared refresh did not outlive the request: %+v", got)
		}

		stopDaemon()
		synctest.Wait()
		got = cache.Accounts(t.Context(), []string{"default"}, false, false)[0]
		if got.Account.Refreshing || !errors.Is(got.Err, context.Canceled) {
			t.Fatalf("daemon shutdown did not cancel the refresh: %+v", got)
		}
	})
}

func TestClaudeUsageCacheReadsAccountsTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{}}
		cache := newTestCache(t, usage)
		names := []string{"default", "a", "b", "c", "d", "e", "f", "g"}
		start := time.Now()
		for _, got := range cache.Accounts(t.Context(), names, true, false) {
			if weekly(got) != 1 {
				t.Fatalf("a waited read did not land: %+v", got)
			}
		}
		if took := time.Since(start); took != 4*time.Second {
			t.Fatalf("%d accounts took %s, want one 4s read", len(names), took)
		}

		many := make([]string, len(names)+1)
		for i := range many {
			many[i] = fmt.Sprint("account", i)
		}
		start = time.Now()
		cache.Accounts(t.Context(), many, true, false)
		if took := time.Since(start); took != 8*time.Second {
			t.Fatalf("%d accounts took %s, want a second round past %d reads at once", len(many), took, accountusage.MaxReads)
		}
	})
}

func TestClaudeUsageCacheForgetsRemovedAndSignedInAccounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{"work": true}}
		cache := newTestCache(t, usage)
		cache.Accounts(t.Context(), []string{"default", "work"}, true, false)

		cache.Accounts(t.Context(), []string{"default"}, true, false)
		if back := cache.Accounts(t.Context(), []string{"default", "work"}, false, false); back[1].Account.FetchedAt != nil || back[1].Err != nil {
			t.Fatalf("a removed account kept its usage: %+v", back[1])
		}

		cache.Accounts(t.Context(), []string{"default", "work"}, true, false)
		if failed := cache.Accounts(t.Context(), []string{"default", "work"}, false, false); failed[1].Err == nil || failed[1].Account.Refreshing {
			t.Fatalf("a cached read retried an error at once, which the panel's polling repeats forever: %+v", failed[1])
		}
		failures := usage.count("work")
		if waited := cache.Accounts(t.Context(), []string{"default", "work"}, true, false); waited[1].Err == nil || usage.count("work") != failures+1 {
			t.Fatalf("a waiting read kept an error as a fresh answer: %+v", waited[1])
		}
		usage.mu.Lock()
		usage.fail["work"] = false
		usage.mu.Unlock()
		if retried := cache.Accounts(t.Context(), []string{"default", "work"}, false, true); retried[1].Err != nil || !retried[1].Account.Refreshing {
			t.Fatalf("an explicit refresh kept showing the old error: %+v", retried[1])
		}
		finishReads()

		before := usage.count("default")
		cache.Forget("")
		if signedIn := cache.Accounts(t.Context(), []string{"default", "work"}, false, false); signedIn[0].Account.WeeklyUsedPercent != nil || !signedIn[0].Account.Refreshing {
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
		cache := newTestCache(t, usage)

		if first := cache.Usage(t.Context(), "empty", false); !first.NoLimits || first.Err != nil || first.Account.Refreshing {
			t.Fatalf("a first answer with no limits was not waited for or became an error: %+v", first)
		}
		first := cache.Usage(t.Context(), "work", false)
		fetched := time.Now()
		if weekly(first) != 1 || first.Account.Refreshing {
			t.Fatalf("the first /usage did not wait for a read: %+v", first.Account)
		}
		if cached := cache.Usage(t.Context(), "work", false); usage.count("work") != 1 || weekly(cached) != 1 {
			t.Fatal("a fresh answer was read again")
		}
		if names := cache.Accounts(t.Context(), []string{"empty", "work"}, false, false); len(names) != 2 {
			t.Fatal("the panel lost an account /usage read")
		}

		time.Sleep(FreshFor) //nolint:forbidigo // synctest's fake clock: outlasting the freshness window is the test
		usage.mu.Lock()
		usage.noLimits["work"] = true
		usage.mu.Unlock()
		start := time.Now()
		stale := cache.Usage(t.Context(), "work", false)
		if time.Since(start) != 0 || !stale.Account.Refreshing || weekly(stale) != 1 {
			t.Fatalf("a stale /usage waited instead of answering with the last limits: %+v", stale.Account)
		}
		finishReads()
		kept := cache.Usage(t.Context(), "work", false)
		if weekly(kept) != 1 || kept.NoLimits || kept.Account.Refreshing || !kept.Account.FetchedAt.Equal(fetched) || kept.Account.Email != "new@example.com" || usage.count("work") != 2 {
			t.Fatalf("an answer with no limits replaced the last ones or redated them: %+v", kept.Account)
		}

		forced := cache.Usage(t.Context(), "work", true)
		if usage.count("work") != 3 || weekly(forced) != 1 {
			t.Fatalf("ctrl+r did not read again, or dropped the last limits: %+v", forced.Account)
		}
	})
}

func TestClaudeUsageCacheShowsAKeptLimitPastItsResetAsUnused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{}, noLimits: map[string]bool{}, resetsIn: 30 * time.Second}
		cache := newTestCache(t, usage)
		if got := cache.Accounts(t.Context(), []string{"default"}, true, false)[0]; weekly(got) != 1 || got.Account.WeeklyResetsAt == nil || !strings.Contains(got.Account.Usage, " until ") {
			t.Fatalf("first read: %+v", got)
		}
		usage.mu.Lock()
		usage.noLimits["default"] = true
		usage.mu.Unlock()

		time.Sleep(30 * time.Second) //nolint:forbidigo // synctest's fake clock: the reset passes while the entry is otherwise fresh
		got := cache.Accounts(t.Context(), []string{"default"}, false, false)[0]
		if weekly(got) != 0 || got.Account.WeeklyResetsAt != nil || !got.Account.Refreshing {
			t.Fatalf("a kept limit past its reset should read as unused and refresh: %+v", got)
		}
		if got.Account.Usage != "0.0% used" {
			t.Fatalf("usage text did not reflect the passed reset: %q", got.Account.Usage)
		}
		finishReads()
		if got := cache.Accounts(t.Context(), []string{"default"}, false, false)[0]; weekly(got) != 0 || got.Account.WeeklyResetsAt != nil || usage.count("default") != 2 {
			t.Fatalf("after the refresh with no limits: %+v, %d reads", got, usage.count("default"))
		}
	})
}

// Claude Code may answer with a reset time already passed; one read after it stands rather than asking again on every poll.
func TestClaudeUsageCacheTakesAPassedResetFromClaudeOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := &slowUsage{calls: map[string]int{}, fail: map[string]bool{}, resetsIn: -time.Minute}
		cache := newTestCache(t, usage)
		for range 3 {
			if got := cache.Accounts(t.Context(), []string{"default"}, true, false)[0]; weekly(got) != 0 || got.Account.WeeklyResetsAt != nil {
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
		cache := newTestCache(t, usage)
		if failed := cache.Usage(t.Context(), "work", false); failed.Err == nil {
			t.Fatalf("a failed read was not reported: %+v", failed.Account)
		}
		usage.mu.Lock()
		usage.fail["work"] = false
		usage.mu.Unlock()
		if retried := cache.Usage(t.Context(), "work", false); retried.Err != nil || retried.Account.Refreshing || weekly(retried) != 2 {
			t.Fatalf("/usage answered a cached error instead of reading again: %+v", retried.Account)
		}
	})
}

// heldUsage plays accounts whose reads fix their answer as they begin and give it once released.
type heldUsage struct {
	mu    sync.Mutex
	err   error
	begun map[string]int
	held  map[string][]chan struct{}
}

func newHeldUsage(err error) *heldUsage {
	return &heldUsage{err: err, begun: map[string]int{}, held: map[string][]chan struct{}{}}
}

func (u *heldUsage) fetch(ctx context.Context, name string) Read {
	u.mu.Lock()
	u.begun[name]++
	read, release := Read{Account: serverapi.ClaudeAccount{Name: name}, Err: u.err}, make(chan struct{})
	u.held[name] = append(u.held[name], release)
	u.mu.Unlock()
	select {
	case <-release:
	case <-ctx.Done():
		read.Err = ctx.Err()
	}
	if read.Err == nil {
		read.Account.WeeklyUsedPercent = new(7.0)
	}
	return read
}

func (u *heldUsage) signIn() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.err = nil
}

// finish releases the oldest read held for each account named and waits for what follows from it.
func (u *heldUsage) finish(names ...string) {
	u.mu.Lock()
	for _, name := range names {
		if held := u.held[name]; len(held) > 0 {
			close(held[0])
			u.held[name] = held[1:]
		}
	}
	u.mu.Unlock()
	synctest.Wait()
}

func (u *heldUsage) count(name string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.begun[name]
}

var errSignedOut = fmt.Errorf("read usage: %w", claudecode.ErrSignInRequired)

func TestClaudeUsageCacheReadsOnceMoreForRequestsThatJoinedAReadWithoutASubscription(t *testing.T) {
	errAPIKey := fmt.Errorf("read usage: %w", claudecode.ErrNotSubscribed)
	for name, test := range map[string]struct {
		err     error
		signsIn bool
	}{
		"signed in meanwhile":               {errSignedOut, true},
		"still signed out":                  {errSignedOut, false},
		"API key to subscription meanwhile": {errAPIKey, true},
		"still on an API key":               {errAPIKey, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				usage := newHeldUsage(test.err)
				cache := New(t.Context(), usage.fetch, formatTestUsage, time.Now)
				names := []string{"default", "work"}
				cache.Accounts(t.Context(), names, false, false)
				synctest.Wait()
				if test.signsIn {
					usage.signIn()
				}
				answers := make(chan Read, 12)
				for i := range cap(answers) {
					go func() {
						if i%2 == 0 {
							answers <- cache.Usage(t.Context(), "work", i%4 == 0)
						} else {
							answers <- cache.Accounts(t.Context(), names, true, false)[1]
						}
					}()
				}
				synctest.Wait()
				usage.finish(names...)
				if n := len(answers); n != 0 {
					t.Fatalf("%d of %d requests took the answer of a read begun before them", n, cap(answers))
				}
				usage.finish(names...)
				if n := len(answers); n != cap(answers) {
					t.Fatalf("%d of %d requests were answered after one more read", n, cap(answers))
				}
				wrong := 0
				for range cap(answers) {
					if got := <-answers; got.Account.Refreshing || errors.Is(got.Err, test.err) == test.signsIn {
						wrong++
					}
				}
				if wrong != 0 {
					t.Errorf("%d of %d answers did not match the account's sign-in", wrong, cap(answers))
				}
				for _, account := range names {
					if n := usage.count(account); n != 2 {
						t.Errorf("%s was read %d times, want the joined read and one more", account, n)
					}
				}
			})
		})
	}
}

func TestClaudeUsageCacheReadsOnceMoreForARefreshThatJoinedASignedOutRead(t *testing.T) {
	for name, test := range map[string]struct {
		signsIn   bool
		refreshes int
	}{
		"signed in meanwhile":           {true, 1},
		"still signed out":              {false, 1},
		"pressed again before it ended": {false, 3},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				usage := newHeldUsage(errSignedOut)
				cache := New(t.Context(), usage.fetch, formatTestUsage, time.Now)
				panel := func(refresh bool) Read { return cache.Accounts(t.Context(), []string{"work"}, false, refresh)[0] }
				panel(false)
				synctest.Wait()
				if test.signsIn {
					usage.signIn()
				}
				for range test.refreshes {
					panel(true)
				}
				usage.finish("work")
				if row := panel(false); !row.Account.Refreshing || row.Err != nil || row.Account.SignInRequired || row.Account.FetchedAt != nil {
					t.Errorf("before the refresh was answered, the row was %+v", row)
				}
				usage.finish("work")
				if row := panel(false); row.Account.Refreshing || errors.Is(row.Err, claudecode.ErrSignInRequired) == test.signsIn {
					t.Errorf("signed in = %v, but the row settled on %+v", test.signsIn, row)
				}
				if n := usage.count("work"); n != 2 {
					t.Errorf("read %d times, want the joined read and one more", n)
				}
			})
		})
	}
}

func TestClaudeUsageCacheAnswersRequestsWaitingOnReadsThatRefreshesJoined(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := newHeldUsage(errSignedOut)
		cache := New(t.Context(), usage.fetch, formatTestUsage, time.Now)
		names := []string{"work"}
		first, joined := make(chan Read, 1), make(chan Read, 1)
		go func() { first <- cache.Usage(t.Context(), "work", false) }()
		synctest.Wait()
		go func() { joined <- cache.Usage(t.Context(), "work", false) }()
		synctest.Wait()
		cache.Accounts(t.Context(), names, false, true)
		usage.finish("work")
		if len(first) != 1 || len(joined) != 0 {
			t.Fatalf("after the first read, answered the request that began it = %v and the one that joined it = %v", len(first) == 1, len(joined) == 1)
		}
		cache.Accounts(t.Context(), names, false, true)
		usage.finish("work")
		if len(joined) != 1 {
			t.Fatal("the request that joined the first read did not take the second's answer")
		}
		for _, got := range []Read{<-first, <-joined} {
			if !errors.Is(got.Err, claudecode.ErrSignInRequired) {
				t.Errorf("a request to an account still signed out was answered %+v", got)
			}
		}
		usage.finish("work")
		if n := usage.count("work"); n != 3 {
			t.Errorf("read %d times, want the first read and one more for each refresh", n)
		}
	})
}

func TestClaudeUsageCacheReadsNoMoreForARefreshOfAForgottenAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := newHeldUsage(errSignedOut)
		cache := New(t.Context(), usage.fetch, formatTestUsage, time.Now)
		cache.Accounts(t.Context(), []string{"work"}, false, false)
		cache.Accounts(t.Context(), []string{"work"}, false, true)
		synctest.Wait()
		cache.Forget("work")
		usage.finish("work")
		if n := usage.count("work"); n != 1 {
			t.Errorf("read %d times, want no more once the account was forgotten", n)
		}
	})
}

func TestClaudeUsageCacheTakesTheNextReadThatEndedWhileARequestWaitedOnAnotherAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := newHeldUsage(errSignedOut)
		cache := New(t.Context(), usage.fetch, formatTestUsage, time.Now)
		names := []string{"default", "work"}
		cache.Accounts(t.Context(), names, false, false)
		synctest.Wait()
		answers := make(chan []Read, 1)
		go func() { answers <- cache.Accounts(t.Context(), names, true, false) }()
		go cache.Usage(t.Context(), "work", false)
		synctest.Wait()
		usage.finish("work")
		usage.finish("work")
		usage.finish("default")
		usage.finish("default")
		if got := <-answers; !errors.Is(got[0].Err, claudecode.ErrSignInRequired) || !errors.Is(got[1].Err, claudecode.ErrSignInRequired) {
			t.Errorf("accounts still signed out were answered %+v", got)
		}
		if n := usage.count("work"); n != 2 {
			t.Errorf("read %d times, want the joined read and the one more another request asked for", n)
		}
	})
}

func TestClaudeUsageCacheFollowsAnAccountForgottenDuringAJoinedRead(t *testing.T) {
	for name, asked := range map[string]bool{"no later request": false, "a later request reading it": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				usage := newHeldUsage(errSignedOut)
				cache := New(t.Context(), usage.fetch, formatTestUsage, time.Now)
				cache.Accounts(t.Context(), []string{"work"}, false, false)
				synctest.Wait()
				usage.signIn()
				answer := make(chan Read, 1)
				go func() { answer <- cache.Usage(t.Context(), "work", false) }()
				synctest.Wait()
				cache.Forget("work")
				if asked {
					cache.Accounts(t.Context(), []string{"work"}, false, false)
				}
				synctest.Wait()
				usage.finish("work")
				usage.finish("work")
				if got := <-answer; got.Err != nil || weekly(got) != 7 {
					t.Errorf("a request from after the sign-in was answered %+v", got)
				}
				if n := usage.count("work"); n != 2 {
					t.Errorf("read %d times, want the joined read and one more", n)
				}
				if kept := cache.Accounts(t.Context(), []string{"work"}, false, false)[0]; weekly(kept) != 7 || kept.Account.Refreshing {
					t.Errorf("the answer was not kept for the next request: %+v", kept)
				}
			})
		})
	}
}

func TestClaudeUsageCacheAnswersACallerThatLeavesAtOnce(t *testing.T) {
	for name, wantReads := range map[string]int{"during the joined reads": 1, "during the next reads": 2} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				usage := newHeldUsage(errSignedOut)
				cache := New(t.Context(), usage.fetch, formatTestUsage, time.Now)
				names := []string{"default", "work"}
				cache.Accounts(t.Context(), names, false, false)
				synctest.Wait()
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				answers := make(chan []Read, 1)
				go func() { answers <- cache.Accounts(ctx, names, true, false) }()
				synctest.Wait()
				usage.finish("work")
				if wantReads == 2 {
					usage.finish("default")
				}
				leave()
				synctest.Wait()
				if len(answers) != 1 {
					t.Error("a caller that left kept waiting")
				}
				if n := usage.count("work"); n != wantReads {
					t.Errorf("read %d times, want %d", n, wantReads)
				}
				usage.finish(names...)
			})
		})
	}
}

func TestClaudeUsageCacheReadsOnceForRequestsThatJoinedAnotherFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := newHeldUsage(claudecode.ErrTimedOut)
		cache := New(t.Context(), usage.fetch, formatTestUsage, time.Now)
		cache.Accounts(t.Context(), []string{"work"}, false, false)
		synctest.Wait()
		answer := make(chan Read, 1)
		go func() { answer <- cache.Usage(t.Context(), "work", false) }()
		synctest.Wait()
		usage.finish("work")
		if n := usage.count("work"); n != 1 {
			t.Errorf("read %d times, want the joined read alone", n)
		}
		usage.finish("work")
		if got := <-answer; !errors.Is(got.Err, claudecode.ErrTimedOut) {
			t.Errorf("answered %+v, want the failure", got)
		}
	})
}
