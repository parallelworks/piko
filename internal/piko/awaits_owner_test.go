package piko

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/host/hosttest"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

const ada, grace = "user:ada@platform.test", "user:grace@platform.test"

// twoAccounts is a daemon on a computer that signs in to one account and then to another, each with its own model.
type twoAccounts struct {
	*clientTestRig
	account string
	models  map[string]*httptest.Server
	bodies  map[string]*[]string
}

func newTwoAccounts(t *testing.T) *twoAccounts {
	t.Helper()
	c := &twoAccounts{account: ada, models: map[string]*httptest.Server{}, bodies: map[string]*[]string{}}
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return c.account }
	t.Cleanup(func() { currentPlatformSubject = previous })
	for _, account := range []string{ada, grace} {
		handler, bodies := verdictHandler(`{"ok": false, "reason": "not yet"}`)
		c.models[account], c.bodies[account] = httptest.NewTestServer(t, handler), bodies
	}
	c.signIn(t, ada)
	model := c.models[ada]
	c.clientTestRig = newClientTestRigWithModel(t, model.URL, parallelworks.WithHTTPClient(model.Client()))
	c.server.newClient = c.client
	t.Cleanup(synctest.Wait)
	return c
}

func (c *twoAccounts) client() (*parallelworks.Client, error) {
	model := c.models[c.account]
	return parallelworks.NewClient(model.URL, parallelworks.WithHTTPClient(model.Client())), nil
}

// signIn is what /auth does to the computer's sign-in before the daemon hears of it.
func (c *twoAccounts) signIn(t *testing.T, account string) {
	t.Helper()
	c.account = account
	platform := &hosttest.Platform{URL: c.models[account].URL, HTTP: c.models[account].Client()}
	platform.Resolve(account)
	hosttest.UsePlatform(t, platform)
}

// asked counts the requests account's model answered; a read of a model's metadata costs nothing and has no body.
func (c *twoAccounts) asked(account string) int {
	return len(slices.DeleteFunc(slices.Clone(*c.bodies[account]), func(body string) bool { return body == "" }))
}

// update has another daemon take over with id unloaded, as an update does.
func (c *twoAccounts) update(t *testing.T, id string, change func(*unloadedSession)) unloadedSession {
	t.Helper()
	old := c.server
	record := old.get(id).unloadRecord()
	old.shutdownAll(reasonIdle)
	next := newAppServer(t.Context(), c.sdk, "test")
	next.newClient = c.client
	t.Cleanup(func() { next.shutdownAll(reasonOther) })
	if change != nil {
		change(&record)
	}
	require.True(t, next.rememberUnload(id, record))
	served := httptest.NewTestServer(t, next.handler())
	dial := served.Client().Transport.(*http.Transport).DialContext
	c.server, c.dial = next, func(ctx context.Context) (net.Conn, error) { return dial(ctx, "tcp", "daemon") }
	return record
}

// refuse sends id a message its account may not send, which loads the session all the same.
func (c *twoAccounts) refuse(t *testing.T, id string) *liveSession {
	t.Helper()
	_, err := newDaemonConn(c.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "look"})
	require.True(t, daemonErrStatus(err, http.StatusForbidden), "message = %v", err)
	ls := c.server.get(id)
	require.NotNil(t, ls)
	return ls
}

func (c *twoAccounts) auth(t *testing.T, id string) {
	t.Helper()
	_, err := newDaemonConn(c.dial).reauthenticate(t.Context(), id, "")
	require.NoError(t, err)
}

// letPass has d go by on synctest's clock, and lets what came due in it settle.
func letPass(d time.Duration) {
	time.Sleep(d) //nolint:forbidigo // synctest's fake clock: what comes due in d, or doesn't, is the test
	synctest.Wait()
}

func pausedNotices(ls *liveSession) (n int) {
	for _, item := range ls.agent.ConversationHistory() {
		if strings.HasPrefix(item.Text, "Paused: this session belongs to ada@platform.test") {
			n++
		}
	}
	return n
}

// What a session left unfinished goes on by itself once the session is loaded. Loaded on another account's sign-in it
// waits, as every turn would be paid for by that account, and goes on once its owner signs in.
func TestWhatASessionLeftUnfinishedWaitsForItsOwner(t *testing.T) {
	soon := func() handedOffLimitWait {
		return handedOffLimitWait{ResumeAt: time.Now().Add(time.Minute), Remote: true}
	}
	for name, tc := range map[string]struct {
		leave func(t *testing.T, ls *liveSession)
		moved func(*unloadedSession)
		// requests is what it asks the model once it goes on.
		requests int
	}{
		"nothing": {},
		"goal": {requests: 3, leave: func(t *testing.T, ls *liveSession) {
			_, _, err := ls.agent.setGoal("the tests pass")
			require.NoError(t, err)
		}},
		"scheduled prompt": {requests: 1, leave: func(t *testing.T, ls *liveSession) {
			_, err := ls.schedules.create("* * * * *", "check the build", false)
			require.NoError(t, err)
		}},
		"self-paced loop": {requests: 1, leave: func(t *testing.T, ls *liveSession) {
			_, err := ls.schedules.wakeup("check the build", time.Minute, false)
			require.NoError(t, err)
		}},
		"turn waiting at a usage limit": {requests: 1, moved: func(record *unloadedSession) { record.limitWait = new(soon()) }},
		// The task's own turn, and the session's on its result.
		"task waiting at a usage limit": {
			requests: 2,
			leave: func(t *testing.T, ls *liveSession) {
				_, err := ls.agent.runSubagentBlocking(t.Context(), SubagentRequest{ID: "task-1", Description: "check the build", Prompt: "check it", rootSessionId: ls.agent.sessionId})
				require.NoError(t, err)
			},
			moved: func(record *unloadedSession) {
				record.taskWaits = []handedOffTaskWait{{Task: "task-1", Description: "check the build", handedOffLimitWait: soon()}}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newTwoAccounts(t)
				id := c.newSession(t)
				ls := c.server.get(id)
				suppressAutoName(ls.agent)
				if tc.leave != nil {
					tc.leave(t, ls)
				}
				require.NoError(t, ls.agent.saveHeader())
				c.signIn(t, grace)
				left := c.update(t, id, tc.moved)
				before := c.asked(ada)

				ls = c.refuse(t, id)
				suppressAutoName(ls.agent)
				letPass(2 * time.Minute)
				// A handover that doesn't run gives a session its waits back.
				ls.keepHandedOffWaits()
				letPass(2 * time.Minute)
				require.Zero(t, c.asked(grace), "the session went on with another account's sign-in")
				require.Equal(t, before, c.asked(ada))
				require.Equal(t, min(tc.requests, 1), pausedNotices(ls))
				require.False(t, ls.agent.GoalStatus().Active)
				kept := ls.unloadRecord()
				require.Equal(t, left.limitWait, kept.limitWait, "the next daemon wouldn't have the wait")
				require.Len(t, kept.taskWaits, len(left.taskWaits))
				require.Equal(t, left.selfWake, kept.selfWake)

				c.signIn(t, ada)
				c.auth(t, id)
				letPass(2 * time.Minute)
				require.Equal(t, before+tc.requests, c.asked(ada), "the session didn't go on once for its owner")
				require.NotContains(t, strings.Join(*c.bodies[ada], ""), "(check the build) failed")
				require.Zero(t, c.asked(grace))
			})
		})
	}
}

func TestAGoalGoesOnForWhomeverMaySpendOnIt(t *testing.T) {
	for name, tc := range map[string]struct {
		goOn func(t *testing.T, c *twoAccounts, id string)
		// pays is whose model the goal goes on with.
		pays string
	}{
		"its owner, signed in from the session": {pays: ada, goOn: func(t *testing.T, c *twoAccounts, id string) {
			c.signIn(t, ada)
			c.auth(t, id)
		}},
		"its owner, signed in from another session": {pays: ada, goOn: func(t *testing.T, c *twoAccounts, id string) {
			other := c.newSession(t)
			c.signIn(t, ada)
			c.auth(t, other)
		}},
		"its owner, opening it again": {pays: ada, goOn: func(t *testing.T, c *twoAccounts, id string) {
			c.server.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
			require.Nil(t, c.server.get(id), "a session that waits stays loaded")
			c.signIn(t, ada)
			_, err := c.server.ensureLive(id, "", false)
			require.NoError(t, err)
		}},
		"its owner, by a credential for this session alone": {pays: ada, goOn: func(t *testing.T, c *twoAccounts, id string) {
			platform := &hosttest.Platform{URL: c.models[ada].URL, HTTP: c.models[ada].Client(), Pin: "PW_API_KEY"}
			platform.Resolve(grace)
			hosttest.UsePlatform(t, platform)
			_, err := newDaemonConn(c.dial).reauthenticate(t.Context(), id, ada)
			require.NoError(t, err)
			require.True(t, c.server.get(id).agent.HoldsOwnCredential())
		}},
		"the account /auth gives the session to": {pays: grace, goOn: func(t *testing.T, c *twoAccounts, id string) {
			c.auth(t, id)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newTwoAccounts(t)
				id := c.newSession(t)
				_, _, err := c.server.get(id).agent.setGoal("the tests pass")
				require.NoError(t, err)
				c.signIn(t, grace)
				c.update(t, id, nil)

				ls := c.refuse(t, id)
				synctest.Wait()
				status := ls.agent.GoalStatus()
				require.True(t, status.Paused && !status.Active && !status.Checking, "goal = %+v", status)
				require.Equal(t, serverapi.SessionStatusIdle, ls.status())
				letPass(2 * time.Minute)
				require.Equal(t, status.ElapsedMs, ls.agent.GoalStatus().ElapsedMs, "a goal that waits counts as working")

				tc.goOn(t, c, id)
				letPass(time.Minute)
				for account, bodies := range c.bodies {
					checks, turns := countGoalRequests(*bodies)
					if account == tc.pays {
						require.Equal(t, []int{2, 1}, []int{checks, turns}, "%s's checks and goal turns", account)
						elapsed, _, _, _ := c.server.get(id).agent.goalRun()
						require.Less(t, elapsed, time.Minute, "the wait counts as time spent on the goal")
					} else {
						require.Zero(t, checks+turns, "%s paid for the goal", account)
					}
				}
			})
		})
	}
}

// The owner can also sign in without /auth, and then has the goal's commands before the goal goes on.
func TestAGoalThatWaitsTakesItsOwnersCommands(t *testing.T) {
	for _, commands := range [][]string{{"resume"}, {"pause", "resume"}, {"edit the build passes", "resume"}} {
		t.Run(strings.Join(commands, " and "), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir()})
				_, _, err := a.setGoal("the tests pass")
				require.NoError(t, err)
				require.True(t, a.holdGoal())
				require.True(t, a.GoalStatus().Paused)
				require.Contains(t, a.goalStatusText(), "Goal paused")
				require.Contains(t, a.goalStatusText(), "once this session's owner signs in with /auth")
				require.NotContains(t, a.goalStatusText(), "/goal resume")
				for _, command := range commands {
					letPass(time.Minute)
					_, prompt, err := a.setGoal(command)
					require.NoError(t, err)
					require.Equal(t, command == "resume", prompt != "", "/goal %s starts a turn", command)
				}
				require.True(t, a.GoalStatus().Active)
				require.Zero(t, a.GoalStatus().ElapsedMs, "the wait counts as time spent on the goal")
			})
		})
	}
}

// A session nobody owns, or on a computer signed in to no account, goes on as before.
func TestAGoalGoesOnWithNoOtherAccountToSpendOn(t *testing.T) {
	for name, accounts := range map[string][2]string{"no owner": {"", grace}, "signed out": {ada, ""}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newTwoAccounts(t)
				c.server.newClient = nil
				c.account = accounts[0]
				id := c.newSession(t)
				_, _, err := c.server.get(id).agent.setGoal("the tests pass")
				require.NoError(t, err)
				c.account = accounts[1]
				c.server.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
				require.Nil(t, c.server.get(id))

				ls, err := c.server.ensureLive(id, "", false)
				require.NoError(t, err)
				require.True(t, ls.agent.GoalStatus().Active)
				awaitGoalSettled(t, ls)
				checks, turns := countGoalRequests(*c.bodies[ada])
				require.Equal(t, []int{2, 1}, []int{checks, turns})
				require.Zero(t, pausedNotices(ls))
			})
		})
	}
}

func TestAClearedSessionsWaitDoesNotGoOnInTheNextConversation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newTwoAccounts(t)
		id := c.newSession(t)
		c.signIn(t, grace)
		c.update(t, id, func(record *unloadedSession) {
			record.limitWait = &handedOffLimitWait{ResumeAt: time.Now().Add(time.Minute)}
		})
		ls := c.refuse(t, id)
		cleared, _, err := c.server.clearSession(t.Context(), id, false, "")
		require.NoError(t, err)
		before := c.asked(ada)

		c.signIn(t, ada)
		c.auth(t, cleared)
		letPass(2 * time.Minute)
		require.False(t, ls.waitsForOwner())
		require.Equal(t, before, c.asked(ada))
	})
}

// hold has id, with what change makes of its unload, load while the computer is signed in as grace.
func (c *twoAccounts) hold(t *testing.T, id string, change func(*unloadedSession)) *liveSession {
	t.Helper()
	require.NoError(t, c.server.get(id).agent.saveHeader())
	c.signIn(t, grace)
	c.update(t, id, change)
	ls := c.refuse(t, id)
	suppressAutoName(ls.agent)
	return ls
}

func leaveTurnWait(record *unloadedSession) {
	record.limitWait = &handedOffLimitWait{ResumeAt: time.Now().Add(time.Minute)}
}

// The owner signs in just as a session of theirs loads, where /auth in another session can't reach it yet.
func TestASignInWhileASessionLoadsReachesIt(t *testing.T) {
	for name, tc := range map[string]struct {
		// during has signIn run while the session is built.
		during func(c *twoAccounts, signIn func())
		// outside is a sign-in no session's /auth passes on.
		outside bool
	}{
		"after its account is known": {during: func(c *twoAccounts, signIn func()) {
			reads := 0
			currentPlatformSubject = func() string {
				account := c.account
				if reads++; reads == 2 {
					signIn()
				}
				return account
			}
		}},
		"as its credential is read": {during: func(c *twoAccounts, signIn func()) {
			c.server.newClient = func() (*parallelworks.Client, error) {
				client, err := c.client()
				c.server.newClient = c.client
				signIn()
				return client, err
			}
		}},
		"as its credential is read, outside every session": {outside: true, during: func(c *twoAccounts, signIn func()) {
			c.server.newClient = func() (*parallelworks.Client, error) {
				client, err := c.client()
				signIn()
				return client, err
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newTwoAccounts(t)
				id := c.newSession(t)
				_, _, err := c.server.get(id).agent.setGoal("the tests pass")
				require.NoError(t, err)
				c.signIn(t, grace)
				c.update(t, id, nil)
				other := c.newSession(t)

				tc.during(c, func() {
					c.signIn(t, ada)
					if !tc.outside {
						c.auth(t, other)
					}
				})
				ls, err := c.server.ensureLive(id, "", false)
				require.NoError(t, err)
				letPass(time.Minute)
				require.False(t, ls.waitsForOwner())
				checks, turns := countGoalRequests(*c.bodies[ada])
				require.Equal(t, []int{2, 1}, []int{checks, turns}, "the owner's checks and goal turns")
				require.Zero(t, c.asked(grace), "grace paid for ada's goal")
			})
		})
	}
}

// A sign-in outside every session is passed on by nobody, so the session goes by the account its credential is of.
func TestALoadGoesByTheAccountItsCredentialIsOf(t *testing.T) {
	// onceKnown has account sign in as soon as the load has a credential and knows whose it is.
	onceKnown := func(t *testing.T, c *twoAccounts, account string) {
		reads := 0
		currentPlatformSubject = func() string {
			current := c.account
			if reads++; reads == 2 {
				c.signIn(t, account)
			}
			return current
		}
	}
	t.Run("saved session", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newTwoAccounts(t)
			id := c.newSession(t)
			_, _, err := c.server.get(id).agent.setGoal("the tests pass")
			require.NoError(t, err)
			c.signIn(t, grace)
			c.update(t, id, nil)
			onceKnown(t, c, ada)
			ls, err := c.server.ensureLive(id, "", false)
			require.NoError(t, err)
			letPass(time.Minute)
			require.True(t, ls.agent.GoalStatus().Paused)
			require.Zero(t, c.asked(grace), "grace paid for ada's goal")
		})
	})
	t.Run("new session", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newTwoAccounts(t)
			onceKnown(t, c, grace)
			ls := c.server.get(c.newSession(t))
			require.Equal(t, ada, ls.agent.Owner())
			c.refuse(t, ls.currentId())
			letPass(time.Minute)
			require.Zero(t, c.asked(ada), "ada paid for grace's message")
		})
	})
}

// Another account can sign in while a session moves to its owner's sign-in.
func TestAHeldGoalStaysHeldWhenItsOwnerSignsOutAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newTwoAccounts(t)
		id := c.newSession(t)
		_, _, err := c.server.get(id).agent.setGoal("the tests pass")
		require.NoError(t, err)
		ls := c.hold(t, id, nil)
		reads := 0
		currentPlatformSubject = func() string {
			if reads++; reads == 1 {
				return ada
			}
			return grace
		}
		c.server.followSignIn(t.Context(), ls)
		letPass(time.Minute)
		require.True(t, ls.agent.GoalStatus().Paused)
		require.Zero(t, c.asked(grace), "grace paid for ada's goal")
	})
}

// An API key can be signed in with that names no account, so nothing says that it is the owner's.
func TestAHeldGoalWaitsOutASignInWithNoNameElsewhere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newTwoAccounts(t)
		id := c.newSession(t)
		_, _, err := c.server.get(id).agent.setGoal("the tests pass")
		require.NoError(t, err)
		ls := c.hold(t, id, nil)
		other := c.newSession(t)
		currentPlatformSubject = func() string { return "" }

		c.auth(t, other)
		letPass(time.Minute)
		require.True(t, ls.agent.GoalStatus().Paused)
		require.Zero(t, c.asked(ada)+c.asked(grace), "the goal went on without its owner")

		c.auth(t, id)
		letPass(time.Minute)
		checks, turns := countGoalRequests(*c.bodies[grace])
		require.Equal(t, []int{2, 1}, []int{checks, turns})
	})
}

// A goal whose check failed stays set with nothing running, and signing in is no reason to run it.
func TestAuthRestartsNothingThatWasNotHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newTwoAccounts(t)
		id := c.newSession(t)
		_, _, err := c.server.get(id).agent.setGoal("the tests pass")
		require.NoError(t, err)
		c.auth(t, id)
		letPass(time.Minute)
		require.Zero(t, c.asked(ada))
	})
}

func TestEveryWindowSeesAHeldGoalGoOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newTwoAccounts(t)
		id := c.newSession(t)
		_, _, err := c.server.get(id).agent.setGoal("the tests pass")
		require.NoError(t, err)
		ls := c.hold(t, id, nil)
		events := make(chan serverapi.StreamEvent, 64)
		ls.mu.Lock()
		ls.watchers[events] = struct{}{}
		ls.mu.Unlock()

		c.signIn(t, ada)
		c.auth(t, id)
		ls.mu.Lock()
		delete(ls.watchers, events)
		ls.mu.Unlock()
		close(events)
		active := false
		for ev := range events {
			active = active || ev.State != nil && ev.State.Goal.Active
		}
		require.True(t, active, "the goal still shows as paused")
	})
}

func TestStopEndsWhatASessionHolds(t *testing.T) {
	for name, tc := range map[string]struct {
		leave func(t *testing.T, ls *liveSession)
		moved func(*unloadedSession)
	}{
		"turn waiting at a usage limit": {moved: leaveTurnWait},
		"goal": {leave: func(t *testing.T, ls *liveSession) {
			_, _, err := ls.agent.setGoal("the tests pass")
			require.NoError(t, err)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newTwoAccounts(t)
				id := c.newSession(t)
				if tc.leave != nil {
					tc.leave(t, c.server.get(id))
				}
				ls := c.hold(t, id, tc.moved)
				require.NoError(t, newDaemonConn(c.dial).stop(t.Context(), id))
				require.Nil(t, ls.unloadRecord().limitWait)

				c.signIn(t, ada)
				c.auth(t, id)
				letPass(2 * time.Minute)
				require.Zero(t, c.asked(ada), "what was stopped went on")
				require.False(t, ls.agent.GoalStatus().Active)
				require.Zero(t, c.asked(grace))
			})
		})
	}
}

// The model answers a ! command, so one from another account than the session's is refused as a message is.
func TestAnotherAccountsShellCommandIsRefused(t *testing.T) {
	for name, held := range map[string]bool{"loaded for its owner": false, "loaded for the other account": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newTwoAccounts(t)
				id := c.newSession(t)
				ls := c.server.get(id)
				suppressAutoName(ls.agent)
				if held {
					ls = c.hold(t, id, leaveTurnWait)
				} else {
					c.signIn(t, grace)
				}
				ran := filepath.Join(c.ws, "ran")
				_, err := newDaemonConn(c.dial).shell(t.Context(), id, serverapi.ShellRequest{Command: "echo hi > ran"})
				require.True(t, daemonErrStatus(err, http.StatusForbidden), "! command = %v", err)
				require.ErrorContains(t, err, "this session belongs to ada@platform.test")
				letPass(2 * time.Minute)
				require.NoFileExists(t, ran)
				require.Zero(t, c.asked(ada)+c.asked(grace))
				require.Equal(t, held, ls.unloadRecord().limitWait != nil)

				c.signIn(t, ada)
				_, err = newDaemonConn(c.dial).shell(t.Context(), id, serverapi.ShellRequest{Command: "echo hi > ran"})
				require.NoError(t, err)
				require.FileExists(t, ran)
			})
		})
	}
}

// A hook can have the model judge a session as it starts.
func TestAHeldSessionStartsForItsOwner(t *testing.T) {
	for source, clears := range map[string]bool{"resume": false, "clear": true} {
		t.Run(source, func(t *testing.T) { synctest.Test(t, func(t *testing.T) { heldSessionStarts(t, source, clears) }) })
	}
}

func heldSessionStarts(t *testing.T, source string, clears bool) {
	c := newTwoAccounts(t)
	c.ws = workspaceWithHooks(t, map[string]any{"SessionStart": []any{map[string]any{
		"hooks": []any{map[string]any{"type": "prompt", "prompt": "Is this start fine? $ARGUMENTS"}},
	}}})
	id := c.newSession(t)
	ls := c.server.get(id)
	suppressAutoName(ls.agent)
	say := func() {
		_, err := newDaemonConn(c.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "look"})
		require.NoError(t, err)
		letPass(time.Minute)
	}
	say()
	*c.bodies[ada] = nil

	c.hold(t, id, func(record *unloadedSession) { record.sessionEnded = true })
	letPass(time.Minute)
	if clears {
		cleared, _, err := c.server.clearSession(t.Context(), id, false, "")
		require.NoError(t, err)
		id = cleared
		letPass(time.Minute)
	}
	require.Zero(t, c.asked(grace), "grace paid for a hook of ada's session")

	c.signIn(t, ada)
	c.auth(t, id)
	say()
	say()
	var starts []string
	for _, body := range *c.bodies[ada] {
		if strings.Contains(body, "Is this start fine?") {
			starts = append(starts, body)
		}
	}
	require.Len(t, starts, 1)
	require.Contains(t, starts[0], `\"source\":\"`+source+`\"`)
	require.Zero(t, c.asked(grace))
}

// A session that started before another account loads it doesn't start again for its owner.
func TestASessionThatStartedDoesNotStartAgainForItsOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newTwoAccounts(t)
		c.ws = workspaceWithHooks(t, map[string]any{"SessionStart": []any{map[string]any{
			"hooks": []any{map[string]any{"type": "prompt", "prompt": "Is this start fine? $ARGUMENTS"}},
		}}})
		id := c.newSession(t)
		suppressAutoName(c.server.get(id).agent)
		c.hold(t, id, nil)
		*c.bodies[ada] = nil

		c.signIn(t, ada)
		c.auth(t, id)
		_, err := newDaemonConn(c.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "look"})
		require.NoError(t, err)
		letPass(time.Minute)
		require.NotContains(t, strings.Join(*c.bodies[ada], ""), "Is this start fine?")
		require.Zero(t, c.asked(grace))
	})
}
