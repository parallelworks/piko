package piko

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaudeTurnLearnsUnknownContextWindowOnce(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	lookups := filepath.Join(t.TempDir(), "lookups")
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
	t.Setenv("PW_CLAUDE_CONTEXT_LOG", lookups)
	require.Zero(t, a.platformContextWindow())

	_, err := a.RunTurn(t.Context(), "inspect")
	require.NoError(t, err)
	require.EqualValues(t, 1_000_000, a.platformContextWindow())
	require.Contains(t, a.usage.StatusLine(), "/1.0M ctx")
	_, err = a.RunTurn(t.Context(), "inspect again")
	require.NoError(t, err)
	log, err := os.ReadFile(lookups)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(log), "\n"), "Claude Code was asked again for a window it already reported")
	require.True(t, strings.HasSuffix(strings.TrimSpace(string(log)), " sonnet"), "lookup did not ask about the selected model: %q", log)

	next := NewAgent(AgentConfig{Model: "claude-code/sonnet", ClaudeAccount: "work", Workspace: t.TempDir()})
	t.Cleanup(func() { next.Close(t.Context()) })
	require.EqualValues(t, 1_000_000, next.platformContextWindow(), "a new session did not reuse the window Claude Code reported")
}

func TestClaudeContextWindowSurvivesPlatformCatalogAndFollowsAccount(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
	a.resolveClaudeContextWindow(t.Context())
	require.EqualValues(t, 1_000_000, a.platformContextWindow())

	a.SetModelCatalog([]parallelworks.ModelEntry{{ID: "o:p/native", ContextWindow: new(int64(300_000))}})
	require.EqualValues(t, 1_000_000, a.platformContextWindow(), "a platform catalog refresh dropped the Claude model's window")
	a.SetModel("o:p/native")
	require.EqualValues(t, 300_000, a.platformContextWindow())
	a.SetModel("claude-code/sonnet")
	require.EqualValues(t, 1_000_000, a.platformContextWindow())

	_, err := claudecode.CreateAccountConfig(t.Context(), "personal")
	require.NoError(t, err)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "200000")
	a.changeTurnSettings(serverapi.SessionSettingsPatch{ClaudeAccount: new("personal")})
	require.Zero(t, a.platformContextWindow())
	a.resolveClaudeContextWindow(t.Context())
	require.EqualValues(t, 200_000, a.platformContextWindow())
	a.changeTurnSettings(serverapi.SessionSettingsPatch{ClaudeAccount: new("work")})
	require.EqualValues(t, 1_000_000, a.platformContextWindow(), "switching back did not restore the account's reported window")
}

func TestClaudeContextLookupFailureIsNotRetriedEveryTurn(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	processes := filepath.Join(t.TempDir(), "metadata")
	t.Setenv("PW_CLAUDE_MODELS_COUNT", processes)
	a.resolveClaudeContextWindow(t.Context())
	a.resolveClaudeContextWindow(t.Context())
	require.Zero(t, a.platformContextWindow())
	data, err := os.ReadFile(processes)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(data), "fetch"))
}

// signOutClaudeAccount signs the stand-in's account out until the returned function signs it in.
func signOutClaudeAccount(t *testing.T, account string) (signIn func()) {
	t.Helper()
	marker, err := appdirs.ConfigPath("claude-code", "accounts", account, "signed-out")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(marker, nil, 0o600))
	return func() { require.NoError(t, os.Remove(marker)) }
}

// logClaudeSignInChecks counts the sign-in checks run from here on.
func logClaudeSignInChecks(t *testing.T) (runs func() int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "runs")
	t.Setenv("PW_CLAUDE_PROFILE_LOG", path)
	return func() int {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		return strings.Count(string(data), `"args":["auth","status"]`)
	}
}

// holdClaudeSignInChecks keeps each sign-in check from answering with what it read until release.
func holdClaudeSignInChecks(t *testing.T) (awaitCheck, release func()) {
	t.Helper()
	gate := t.TempDir()
	t.Setenv("PW_CLAUDE_AUTH_GATE", gate)
	return func() {
			testwait.For(t, "a sign-in check to read the account", func() bool { _, err := os.Stat(filepath.Join(gate, "started")); return err == nil })
		}, func() {
			require.NoError(t, os.WriteFile(filepath.Join(gate, "release"), nil, 0o600))
		}
}

// waitWatch is a request's context that reports when the request first waits on it.
type waitWatch struct {
	context.Context
	waits func()
}

func (w waitWatch) Done() <-chan struct{} {
	w.waits()
	return w.Context.Done()
}

func TestClaudeTurnWithoutASubscriptionLeavesTheContextWindowToTheNextTurn(t *testing.T) {
	for name, signOut := range map[string]func(*testing.T) (signIn func()){
		"signed out": func(t *testing.T) func() { return signOutClaudeAccount(t, "work") },
		"signed in with an API key": func(t *testing.T) func() {
			t.Setenv("PW_CLAUDE_AUTH_METHOD", "api_key")
			return func() { t.Setenv("PW_CLAUDE_AUTH_METHOD", "") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
			signIn := signOut(t)
			_, err := a.RunTurn(t.Context(), "inspect")
			require.ErrorIs(t, err, claudecode.ErrNotSubscribed)
			require.Zero(t, a.platformContextWindow())

			signIn()
			_, err = a.RunTurn(t.Context(), "inspect again")
			require.NoError(t, err)
			require.EqualValues(t, 1_000_000, a.platformContextWindow(), "the first signed-in turn ran without the model's window")
		})
	}
}

func TestClaudeSignInCheckThatOutlastsTheContextLookupLimitIsNotTheOneTry(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
	signIn := signOutClaudeAccount(t, "work")
	limit := claudeContextLookupTimeout
	t.Cleanup(func() { claudeContextLookupTimeout = limit })
	claudeContextLookupTimeout = 0
	a.resolveClaudeContextWindow(t.Context())
	require.Zero(t, a.platformContextWindow())

	claudeContextLookupTimeout = limit
	signIn()
	a.resolveClaudeContextWindow(t.Context())
	require.EqualValues(t, 1_000_000, a.platformContextWindow(), "a sign-in check slower than the limit used up the only lookup")
}

// claudeSignInCheckLimit is when a sign-in check gives up on Claude Code.
const claudeSignInCheckLimit = 15 * time.Second

// stallClaudeSignInChecks holds each sign-in check just past its limit or until answer: released as the limit ends, it could still pass. It holds the policy request a check makes ahead of its process, which would stop synctest's clock, and answers a turn's own at once.
func stallClaudeSignInChecks(a *Agent) (begun *atomic.Int32, answer func()) {
	begun = new(atomic.Int32)
	answered := make(chan struct{})
	a.clientMu.Lock()
	defer a.clientMu.Unlock()
	a.client = parallelworks.NewClient("https://example.test", parallelworks.WithHTTPClient(&http.Client{
		Transport: streamRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if bytes.Contains(debug.Stack(), []byte("claudecode.subscriptionStatus(")) {
				begun.Add(1)
				select {
				case <-answered:
				case <-time.After(claudeSignInCheckLimit + time.Nanosecond):
				}
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"settings":{}}`)), Request: req}, nil
		}),
	}))
	return begun, func() { close(answered) }
}

func TestClaudeTurnWaitsOutOneStalledSignInCheck(t *testing.T) {
	const sonnet = "claude-code/sonnet"
	type rig struct {
		*Agent
		cfg claudecode.Config
	}
	check := func(t *testing.T, r rig) { _ = claudecode.CheckSubscription(t.Context(), r.cfg) }
	for name, test := range map[string]struct {
		model   string
		earlier func(t *testing.T, r rig) // what goes on before the turn starts
		want    time.Duration
	}{
		"its own":                           {sonnet, func(*testing.T, rig) {}, claudeSignInCheckLimit},
		"its own, on Claude Code's default": {claudeCodeDefaultModel, func(*testing.T, rig) {}, claudeSignInCheckLimit},
		"another request's": {sonnet, func(t *testing.T, r rig) {
			go check(t, r)
			synctest.Sleep(5 * time.Second)
		}, claudeSignInCheckLimit - 5*time.Second},
		"another request's, just begun": {sonnet, func(t *testing.T, r rig) {
			go check(t, r)
			synctest.Sleep(500 * time.Millisecond)
		}, claudeSignInCheckLimit - 500*time.Millisecond},
		"an interrupted turn's": {sonnet, func(t *testing.T, r rig) {
			ctx, interrupt := context.WithTimeout(t.Context(), 5*time.Second)
			defer interrupt()
			_, err := r.RunTurn(ctx, "inspect")
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		}, claudeSignInCheckLimit - 5*time.Second},
		"the session's opening": {sonnet, func(t *testing.T, r rig) {
			go r.resolveClaudeContextWindow(t.Context())
			synctest.Sleep(time.Second)
		}, claudeSignInCheckLimit - time.Second},
		"another request's, which the session's opening joined": {sonnet, func(t *testing.T, r rig) {
			go check(t, r)
			synctest.Sleep(5 * time.Second)
			go r.resolveClaudeContextWindow(t.Context())
			synctest.Wait()
		}, claudeSignInCheckLimit - 5*time.Second},
		"a model list's, on Claude Code's default": {claudeCodeDefaultModel, func(t *testing.T, r rig) {
			go func() { _, _ = r.claudeModels.forAccount("work").loadConfig(t.Context(), true, r.cfg) }()
			synctest.Sleep(5 * time.Second)
		}, claudeSignInCheckLimit - 5*time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			a.SetModel(test.model)
			t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
			synctest.Test(t, func(t *testing.T) {
				begun, _ := stallClaudeSignInChecks(a)
				cfg, err := claudeAccountConfig(a.currentClient(), "work")
				require.NoError(t, err)
				for turn := range 2 {
					test.earlier(t, rig{a, cfg})
					start := time.Now()
					_, err := a.RunTurn(t.Context(), "inspect")
					require.ErrorIs(t, err, claudecode.ErrTimedOut)
					assert.Equal(t, test.want, time.Since(start).Round(time.Millisecond), "turn %d", turn+1)
					assert.EqualValues(t, turn+1, begun.Load(), "checks by turn %d", turn+1)
					synctest.Sleep(claudeSignInCheckLimit)
				}
			})
			// On the real clock, which ends a model list's process even where interrupts are ignored, as in a script's background job.
			begun, answer := stallClaudeSignInChecks(a)
			answer()
			_, err := a.RunTurn(t.Context(), "inspect again")
			require.NoError(t, err)
			assert.EqualValues(t, 1, begun.Load(), "a turn after the stalled ones did not ask Claude Code again")
			assert.EqualValues(t, 1_000_000, a.platformContextWindow(), "a stalled sign-in check used up the only lookup")
		})
	}
}

func TestClaudeTurnGoesOnAfterAStalledSignInCheckOfAnAccountLastSeenSignedIn(t *testing.T) {
	for name, test := range map[string]struct {
		model    string
		lists    bool // whether another request is 5 seconds into listing the account's models
		want     time.Duration
		wantName string
	}{
		"its own": {"claude-code/sonnet", false, claudeSignInCheckLimit, "claude-code/sonnet"},
		"another's model list's, on Claude Code's default": {claudeCodeDefaultModel, true, claudeSignInCheckLimit - 5*time.Second, "claude-code/opus"},
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			a.SetModel(test.model)
			t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
			t.Setenv("PW_CLAUDE_COMPLETION_ERROR", "failed")
			synctest.Test(t, func(t *testing.T) {
				_, answer := stallClaudeSignInChecks(a)
				answer()
				cfg, err := claudeAccountConfig(a.currentClient(), "work")
				require.NoError(t, err)
				// The request's check passes, and its failure has the next one check again.
				require.Error(t, claudecode.Complete(t.Context(), cfg, "helper request", func(claudecode.Event) error { return nil }))

				begun, answer := stallClaudeSignInChecks(a)
				if test.lists {
					cfg, err := claudeAccountConfig(a.currentClient(), "work")
					require.NoError(t, err)
					cache, fetch := a.claudeModels.forAccount("work"), &claudeModelFetch{done: make(chan struct{}), recommended: "claude-code/opus"}
					cache.fetch = fetch
					go func() {
						// The stalled check passes the account, so the list says nothing of it.
						assert.NoError(t, claudecode.CheckSubscription(t.Context(), cfg))
						cache.mu.Lock()
						defer cache.mu.Unlock()
						// Kept as load keeps a list, so a turn that comes later starts none of its own. Where interrupts are ignored, as in a script's background job, only a timer ends that list's process, and synctest's clock stands still until it ends.
						cache.recommended, cache.expires, cache.fetch = fetch.recommended, time.Now().Add(5*time.Minute), nil
						close(fetch.done)
					}()
					synctest.Sleep(5 * time.Second)
				}
				start := time.Now()
				_, err = a.RunTurn(t.Context(), "inspect")
				require.NoError(t, err)
				// Closing the turn's hook server takes a millisecond more whenever its last connection isn't idle yet.
				assert.Equal(t, test.want, time.Since(start).Round(time.Second))
				assert.EqualValues(t, 1, begun.Load())
				assert.Equal(t, test.wantName, a.Model())
				assert.Zero(t, a.platformContextWindow(), "the lookup went on without the check")
				answer()
				_, err = a.RunTurn(t.Context(), "inspect again")
				require.NoError(t, err)
				assert.EqualValues(t, 1_000_000, a.platformContextWindow(), "a stalled sign-in check used up the only lookup")
			})
		})
	}
}

func TestASubagentsTurnAsksAgainAfterASignInCheckStalledItsParents(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	child := a.newChildAgent(a, childSpec{taskId: "task-1", model: "claude-code/sonnet", workspace: t.TempDir(), mode: permissions.ModeReadOnly})
	t.Cleanup(func() { require.NoError(t, child.Close(t.Context())) })
	synctest.Test(t, func(t *testing.T) {
		begun, _ := stallClaudeSignInChecks(child)
		cfg, err := claudeAccountConfig(child.currentClient(), "work")
		require.NoError(t, err)
		parents := claudecode.WaitOnceForSignIn(t.Context())
		require.ErrorIs(t, claudecode.CheckSubscription(parents, cfg), claudecode.ErrTimedOut)
		start := time.Now()
		_, err = child.RunTurn(parents, "inspect")
		require.ErrorIs(t, err, claudecode.ErrTimedOut)
		assert.Equal(t, claudeSignInCheckLimit, time.Since(start).Round(time.Millisecond))
		assert.EqualValues(t, 2, begun.Load(), "the subagent took its parent's stalled check for its own")
	})
}

func TestClaudeContextLookupFollowsAnAccountPickedDuringItsSignInCheck(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	_, err := claudecode.CreateAccountConfig(t.Context(), "personal")
	require.NoError(t, err)
	lookups := filepath.Join(t.TempDir(), "lookups")
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
	t.Setenv("PW_CLAUDE_CONTEXT_LOG", lookups)
	awaitCheck, release := holdClaudeSignInChecks(t)
	var lookup sync.WaitGroup
	lookup.Go(func() { a.resolveClaudeContextWindow(t.Context()) })
	awaitCheck()
	a.changeTurnSettings(serverapi.SessionSettingsPatch{ClaudeAccount: new("personal")})
	release()
	lookup.Wait()
	require.EqualValues(t, 1_000_000, a.platformContextWindow(), "the lookup went on for the account left behind")
	log, err := os.ReadFile(lookups)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(log), "\n"))
	require.Contains(t, string(log), filepath.Join("accounts", "personal"))
}

func TestClaudeContextLookupChecksTheSignInAgainBeforeItTakesTheTry(t *testing.T) {
	// Each case has a request pass its sign-in check, and then has that pass no longer count and the next check stall.
	for name, pass := range map[string]func(t *testing.T, a *Agent, request func()) (begun *atomic.Int32, answer func()){
		"another request failed while it waited on a lookup": func(t *testing.T, a *Agent, request func()) (*atomic.Int32, func()) {
			_, answer := stallClaudeSignInChecks(a)
			answer()
			cfg, err := claudeAccountConfig(a.currentClient(), "work")
			require.NoError(t, err)
			require.NoError(t, claudecode.CheckSubscription(t.Context(), cfg))
			running := func(lookup chan struct{}) {
				a.modelMetadataMu.Lock()
				defer a.modelMetadataMu.Unlock()
				a.claudeContextLookup = lookup
			}
			ended := make(chan struct{})
			running(ended)
			go request()
			synctest.Wait()
			require.Error(t, claudecode.Complete(t.Context(), cfg, "helper request", func(claudecode.Event) error { return nil }))
			begun, answer := stallClaudeSignInChecks(a)
			running(nil)
			close(ended)
			return begun, answer
		},
		"another account was picked": func(_ *testing.T, a *Agent, request func()) (*atomic.Int32, func()) {
			_, answerFirst := stallClaudeSignInChecks(a)
			go request()
			synctest.Wait()
			a.changeTurnSettings(serverapi.SessionSettingsPatch{ClaudeAccount: new("personal")})
			begun, answer := stallClaudeSignInChecks(a)
			answerFirst()
			return begun, answer
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			_, err := claudecode.CreateAccountConfig(t.Context(), "personal")
			require.NoError(t, err)
			t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
			t.Setenv("PW_CLAUDE_COMPLETION_ERROR", "failed")
			synctest.Test(t, func(t *testing.T) {
				begun, answer := pass(t, a, func() { a.resolveClaudeContextWindow(t.Context()) })
				synctest.Sleep(2 * claudeSignInCheckLimit)
				require.EqualValues(t, 1, begun.Load(), "the request did not meet the stalled check")
				require.Zero(t, a.platformContextWindow())
				answer()
				a.resolveClaudeContextWindow(t.Context())
				require.EqualValues(t, 1_000_000, a.platformContextWindow(), "a stalled sign-in check used up the only lookup")
			})
		})
	}
}

func TestClaudeContextLookupCutShortIsTriedAgain(t *testing.T) {
	for name, cut := range map[string]func(t *testing.T, cfg claudecode.Config, interrupt func()) (mend func()){
		"by its caller": func(_ *testing.T, _ claudecode.Config, interrupt func()) func() {
			interrupt()
			return func() {}
		},
		"by a sign-out": func(t *testing.T, cfg claudecode.Config, _ func()) func() {
			// A failed request has the lookup check the sign-in once more.
			require.Error(t, claudecode.Complete(t.Context(), cfg, "helper request", func(claudecode.Event) error { return nil }))
			return signOutClaudeAccount(t, "work")
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
			t.Setenv("PW_CLAUDE_COMPLETION_ERROR", "failed")
			cfg, err := claudeAccountConfig(a.currentClient(), "work")
			require.NoError(t, err)
			require.NoError(t, claudecode.CheckSubscription(t.Context(), cfg))
			ctx, interrupt := context.WithCancel(t.Context())
			defer interrupt()
			// The account has passed its check, so the lookup is the first to wait on the request's context.
			var mend func()
			a.resolveClaudeContextWindow(waitWatch{ctx, sync.OnceFunc(func() { mend = cut(t, cfg, interrupt) })})
			require.NotNil(t, mend, "no lookup began")
			require.Zero(t, a.platformContextWindow())
			mend()
			a.resolveClaudeContextWindow(t.Context())
			require.EqualValues(t, 1_000_000, a.platformContextWindow(), "a lookup cut short used up the only one")
		})
	}
}

func TestSessionNamingAsksAgainAfterASignInCheckStalledItsTurn(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	t.Setenv("PW_CLAUDE_COMPLETION_REPLY", "Preview window")
	a.labelMu.Lock()
	a.autoNameAttempted = false
	a.labelMu.Unlock()
	synctest.Test(t, func(t *testing.T) {
		_, answer := stallClaudeSignInChecks(a)
		_, err := a.RunTurn(t.Context(), signedOutPrompt)
		require.ErrorIs(t, err, claudecode.ErrTimedOut)
		synctest.Sleep(autoNameTimeout)
		answer()
		a.naming.Wait()
		a.stopNaming(t.Context()) // or the agent's close would, outside the bubble
		assert.Equal(t, "Preview window", autoNameOf(a), "naming took the turn's stalled check for its own")
	})
}

func TestClaudeContextLookupJoinsASlowSignInCheck(t *testing.T) {
	for name, test := range map[string]struct {
		lastSignedIn       bool
		lookupAt, answerAt time.Duration // since the check began, which gives up at claudeSignInCheckLimit
		first              int64         // the window the lookup finds
	}{
		"answered during the wait":                       {false, 0, claudeSignInCheckLimit - 2*time.Second, 1_000_000},
		"given up on during the wait":                    {false, 5 * time.Second, 2*claudeSignInCheckLimit + time.Second, 0},
		"given up on for an account last seen signed in": {true, 5 * time.Second, 2*claudeSignInCheckLimit + time.Second, 0},
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
			t.Setenv("PW_CLAUDE_COMPLETION_ERROR", "failed")
			cfg, err := claudeAccountConfig(a.currentClient(), "work")
			require.NoError(t, err)
			if test.lastSignedIn {
				// A failed request has the next one check the sign-in again.
				require.Error(t, claudecode.Complete(t.Context(), cfg, "helper request", func(claudecode.Event) error { return nil }))
			}
			synctest.Test(t, func(t *testing.T) {
				_, answer := stallClaudeSignInChecks(a)
				time.AfterFunc(test.answerAt, answer)
				cfg, err := claudeAccountConfig(a.currentClient(), "work")
				require.NoError(t, err)
				go func() { _ = claudecode.CheckSubscription(t.Context(), cfg) }()
				synctest.Sleep(test.lookupAt)
				a.resolveClaudeContextWindow(t.Context())
				assert.Equal(t, test.first, a.platformContextWindow())
				synctest.Sleep(2 * claudeSignInCheckLimit)
				a.resolveClaudeContextWindow(t.Context())
				assert.EqualValues(t, 1_000_000, a.platformContextWindow(), "a check that gave up during the lookup used up the only one")
			})
		})
	}
}

func TestClaudeContextLookupThatPanicsDoesNotHoldUpLaterRequests(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	cfg, err := claudeAccountConfig(a.currentClient(), "work")
	require.NoError(t, err)
	// The panic needs the lookup's own goroutine, and a sign-in check runs on another.
	require.NoError(t, claudecode.CheckSubscription(t.Context(), cfg))
	a.clientMu.Lock()
	a.client = parallelworks.NewClient("https://example.test", parallelworks.WithHTTPClient(&http.Client{
		Transport: streamRoundTripperFunc(func(*http.Request) (*http.Response, error) { panic("lookup") }),
	}))
	a.clientMu.Unlock()
	require.PanicsWithValue(t, "lookup", func() { a.resolveClaudeContextWindow(t.Context()) })

	ctx, stopWaiting := context.WithCancel(t.Context())
	defer stopWaiting()
	a.resolveClaudeContextWindow(waitWatch{ctx, func() {
		t.Error("a later request waited on the lookup that panicked")
		stopWaiting()
	}})
}

func TestClaudeContextLookupsWaitingOnASignedOutOneShareTheNext(t *testing.T) {
	for name, signsIn := range map[string]bool{"signed in meanwhile": true, "still signed out": false} {
		t.Run(name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
			checks := logClaudeSignInChecks(t)
			awaitCheck, release := holdClaudeSignInChecks(t)
			signIn := signOutClaudeAccount(t, "work")
			var requests, waiting sync.WaitGroup
			requests.Go(func() { a.resolveClaudeContextWindow(t.Context()) })
			awaitCheck()
			if signsIn {
				signIn()
			}
			windows := make([]int64, 8)
			for i := range windows {
				waiting.Add(1)
				requests.Go(func() {
					a.resolveClaudeContextWindow(waitWatch{t.Context(), sync.OnceFunc(waiting.Done)})
					windows[i] = a.platformContextWindow()
				})
			}
			waiting.Wait()
			release()
			requests.Wait()
			want := int64(0)
			if signsIn {
				want = 1_000_000
			}
			for _, window := range windows {
				require.Equal(t, want, window)
			}
			require.Equal(t, 2, checks(), "the waiting requests did not share one new lookup")

			if !signsIn {
				signIn()
				a.resolveClaudeContextWindow(t.Context())
				require.EqualValues(t, 1_000_000, a.platformContextWindow(), "a request after the sign-in kept the signed-out answer")
			}
		})
	}
}

func TestClaudeContextLookupEndedByItsCallerIsTriedAgain(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
	awaitCheck, release := holdClaudeSignInChecks(t)
	ctx, cancel := context.WithCancel(t.Context())
	var interrupted sync.WaitGroup
	interrupted.Go(func() { a.resolveClaudeContextWindow(ctx) })
	awaitCheck()
	cancel()
	interrupted.Wait()
	require.Zero(t, a.platformContextWindow())

	release()
	a.resolveClaudeContextWindow(t.Context())
	require.EqualValues(t, 1_000_000, a.platformContextWindow(), "an interrupted turn left the session without the model's window")
}

func TestClaudeContextLookupRespectsClaudePolicy(t *testing.T) {
	for _, source := range []string{"organization", "local"} {
		t.Run(source, func(t *testing.T) {
			rig := newClientTestRig(t)
			installClaudeTestBinary(t)
			processes := filepath.Join(t.TempDir(), "metadata")
			t.Setenv("PW_CLAUDE_MODELS_COUNT", processes)
			t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
			a := NewAgent(AgentConfig{Client: rig.sdk, Model: "claude-code/sonnet", Workspace: rig.ws})
			suppressAutoName(a)
			t.Cleanup(func() { a.Close(t.Context()) })
			if source == "organization" {
				rig.claudeDisabled.Store(true)
			} else {
				path, err := settings.FilePath()
				require.NoError(t, err)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, []byte(`{"disableClaudeCode":true}`), 0o600))
			}
			a.resolveClaudeContextWindow(t.Context())
			require.NoFileExists(t, processes)
			require.Zero(t, a.platformContextWindow())
		})
	}
}

func TestClaudeResultWindowIsReusedByLaterSessions(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	var event claudecode.Event
	require.NoError(t, json.Unmarshal([]byte(`{"type":"result","modelUsage":{"sonnet":{"contextWindow":200000}}}`), &event))
	usage := claudeExchangeUsage{account: a.ClaudeAccount()}
	usage.observe(a, event)
	usage.finish(t.Context(), a, a.Model(), claudecode.Config{})

	next := NewAgent(AgentConfig{Model: a.Model(), ClaudeAccount: "work", Workspace: t.TempDir()})
	t.Cleanup(func() { next.Close(t.Context()) })
	require.EqualValues(t, 200_000, next.platformContextWindow())
}

func TestClaudeSessionReportsItsContextWindowBeforeAnyTurn(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet"}, false, false)
	require.NoError(t, err)
	testwait.For(t, "the opened session to report Claude's window", func() bool { return ls.agent.platformContextWindow() == 1_000_000 })
	require.Contains(t, ls.maybeEmitState().UsageStatusLine, "/1.0M ctx")

	runner := rig.runner(t, ls.id)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "200000")
	runner.SetModel("claude-code/opus")
	testwait.For(t, "a model picked in the picker to report its window", func() bool { return ls.agent.platformContextWindow() == 200_000 })

	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "400000")
	_, err = runner.HandleSlashCommand(t.Context(), "model", "haiku")
	require.NoError(t, err)
	testwait.For(t, "a model typed with /model to report its window", func() bool { return ls.agent.platformContextWindow() == 400_000 })

	startTestTurn(ls)
	runner.SetModel("claude-code/claude-opus-5")
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "500000")
	ls.finishTurn()
	testwait.For(t, "a model held for the turn's end to report its window", func() bool { return ls.agent.platformContextWindow() == 500_000 })
}

// A teardown waits for the Claude Code process the metadata load started: its
// cancel only interrupts it, and the CLI keeps writing its config directory
// while it unwinds.
func TestTeardownWaitsForTheMetadataQuery(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	gate, lookups := t.TempDir(), filepath.Join(t.TempDir(), "lookups")
	t.Setenv("PW_CLAUDE_METADATA_GATE", gate)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
	t.Setenv("PW_CLAUDE_CONTEXT_LOG", lookups)
	_, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet"}, false, false)
	require.NoError(t, err)
	testwait.For(t, "the metadata query to start", func() bool { _, err := os.Stat(filepath.Join(gate, "started")); return err == nil })

	down := make(chan struct{})
	go func() {
		rig.server.shutdownAll("other")
		close(down)
	}()
	testwait.For(t, "the teardown to interrupt the query", func() bool {
		_, err := os.Stat(filepath.Join(gate, "interrupted"))
		return err == nil
	})
	teardownReturned := func() bool {
		select {
		case <-down:
			return true
		default:
			return false
		}
	}
	testwait.Never(t, 200*time.Millisecond, "the teardown returned while its query was still running", teardownReturned)
	require.NoError(t, os.WriteFile(filepath.Join(gate, "release"), nil, 0600))
	testwait.For(t, "the teardown to return once the query was released", teardownReturned)
	answered, err := os.ReadFile(lookups)
	require.NoError(t, err, "the query did not answer before the teardown returned")
	require.Contains(t, string(answered), "sonnet")
}

func TestClaudeContextLookupWaitEndsWithTheTurn(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	require.Zero(t, a.platformContextWindow())
	cfg, err := claudeAccountConfig(a.currentClient(), "work")
	require.NoError(t, err)
	require.NoError(t, claudecode.CheckSubscription(t.Context(), cfg), "the turn waits on the lookup only once its account has passed")
	a.modelMetadataMu.Lock()
	a.claudeContextLookup = make(chan struct{})
	a.modelMetadataMu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	returned := make(chan struct{})
	go func() {
		a.resolveClaudeContextWindow(ctx)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("a canceled turn kept waiting for another window lookup")
	}
}

// skipModelMetadata marks a live session's model metadata loaded under its lock, which its background window lookup also writes.
func skipModelMetadata(a *Agent) {
	a.modelMetadataMu.Lock()
	a.modelMetadataLoaded = true
	a.modelMetadataMu.Unlock()
}
