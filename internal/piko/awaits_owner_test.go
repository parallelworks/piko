package piko

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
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
	}{
		"goal": {leave: func(t *testing.T, ls *liveSession) {
			_, _, err := ls.agent.setGoal("the tests pass")
			require.NoError(t, err)
		}},
		"scheduled prompt": {leave: func(t *testing.T, ls *liveSession) {
			_, err := ls.schedules.create("* * * * *", "check the build", true)
			require.NoError(t, err)
		}},
		"self-paced loop": {leave: func(t *testing.T, ls *liveSession) {
			_, err := ls.schedules.wakeup("check the build", time.Minute, false)
			require.NoError(t, err)
		}},
		"turn waiting at a usage limit": {moved: func(record *unloadedSession) { record.limitWait = new(soon()) }},
		"task waiting at a usage limit": {
			leave: func(t *testing.T, ls *liveSession) {
				_, err := ls.agent.runSubagentBlocking(t.Context(), SubagentRequest{ID: "task-1", Description: "check the build", Prompt: "check it"})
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
				require.Equal(t, 1, pausedNotices(ls))
				require.False(t, ls.agent.GoalStatus().Active)
				kept := ls.unloadRecord()
				require.Equal(t, left.limitWait, kept.limitWait, "the next daemon wouldn't have the wait")
				require.Len(t, kept.taskWaits, len(left.taskWaits))
				require.Equal(t, left.selfWake, kept.selfWake)

				c.signIn(t, ada)
				c.auth(t, id)
				letPass(2 * time.Minute)
				require.Greater(t, c.asked(ada), before, "the session didn't go on for its owner")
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
