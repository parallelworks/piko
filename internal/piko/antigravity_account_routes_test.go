package piko

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/parallelworks/piko/internal/fakeagy"
	"github.com/parallelworks/piko/internal/logincli"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
)

// antigravityAccountRig is a daemon whose agy has the user's own login and the account work, called as its remote owner unless actor is "".
type antigravityAccountRig struct {
	*clientTestRig
	t   *testing.T
	log string
}

func newAntigravityAccountRig(t *testing.T) antigravityAccountRig {
	t.Helper()
	log := installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	resetAntigravityModels(t)
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return "user:owner@platform.test" }
	t.Cleanup(func() {
		rig.server.antigravityLogins.close()
		currentPlatformSubject = previous
	})
	require.NoError(t, settings.SaveCodeRemoteStart(true))
	addAntigravityAccount(t, "work", workEmail)
	return antigravityAccountRig{clientTestRig: rig, t: t, log: log}
}

func (r antigravityAccountRig) call(actor, method, path, body string, want int) string {
	r.t.Helper()
	request := httptest.NewRequestWithContext(r.t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if actor != "" {
		request.Header.Set(serverapi.UserHeader, actor)
	}
	recorder := httptest.NewRecorder()
	r.server.handler().ServeHTTP(recorder, request)
	require.Equal(r.t, want, recorder.Code, "%s %s: %s", method, path, recorder.Body.String())
	return recorder.Body.String()
}

func (r antigravityAccountRig) accounts(actor, query string) []serverapi.AntigravityAccount {
	r.t.Helper()
	var accounts []serverapi.AntigravityAccount
	require.NoError(r.t, json.Unmarshal([]byte(r.call(actor, http.MethodGet, "/v1/antigravity/accounts"+query, "", http.StatusOK)), &accounts))
	return accounts
}

func TestAntigravityAccountsListTheirPlansAndLimits(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	addAntigravityAccount(t, "lapsed", "")
	ls := antigravitySessionAs(t, rig.clientTestRig, "work")
	accounts := rig.accounts("", "")
	require.Len(t, accounts, 3)
	own, lapsed, work := accounts[0], accounts[1], accounts[2]
	require.Equal(t, []string{"default", fakeagy.OwnEmail, fakeagy.OwnPlan}, []string{own.Name, own.Email, own.Plan})
	require.Equal(t, []string{"work", workEmail, fakeagy.AccountPlan}, []string{work.Name, work.Email, work.Plan})
	require.Equal(t, []string{ls.currentId()}, work.Sessions)
	require.Empty(t, own.Sessions)
	require.Len(t, work.Limits, 3)
	require.Equal(t, "Gemini Models", work.Limits[0].Models)
	require.EqualValues(t, 10080, work.Limits[0].WindowMinutes)
	require.InDelta(t, 25, *work.Limits[0].UsedPercent, 0.001)
	require.EqualValues(t, 300, work.Limits[1].WindowMinutes)
	require.Nil(t, work.Limits[2].UsedPercent, "a limit agy gave no reading for was shown as unused")
	require.NotNil(t, work.FetchedAt)
	require.True(t, lapsed.SignInRequired)
	require.Equal(t, string(problems.AntigravitySignInRequired.Code), lapsed.ErrorCode)

	only := rig.accounts("owner", "?account=work&namesOnly=true")
	require.Equal(t, []serverapi.AntigravityAccount{{Name: "work", Sessions: only[0].Sessions}}, only)
	require.NoError(t, settings.SaveCodeRemoteStart(false))
	rig.call("owner", http.MethodGet, "/v1/antigravity/accounts", "", http.StatusForbidden)
}

func TestAntigravityAccountsAreClosedWhileAntigravityIsOff(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	path, err := settings.FilePath()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(`{"disableAntigravity":true,"remoteStart":true}`), 0o600))
	rig.call("", http.MethodGet, "/v1/antigravity/accounts", "", http.StatusForbidden)
	rig.call("", http.MethodDelete, "/v1/antigravity/accounts/work", "", http.StatusForbidden)
	rig.call("", http.MethodPost, "/v1/antigravity/accounts/work/move", `{"to":"default"}`, http.StatusForbidden)
	rig.call("", http.MethodPost, "/v1/antigravity/logins", `{"account":"new","columns":80,"rows":24}`, http.StatusForbidden)
}

func TestAnAntigravityAccountSignsInFromATerminal(t *testing.T) {
	if !logincli.Supported() {
		t.Skip("no sign-in terminal on this computer")
	}
	rig := newAntigravityAccountRig(t)
	var event serverapi.ClaudeLoginEvent
	read := func(body string) {
		t.Helper()
		event = serverapi.ClaudeLoginEvent{}
		require.NoError(t, json.Unmarshal([]byte(body), &event))
	}
	read(rig.call("owner", http.MethodPost, "/v1/antigravity/logins", `{"account":"home","columns":80,"rows":24}`, http.StatusOK))
	login := "/v1/antigravity/logins/" + event.Login.Id
	rig.call("someone-else", http.MethodGet, login, "", http.StatusNotFound)
	rig.call("owner", http.MethodGet, "/v1/claude-code/logins/"+event.Login.Id, "", http.StatusNotFound)
	testwait.For(t, "agy to ask for the code", func() bool {
		read(rig.call("owner", http.MethodGet, login, "", http.StatusOK))
		return strings.Contains(string(event.Data), "authorization code")
	})
	require.Contains(t, string(event.Data), "arguments=--no-browser")
	require.Contains(t, rig.call("owner", http.MethodDelete, "/v1/antigravity/accounts/home", "", http.StatusConflict), "antigravity_account_in_use")
	input, err := json.Marshal(serverapi.ClaudeLoginInput{Data: []byte("home@example.com\n")})
	require.NoError(t, err)
	rig.call("owner", http.MethodPost, login+"/input", string(input), http.StatusNoContent)
	testwait.For(t, "the sign-in to finish", func() bool {
		read(rig.call("owner", http.MethodGet, login, "", http.StatusOK))
		return event.Login.Status == "signed_in"
	})
	require.Equal(t, "home@example.com", event.Login.Email)
	accounts := rig.accounts("owner", "?account=home")
	require.Len(t, accounts, 1)
	require.Equal(t, "home@example.com", accounts[0].Email)
	require.Contains(t, rig.call("owner", http.MethodPost, login+"/input", string(input), http.StatusConflict), "antigravity_login_finished")
}

// agy failing to run is no word on the account, whose folder is there.
func TestAnAntigravitySignInWhoseProgramCannotRunSaysSo(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "agy"), []byte("#!"+filepath.Join(dir, "missing")+"\n"), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var answer string
	log := capturePipe(t, &os.Stderr, func() {
		answer = rig.call("owner", http.MethodPost, "/v1/antigravity/logins", `{"account":"work","columns":80,"rows":24}`, http.StatusInternalServerError)
	})
	require.Contains(t, answer, "Antigravity sign-in could not start; the piko daemon log has the details")
	require.NotContains(t, answer, dir)
	require.Contains(t, log, dir)
}

// An account's reads wait while it signs in, so a sign-in that comes to nothing has to let them go on.
func TestAnAntigravityAccountIsReadAgainAfterASignInThatDidNotStart(t *testing.T) {
	for name, calledOff := range map[string]bool{"refused": false, "called off": true} {
		t.Run(name, func(t *testing.T) {
			rig := newAntigravityAccountRig(t)
			logins := rig.server.antigravityLogins
			request, end := context.WithCancel(t.Context())
			defer end()
			start := logins.cli.start
			logins.cli.start = func(ctx context.Context, account string, columns, rows uint16) (*logincli.Terminal, func(context.Context) (string, error), error) {
				if !calledOff {
					return nil, nil, errors.New("refused")
				}
				defer end()
				return start(ctx, account, columns, rows)
			}
			_, err := rig.server.startLogin(request, logins, &antigravityAccountUse, "", "owner", "work", 80, 24)
			require.Error(t, err)
			account := rig.accounts("", "?account=work")[0]
			require.Equal(t, workEmail, account.Email, "error code %q", account.ErrorCode)
		})
	}
}

// What was read of an account before it signed in again may be another login's.
func TestSigningInAgainDropsWhatWasReadOfTheAccount(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	require.Equal(t, workEmail, rig.accounts("", "?account=work")[0].Email)
	dir := addAntigravityAccount(t, "work", "other@example.com")
	require.Equal(t, workEmail, rig.accounts("", "?account=work&cached=true")[0].Email)
	rig.server.antigravitySignedIn("work")
	require.Equal(t, "other@example.com", rig.accounts("", "?account=work")[0].Email)
	require.DirExists(t, dir)
}

func TestAntigravityAccountsRenameMoveAndRemove(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	dir := addAntigravityAccount(t, "home", "home@example.com")
	first, second := antigravitySessionAs(t, rig.clientTestRig, "work"), antigravitySessionAs(t, rig.clientTestRig, "work")
	for _, ls := range []*liveSession{first, second} {
		ls.agent.SetRemoteControl(true)
	}

	rig.call("owner", http.MethodPost, "/v1/antigravity/accounts/work/rename", `{"displayName":"Office"}`, http.StatusNoContent)
	require.Equal(t, "Office", rig.accounts("", "?account=work&namesOnly=true")[0].DisplayName)
	require.Contains(t, rig.call("owner", http.MethodPost, "/v1/antigravity/accounts/home/rename", `{"displayName":"office"}`, http.StatusConflict), "antigravity_account_name_taken")
	rig.call("owner", http.MethodPost, "/v1/antigravity/accounts/default/rename", `{"displayName":"mine"}`, http.StatusUnprocessableEntity)
	rig.call("owner", http.MethodPost, "/v1/antigravity/accounts/missing/rename", `{"displayName":"mine"}`, http.StatusNotFound)

	require.Contains(t, rig.call("owner", http.MethodDelete, "/v1/antigravity/accounts/work", "", http.StatusConflict), "antigravity_account_in_use")
	var moved serverapi.ClaudeAccountMoveResponse
	body, err := json.Marshal(serverapi.ClaudeAccountMoveRequest{To: "home", Except: first.currentId()})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(rig.call("", http.MethodPost, "/v1/antigravity/accounts/work/move", string(body), http.StatusOK)), &moved))
	require.Equal(t, []string{second.currentId()}, moved.Moved)
	require.Equal(t, "work", first.agent.AntigravityAccount())
	require.Equal(t, "home", second.agent.AntigravityAccount())
	rig.call("", http.MethodPost, "/v1/antigravity/accounts/work/move", `{"to":"missing"}`, http.StatusNotFound)

	rig.call("", http.MethodPost, "/v1/antigravity/accounts/work/move", `{"to":"home"}`, http.StatusOK)
	require.NoError(t, settings.SaveCodeAntigravityAccount("work"))
	rig.call("owner", http.MethodDelete, "/v1/antigravity/accounts/work", "", http.StatusNoContent)
	require.NoDirExists(t, filepath.Join(filepath.Dir(dir), "work"))
	require.Empty(t, settings.LoadCode().AntigravityAccount, "new sessions still start on the removed account")
	rig.call("owner", http.MethodDelete, "/v1/antigravity/accounts/default", "", http.StatusUnprocessableEntity)
	rig.call("owner", http.MethodDelete, "/v1/antigravity/accounts/work", "", http.StatusNotFound)
}

func TestTheAccountNewAntigravitySessionsStartOnIsChosenOnTheComputer(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	rig.call("owner", http.MethodPost, "/v1/antigravity/account", `{"name":"work"}`, http.StatusForbidden)
	rig.call("", http.MethodPost, "/v1/antigravity/account", `{"name":"missing"}`, http.StatusNotFound)
	rig.call("", http.MethodPost, "/v1/antigravity/account", `{"name":"work"}`, http.StatusNoContent)
	require.Equal(t, "work", newAntigravitySession(t, rig.clientTestRig, "accept-edits").agent.AntigravityAccount())
}

func TestAntigravityUsageCommandShowsTheSessionsAccount(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	ls := antigravitySessionAs(t, rig.clientTestRig, "work")
	ctx, answer := withCommandAnswer(t.Context())
	text, err := ls.agent.HandleSlashCommand(ctx, "usage", "")
	require.NoError(t, err)
	require.Contains(t, text, "Antigravity account: work ("+workEmail+")")
	require.Contains(t, text, fakeagy.AccountPlan)
	require.Contains(t, text, "Weekly limit (Gemini Models)")
	require.Contains(t, text, "25.0% used")
	require.NotNil(t, answer.Usage)
	require.Equal(t, "work", answer.Usage.Account)
	require.Len(t, answer.Usage.Limits, 3)
}

func TestAntigravityCommandListsAndSwitchesAccounts(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	addAntigravityAccount(t, "lapsed", "")
	ls := antigravitySessionAs(t, rig.clientTestRig, "")
	run := func(ctx context.Context, args string) (string, error) {
		return ls.agent.HandleSlashCommand(ctx, "antigravity", args)
	}
	listed, err := run(t.Context(), "")
	require.NoError(t, err)
	require.Contains(t, listed, "default · "+fakeagy.OwnEmail+" · "+fakeagy.OwnPlan+" · in use")
	require.Contains(t, listed, "work · "+workEmail+" · "+fakeagy.AccountPlan+"\n  Weekly limit (Gemini Models): 25% used, ")
	require.Contains(t, listed, "Weekly limit (Claude and GPT models): not reported")
	require.Contains(t, listed, "lapsed\n  Not signed in; run /antigravity login lapsed")

	_, err = run(t.Context(), "use work")
	require.NoError(t, err)
	require.Equal(t, "work", ls.agent.AntigravityAccount())
	require.True(t, feedSaid(ls, "notice", "Antigravity account: work"), "the switch isn't filed in the session")
	answer, err := run(t.Context(), "use work")
	require.NoError(t, err)
	require.Equal(t, "Already using Antigravity account: work", answer)
	_, err = run(t.Context(), "use lapsed")
	requireProblem(t, mapSessionErr(err), problems.AntigravitySignInRequired.Code)
	_, err = run(t.Context(), "use missing")
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.Equal(t, "work", ls.agent.AntigravityAccount())
	require.Contains(t, statusReport(t.Context(), ls.agent).AntigravityAccount, "work")
}

func TestTheTerminalManagesAntigravityAccountsThroughTheDaemon(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	ls := antigravitySessionAs(t, rig.clientTestRig, "")
	runner := rig.runner(t, ls.currentId())
	require.Equal(t, "default", runner.AntigravityAccount())
	require.NoError(t, runner.SelectAntigravityAccount(t.Context(), "work"))
	require.Equal(t, "work", runner.AntigravityAccount())
	require.Error(t, runner.RemoveAntigravityAccount(t.Context(), "work"), "a session uses it")
	require.NoError(t, runner.SelectAntigravityAccount(t.Context(), "default"))

	cmd, release, err := runner.AntigravityLoginCommand("work")
	require.NoError(t, err)
	require.Equal(t, "login", cmd.Args[1])
	require.Equal(t, runtime.GOOS != "darwin" && runtime.GOOS != "windows", slices.Contains(cmd.Args, "--no-browser"), "a sign-in at the computer opens its browser where one finds the user's profile")
	require.Error(t, runner.RemoveAntigravityAccount(t.Context(), "work"), "a sign-in in the terminal uses it")
	release()
	testwait.For(t, "the daemon to let go of the account", func() bool { return runner.RemoveAntigravityAccount(t.Context(), "work") == nil })
}

func TestASessionsAntigravityModelsFollowItsOwnControlPolicy(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	addAntigravityAccount(t, "lapsed", "")
	ls := antigravitySessionAs(t, rig.clientTestRig, "work")
	path := "/v1/sessions/" + ls.currentId() + "/antigravity/models"
	require.NoError(t, settings.SaveCodeRemoteStart(false))
	rig.call("owner", http.MethodGet, "/v1/antigravity/models", "", http.StatusForbidden)
	rig.call("owner", http.MethodGet, path, "", http.StatusForbidden)
	ls.agent.SetRemoteControl(true)
	require.Contains(t, rig.call("owner", http.MethodGet, path, "", http.StatusOK), antigravityTestModel)
	require.Contains(t, rig.call("owner", http.MethodGet, path+"?account=lapsed", "", http.StatusConflict), string(problems.AntigravitySignInRequired.Code))
	missing := rig.call("owner", http.MethodGet, path+"?account=missing", "", http.StatusNotFound)
	require.Contains(t, missing, "Antigravity account missing is not on this computer")
	require.NotContains(t, missing, "accounts/missing", "the answer names a folder of this computer")
}

func TestRemovingAnAntigravityAccountRemovesTheLoginACrashLeft(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	home, _, err := antigravityHome("crashed")
	require.NoError(t, err)
	left := filepath.Join(string(home), "antigravity-cli", "antigravity-oauth-token-unified")
	require.NoError(t, os.MkdirAll(filepath.Dir(left), 0o700))
	require.NoError(t, os.WriteFile(left, []byte("refreshed"), 0o600))
	rig.call("owner", http.MethodDelete, "/v1/antigravity/accounts/work", "", http.StatusNoContent)
	require.NoFileExists(t, left)
}

func TestHoldingAnAntigravityAccountForASignInDropsWhatWasReadOfIt(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	require.Equal(t, workEmail, rig.accounts("", "?account=work")[0].Email)
	before := antigravitySignIns.count("work")
	ctx, end := context.WithCancel(t.Context())
	held := make(chan struct{})
	go func() {
		defer close(held)
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/antigravity/accounts/work/hold", nil)
		rig.server.handler().ServeHTTP(httptest.NewRecorder(), request)
	}()
	testwait.For(t, "the hold", func() bool { return antigravitySignIns.count("work") > before })
	addAntigravityAccount(t, "work", "other@example.com")
	end()
	<-held
	require.Equal(t, "other@example.com", rig.accounts("", "?account=work")[0].Email)
}

// holdUsageRead has the account panel read work's usage with an agy that saves its login again once the gate opens.
func holdUsageRead(t *testing.T, rig antigravityAccountRig) (gate string) {
	t.Helper()
	gate = filepath.Join(t.TempDir(), "gate")
	t.Setenv(fakeagy.UsageGateEnv, gate)
	rig.accounts("", "?account=work&cached=true")
	testwait.For(t, "agy to read the account's usage", func() bool {
		_, err := os.Stat(gate + ".reached")
		return err == nil
	})
	return gate
}

func TestAUsageReadUnderWayDoesNotBringARemovedAntigravityAccountBack(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	gate := holdUsageRead(t, rig)
	rig.call("owner", http.MethodDelete, "/v1/antigravity/accounts/work", "", http.StatusNoContent)
	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	testwait.Never(t, 300*time.Millisecond, "the read saving the removed account's login", func() bool {
		return slices.ContainsFunc(rig.accounts("", "?namesOnly=true"), func(a serverapi.AntigravityAccount) bool { return a.Name == "work" })
	})
}

func TestNoUsageIsReadOfAnAntigravityAccountWhileItSignsIn(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	gate := holdUsageRead(t, rig)
	resume, err := rig.server.pauseAntigravityAccount(t.Context(), "work")
	require.NoError(t, err)
	addAntigravityAccount(t, "work", "other@example.com")
	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	during := rig.accounts("", "?account=work")[0]
	require.Equal(t, string(problems.AntigravityAccountInUse.Code), during.ErrorCode)
	resume()
	require.Equal(t, "other@example.com", rig.accounts("", "?account=work")[0].Email)
}

func TestRemovingAnAntigravityAccountInAnotherSpellingForgetsItAsTheDefault(t *testing.T) {
	setTestHome(t)
	require.NoError(t, settings.SaveCodeAntigravityAccount("work"))
	require.NoError(t, settings.ForgetCodeAntigravityAccount("home"))
	require.Equal(t, "work", settings.LoadCode().AntigravityAccount)
	require.NoError(t, settings.ForgetCodeAntigravityAccount("WORK"))
	require.Empty(t, settings.LoadCode().AntigravityAccount)
}

func TestARemoteTerminalListsTheModelsOfTheSessionsAntigravityAccount(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	addAntigravityAccount(t, "lapsed", "")
	ls := antigravitySessionAs(t, rig.clientTestRig, "work")
	require.NoError(t, settings.SaveCodeAntigravityAccount("lapsed"))
	runner := rig.runner(t, ls.id)
	runner.remote = true
	models, err := runner.AntigravityModels(t.Context(), false)
	require.NoError(t, err)
	require.NotEmpty(t, models)
}

func TestTheSweepLeavesASessionAnotherProcessHolds(t *testing.T) {
	setTestHome(t)
	var logins []string
	for _, session := range []string{"held", "stale"} {
		home, _, err := antigravityHome(session)
		require.NoError(t, err)
		login := filepath.Join(string(home), "antigravity-cli", "antigravity-oauth-token-unified")
		require.NoError(t, os.MkdirAll(filepath.Dir(login), 0o700))
		require.NoError(t, os.WriteFile(login, []byte("refreshed"), 0o600))
		logins = append(logins, login)
		path, err := leaseFilePath(session)
		require.NoError(t, err)
		lease := SessionLease{Proc: "another", HeartbeatAt: time.Now()}
		if session == "stale" {
			lease.HeartbeatAt = time.Now().Add(-24 * time.Hour)
		}
		data, err := json.Marshal(lease)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, data, 0o600))
	}
	sweepAntigravityLogins(t.Context())
	require.FileExists(t, logins[0])
	require.NoFileExists(t, logins[1])
}

func TestATerminalWithNoSessionYetForgetsTheAntigravityAccountItRemoves(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
	t.Cleanup(func() { runner.Close() })
	require.NoError(t, runner.SelectAntigravityAccount(t.Context(), "work"))
	require.Equal(t, "work", runner.AntigravityAccount())
	require.NoError(t, runner.RemoveAntigravityAccount(t.Context(), "work"))
	require.Equal(t, "default", runner.AntigravityAccount())
}

func TestASignInInAnotherSpellingLeavesNoRefusedUsageOnTheAccount(t *testing.T) {
	rig := newAntigravityAccountRig(t)
	resume, err := rig.server.pauseAntigravityAccount(t.Context(), "WORK")
	require.NoError(t, err)
	require.Equal(t, string(problems.AntigravityAccountInUse.Code), rig.accounts("", "?account=work")[0].ErrorCode)
	resume()
	require.Empty(t, rig.accounts("", "?account=work&cached=true")[0].ErrorCode)
}
