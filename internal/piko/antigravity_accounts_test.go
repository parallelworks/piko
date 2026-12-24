package piko

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/internal/fakeagy"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
)

const workEmail = "work@example.com"

// addAntigravityAccount makes a profile, signed in as email unless it is "".
func addAntigravityAccount(t *testing.T, name, email string) string {
	t.Helper()
	dir, err := appdirs.ConfigPath("antigravity", "accounts", name)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	if email != "" {
		require.NoError(t, fakeagy.SignIn(dir, email))
	}
	return dir
}

func antigravitySessionAs(t *testing.T, rig *clientTestRig, account string) *liveSession {
	t.Helper()
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: antigravityTestModel, AntigravityAccount: account}, false, false)
	require.NoError(t, err)
	return ls
}

func requireProblem(t *testing.T, err error, want problem.Code) {
	t.Helper()
	found, ok := err.(*problem.Problem) //nolint:errorlint // mapSessionErr answers with the problem itself
	require.True(t, ok, "err = %v", err)
	require.Equal(t, want, found.Code)
}

// turnAccounts are the accounts the session's turns started or resumed a conversation as, in order.
func turnAccounts(entries []fakeagy.Entry) []string {
	turns := map[string]bool{}
	var accounts []string
	for _, e := range agyTurnSessions(entries) {
		turns[e.Session] = true
	}
	for _, e := range entries {
		if turns[e.Session] && (e.Method == "session/new" || e.Method == "session/resume") {
			accounts = append(accounts, e.Account)
		}
	}
	return accounts
}

func TestAntigravitySessionsRunAsTheirOwnAccounts(t *testing.T) {
	log := installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	resetAntigravityModels(t)
	addAntigravityAccount(t, "work", workEmail)
	work, own := antigravitySessionAs(t, rig, "work"), antigravitySessionAs(t, rig, "")
	require.Equal(t, "work", work.stateSnapshot().AntigravityAccount)
	require.Equal(t, "default", own.stateSnapshot().AntigravityAccount)
	require.Empty(t, turnError(runAntigravityTurn(t, work, "first")))
	require.Empty(t, turnError(runAntigravityTurn(t, own, "first")))
	require.Equal(t, []string{workEmail, fakeagy.OwnEmail}, turnAccounts(agyLog(t, log)))
	require.Equal(t, fakeagy.AccountPlan, work.agent.antigravityPlan())
	require.Equal(t, fakeagy.OwnPlan, own.agent.antigravityPlan())
}

func TestSwitchingAntigravityAccountsKeepsTheConversation(t *testing.T) {
	log := installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	resetAntigravityModels(t)
	addAntigravityAccount(t, "work", workEmail)
	ls := antigravitySessionAs(t, rig, "")
	require.Empty(t, turnError(runAntigravityTurn(t, ls, "first")))
	state, err := ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{AntigravityAccount: new("work")}, false)
	require.NoError(t, err)
	require.Equal(t, "work", state.AntigravityAccount)
	require.False(t, ls.agent.antigravity.running(), "agy kept running as the account the session left")
	require.Empty(t, turnError(runAntigravityTurn(t, ls, "second")))
	entries := agyLog(t, log)
	require.Len(t, agyTurnSessions(entries), 1, "the switch started the conversation over")
	require.Equal(t, []string{fakeagy.OwnEmail, workEmail}, turnAccounts(entries))
	require.Equal(t, fakeagy.AccountPlan, ls.agent.antigravityPlan())
	require.Equal(t, "work", settings.LoadCode().AntigravityAccount, "a pick on this computer is the next session's account")
}

func TestAnAntigravityAccountPickedMidTurnWaitsForTheTurn(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "gate")
	log := installAgyTestBinary(t, fakeagy.Script{Rules: []fakeagy.Rule{{When: "hold", Steps: []fakeagy.Step{{Say: "working"}, {Gate: gate}, {Say: "done"}}}}})
	rig := newClientTestRig(t)
	resetAntigravityModels(t)
	addAntigravityAccount(t, "work", workEmail)
	ls := antigravitySessionAs(t, rig, "")
	_, err := ls.submit(turnPrompt{text: "hold", turnId: newTurnId()})
	require.NoError(t, err)
	testwait.For(t, "agy to read the prompt", func() bool { return len(agyTurnPrompts(agyLog(t, log))) == 1 })
	_, err = ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{AntigravityAccount: new("work")}, true)
	require.NoError(t, err)
	require.Equal(t, "default", ls.agent.AntigravityAccount())
	require.Equal(t, "work", ls.agent.nextAntigravityAccount())
	_, err = antigravityAccountUse.reserve("work", func() bool { return rig.server.antigravityAccountInUse("work") })
	requireProblem(t, err, problems.AntigravityAccountInUse.Code)
	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	awaitTurnsSettled(t, ls)
	require.Empty(t, ls.failure())
	testwait.For(t, "the held account to apply", func() bool { return ls.agent.AntigravityAccount() == "work" })
	require.Empty(t, settings.LoadCode().AntigravityAccount, "a remote pick changed this computer's default")
	require.Empty(t, turnError(runAntigravityTurn(t, ls, "next")))
	require.Equal(t, []string{fakeagy.OwnEmail, workEmail}, turnAccounts(agyLog(t, log)))
}

func TestAnAntigravitySessionKeepsItsAccountAcrossResumesAndForks(t *testing.T) {
	log := installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	resetAntigravityModels(t)
	addAntigravityAccount(t, "work", workEmail)
	ls := antigravitySessionAs(t, rig, "work")
	id := ls.currentId()
	require.Empty(t, turnError(runAntigravityTurn(t, ls, "first")))
	fork, err := rig.server.fork(t.Context(), id, serverapi.ForkRequest{}, false)
	require.NoError(t, err)
	saved, _, _, err := LoadSession(fork.Id)
	require.NoError(t, err)
	require.Equal(t, "work", saved.AntigravityAccount)
	rig.server.shutdownAll("other")

	s := newAppServer(t.Context(), rig.sdk, "test")
	defer s.shutdownAll("other")
	detail, err := s.sessionDetail(id)
	require.NoError(t, err)
	require.Equal(t, "work", detail.AntigravityAccount)
	resumed, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: rig.ws}, true, false)
	require.NoError(t, err)
	require.Equal(t, "work", resumed.agent.AntigravityAccount())
	require.Empty(t, turnError(runAntigravityTurn(t, resumed, "second")))
	require.Equal(t, []string{workEmail, workEmail}, turnAccounts(agyLog(t, log)))
}

func TestAnAntigravityAccountThatCantRunIsRefused(t *testing.T) {
	installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	resetAntigravityModels(t)
	addAntigravityAccount(t, "lapsed", "")
	ls := antigravitySessionAs(t, rig, "")
	_, err := ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{AntigravityAccount: new("lapsed")}, false)
	requireProblem(t, err, problems.AntigravitySignInRequired.Code)
	_, err = ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{AntigravityAccount: new("missing")}, false)
	require.ErrorIs(t, err, fs.ErrNotExist)
	missing, ok := errors.AsType[*problem.Problem](err)
	require.True(t, ok)
	require.Equal(t, http.StatusNotFound, missing.Status)
	require.Equal(t, "Antigravity account missing is not on this computer", missing.Detail)
	_, err = ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{AntigravityAccount: new("../work")}, false)
	require.ErrorIs(t, err, antigravity.ErrInvalidAccountName)
	require.Equal(t, "default", ls.agent.AntigravityAccount())
	_, err = rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: antigravityTestModel, AntigravityAccount: "missing"}, false, false)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestPickingASignedInAntigravityAccountSendsTheMessageASignedOutOneFailedOn(t *testing.T) {
	log := installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	resetAntigravityModels(t)
	addAntigravityAccount(t, "lapsed", "")
	addAntigravityAccount(t, "work", workEmail)
	ls := antigravitySessionAs(t, rig, "lapsed")
	_, err := ls.submit(turnPrompt{text: signedOutPrompt, turnId: newTurnId()})
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	require.NotEmpty(t, ls.failure())
	require.Empty(t, agyTurnPrompts(agyLog(t, log)), "a signed-out account ran the turn on another login")
	_, err = ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{AntigravityAccount: new("work")}, false)
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	require.Empty(t, ls.failure())
	require.Len(t, feedEvents(ls, serverapi.EventUserMessage), 2)
	require.Equal(t, []string{workEmail}, turnAccounts(agyLog(t, log)))
}

// failSignedOut runs a turn on an account that is signed out, which leaves the session waiting for its sign-in.
func failSignedOut(t *testing.T, ls *liveSession) {
	t.Helper()
	_, err := ls.submit(turnPrompt{text: signedOutPrompt, turnId: newTurnId()})
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	require.NotEmpty(t, ls.failure())
}

func TestSigningBackInToTheSameAntigravityAccountRecoversTheSession(t *testing.T) {
	log := installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	resetAntigravityModels(t)
	dir := addAntigravityAccount(t, "work", "")
	ls := antigravitySessionAs(t, rig, "work")
	failSignedOut(t, ls)
	require.NoError(t, fakeagy.SignIn(dir, workEmail))
	_, err := ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{AntigravityAccount: new("work")}, false)
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	require.Empty(t, ls.failure(), "the message that failed wasn't sent again as the account signed back in to")
	require.Empty(t, turnError(runAntigravityTurn(t, ls, "next")))
	require.Equal(t, []string{workEmail}, turnAccounts(agyLog(t, log)))
}

func TestSigningInAsAnotherUserMovesRunningSessionsToTheNewLogin(t *testing.T) {
	log := installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	resetAntigravityModels(t)
	dir := addAntigravityAccount(t, "work", workEmail)
	ls := antigravitySessionAs(t, rig, "work")
	require.Empty(t, turnError(runAntigravityTurn(t, ls, "first")))
	require.NoError(t, fakeagy.SignIn(dir, "other@example.com"))
	rig.server.antigravitySignedIn("work")
	require.Empty(t, turnError(runAntigravityTurn(t, ls, "second")))
	require.Equal(t, []string{workEmail, "other@example.com"}, turnAccounts(agyLog(t, log)))
	require.Len(t, agyTurnSessions(agyLog(t, log)), 1, "the sign-in started the conversation over")
}

func TestAnAntigravityAccountASubagentRunsOnCantBeRemoved(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "gate")
	log := installAgyTestBinary(t, fakeagy.Script{Rules: []fakeagy.Rule{
		{When: "delegate it", Steps: []fakeagy.Step{
			{Call: "Task", Args: json.RawMessage(`{"description":"sub","prompt":"the subtask","background":true}`)},
			{Say: "delegated"},
		}},
		{When: "the subtask", Steps: []fakeagy.Step{{Say: "working"}, {Gate: gate}, {Say: "subtask finished"}}},
	}})
	rig := newClientTestRig(t)
	resetAntigravityModels(t)
	addAntigravityAccount(t, "work", workEmail)
	addAntigravityAccount(t, "home", "home@example.com")
	ls := antigravitySessionAs(t, rig, "work")
	require.Empty(t, turnError(runAntigravityTurn(t, ls, "delegate it")))
	testwait.For(t, "the subagent's agy to read its prompt", func() bool { return len(agyTurnPrompts(agyLog(t, log))) == 2 })
	_, err := ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{AntigravityAccount: new("home")}, false)
	require.NoError(t, err)
	inUse := func() bool { return rig.server.antigravityAccountInUse("work") }
	require.False(t, inUse())
	_, err = antigravityAccountUse.reserve("work", inUse)
	requireProblem(t, err, problems.AntigravityAccountInUse.Code)
	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	testwait.For(t, "the subagent to let go of the account", func() bool {
		release, err := antigravityAccountUse.reserve("work", inUse)
		if err != nil {
			return false
		}
		release()
		return true
	})
	awaitTurnsSettled(t, ls)
}

func TestAntigravityModelsOfOneSpellingArentAnothers(t *testing.T) {
	var caches antigravityModelCaches
	require.NotSame(t, caches.forAccount("work"), caches.forAccount("WORK"))
	require.Same(t, caches.forAccount(""), caches.forAccount("default"))
	before := caches.forAccount("work")
	caches.forget("Work")
	require.NotSame(t, before, caches.forAccount("work"))
}
