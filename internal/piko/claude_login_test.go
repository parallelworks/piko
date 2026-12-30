package piko

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/logincli"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func newClaudeLoginRig(t *testing.T) (*clientTestRig, *atomic.Value) {
	t.Helper()
	rig := newClientTestRig(t)
	dir := t.TempDir()
	script := `#!/bin/sh
if [ "$#" -ne 2 ] || [ "$1" != auth ]; then exit 27; fi
case "$2" in
login)
  printf 'login-ready profile=%s\n' "$CLAUDE_CONFIG_DIR"
  IFS= read -r answer || exit 28
  [ "$answer" = confirm ] || exit 28
  printf 'official-login-complete\n'
  ;;
status)
  if [ "$PW_CLAUDE_AUTH_SIGNED_OUT" = 1 ]; then
    printf '%s\n' '{"loggedIn":false,"authMethod":"none"}'
    exit 1
  fi
  printf '%s\n' '{"loggedIn":true,"authMethod":"claude.ai"}'
  ;;
*) exit 27 ;;
esac
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	subject := &atomic.Value{}
	subject.Store("user:owner@platform.test")
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return subject.Load().(string) }
	t.Cleanup(func() {
		rig.server.claudeLogins.close()
		currentPlatformSubject = previous
	})
	return rig, subject
}

func TestClaudeLoginServiceRejectsStaleCredentialResolution(t *testing.T) {
	for _, change := range []string{"resolver-error", "owner-during-resolution", "unknown-owner"} {
		t.Run(change, func(t *testing.T) {
			rig, subject := newClaudeLoginRig(t)
			require.NoError(t, settings.SaveCodeRemoteStart(true))
			switch change {
			case "resolver-error":
				rig.server.newClient = func() (*parallelworks.Client, error) {
					return nil, errors.New("credential resolver unavailable")
				}
			case "owner-during-resolution":
				rig.server.newClient = func() (*parallelworks.Client, error) {
					subject.Store("user:another@platform.test")
					return rig.sdk, nil
				}
			case "unknown-owner":
				subject.Store("")
			}
			_, err := rig.server.startClaudeLogin(t.Context(), "", "owner", "unstarted", 80, 24)
			require.Error(t, err)
			require.NoDirExists(t, filepath.Join(rig.home, ".config", "pw", "claude-code", "accounts", "unstarted"))
		})
	}
}

func awaitClaudeLogin(t *testing.T, login *loginRecord, finished bool) {
	t.Helper()
	testwait.For(t, "Claude Code login terminal state", func() bool {
		if finished {
			return login.finished()
		}
		state, _, _ := login.snapshot(0)
		return strings.Contains(string(state.Data), "login-ready")
	})
}

func TestClaudeLoginServicePinsProfileAndReusesActiveRequest(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	require.NoError(t, settings.SaveCodeRemoteStart(true))
	login, err := rig.server.startClaudeLogin(t.Context(), "", "owner", "giraffesyo@pw", 80, 24)
	require.NoError(t, err)
	awaitClaudeLogin(t, login, false)
	state, _, _ := login.snapshot(0)
	require.Contains(t, string(state.Data), filepath.Join("accounts", "giraffesyo@pw"))
	require.Equal(t, "running", state.Login.Status)
	require.WithinRange(t, state.Login.ExpiresAt, time.Now(), time.Now().Add(loginLifetime))
	again, err := rig.server.startClaudeLogin(t.Context(), "", "owner", "giraffesyo@pw", 100, 30)
	require.NoError(t, err)
	require.Same(t, login, again)
	_, err = rig.server.startClaudeLogin(t.Context(), "", "someone-else", "giraffesyo@pw", 80, 24)
	require.ErrorIs(t, err, errClaudeLoginScope)
	_, err = rig.server.claudeLogins.access(t.Context(), state.Login.Id, "someone-else")
	require.ErrorIs(t, err, errClaudeLoginNotFound)
	require.False(t, login.finished())
	_, err = login.terminal.Write([]byte("confirm\n"))
	require.NoError(t, err)
	awaitClaudeLogin(t, login, true)
	state, _, _ = login.snapshot(0)
	require.Equal(t, "signed_in", state.Login.Status)
	require.Contains(t, string(state.Data), "official-login-complete")
}

func TestClaudeLoginServiceRechecksMachineAuthority(t *testing.T) {
	for _, change := range []string{"remote-start", "managed-policy", "platform-owner"} {
		t.Run(change, func(t *testing.T) {
			rig, subject := newClaudeLoginRig(t)
			_, err := rig.server.startClaudeLogin(t.Context(), "", "owner", "initially-blocked", 80, 24)
			require.Error(t, err)
			require.NoDirExists(t, filepath.Join(rig.home, ".config", "pw", "claude-code", "accounts", "initially-blocked"))
			require.NoError(t, settings.SaveCodeRemoteStart(true))
			login, err := rig.server.startClaudeLogin(t.Context(), "", "owner", "work", 80, 24)
			require.NoError(t, err)
			awaitClaudeLogin(t, login, false)
			switch change {
			case "remote-start":
				require.NoError(t, settings.SaveCodeRemoteStart(false))
			case "managed-policy":
				rig.claudeDisabled.Store(true)
			case "platform-owner":
				subject.Store("user:another@platform.test")
			}
			_, err = rig.server.claudeLogins.access(t.Context(), login.info.Id, "owner")
			require.Error(t, err)
			require.True(t, login.finished())
			state, _, _ := login.snapshot(0)
			require.Equal(t, "canceled", state.Login.Status)
		})
	}
}

func TestClaudeLoginServiceSurvivesUnreachablePolicyCheck(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	require.NoError(t, settings.SaveCodeRemoteStart(true))
	login, err := rig.server.startClaudeLogin(t.Context(), "", "owner", "work", 80, 24)
	require.NoError(t, err)
	awaitClaudeLogin(t, login, false)
	rig.server.newClient = func() (*parallelworks.Client, error) {
		return nil, errors.New("credential resolver unavailable")
	}
	_, err = rig.server.claudeLogins.access(t.Context(), login.info.Id, "owner")
	require.Error(t, err)
	require.False(t, login.finished())
}

func TestClaudeLoginServiceUsesSessionControlWithoutChangingConversation(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	ls.agent.SetPermissionModeByName(t.Context(), "accept-edits")
	ls.agent.SetRemoteControl(false)
	_, err := rig.server.startClaudeLogin(t.Context(), id, "owner", "work", 80, 24)
	require.Error(t, err)
	ls.agent.SetRemoteControl(true)
	before, model, account := ls.agent.snapshotMessages(), ls.agent.Model(), ls.agent.ClaudeAccount()
	login, err := rig.server.startClaudeLogin(t.Context(), id, "owner", "work", 80, 24)
	require.NoError(t, err)
	awaitClaudeLogin(t, login, false)
	require.False(t, loadRemotePolicy().remoteStart)
	require.Equal(t, before, ls.agent.snapshotMessages())
	require.Equal(t, model, ls.agent.Model())
	require.Equal(t, account, ls.agent.ClaudeAccount())
	input, output := ls.agent.UsageTokens()
	require.Zero(t, input+output)
	ls.agent.SetPermissionModeByName(t.Context(), "bypass-permissions")
	_, err = rig.server.claudeLogins.access(t.Context(), login.info.Id, "owner")
	require.Error(t, err)
	require.True(t, login.finished())
}

func TestClaudeLoginServiceLimitsAndShutdown(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	require.NoError(t, settings.SaveCodeRemoteStart(true))
	var all []*loginRecord
	for _, account := range []string{"first", "second", "third", "fourth"} {
		login, err := rig.server.startClaudeLogin(t.Context(), "", "owner", account, 80, 24)
		require.NoError(t, err)
		all = append(all, login)
	}
	_, err := rig.server.startClaudeLogin(t.Context(), "", "owner", "fifth", 80, 24)
	require.ErrorIs(t, err, errClaudeLoginLimit)
	require.NoDirExists(t, filepath.Join(rig.home, ".config", "pw", "claude-code", "accounts", "fifth"))
	rig.server.shutdownAll("other")
	for _, login := range all {
		require.True(t, login.finished())
		state, _, _ := login.snapshot(0)
		require.Equal(t, "canceled", state.Login.Status)
	}
	_, err = rig.server.startClaudeLogin(t.Context(), "", "owner", "after-close", 80, 24)
	require.ErrorIs(t, err, errSessionClosed)
}

// A window can close while its sign-in is still being started, and then nobody would answer it.
func TestClaudeLoginServiceCallsOffAStartNobodyWaitsFor(t *testing.T) {
	// early says that the request ends ahead of the CLI's own start, not as that is done.
	for name, early := range map[string]bool{"as it starts": true, "as it is done starting": false} {
		t.Run(name, func(t *testing.T) {
			rig, _ := newClaudeLoginRig(t)
			require.NoError(t, settings.SaveCodeRemoteStart(true))
			request, end := context.WithCancel(t.Context())
			logins := rig.server.claudeLogins
			start, called := logins.cli.start, false
			var terminal *logincli.Terminal
			logins.cli.start = func(ctx context.Context, account string, columns, rows uint16) (*logincli.Terminal, func(context.Context) (string, error), error) {
				if early {
					end()
					select {
					case <-ctx.Done():
						called = true
					case <-time.After(5 * time.Second):
					}
					return nil, nil, errors.New("not started")
				}
				var signedIn func(context.Context) (string, error)
				var err error
				terminal, signedIn, err = start(ctx, account, columns, rows)
				end()
				return terminal, signedIn, err
			}
			login, err := rig.server.startClaudeLogin(request, "", "owner", "work", 80, 24)
			require.Error(t, err)
			require.Nil(t, login)
			require.False(t, logins.running())
			if early {
				require.True(t, called, "the start went on")
				return
			}
			require.ErrorIs(t, err, context.Canceled)
			state, _ := terminal.Snapshot(0)
			require.True(t, state.Finished, "the sign-in went on")
			logins.cli.start = start
			login, err = rig.server.startClaudeLogin(t.Context(), "", "owner", "work", 80, 24)
			require.NoError(t, err)
			awaitClaudeLogin(t, login, false)
		})
	}
}

// An error that isn't worded for whoever asks can name a path on this computer, which is for the daemon's log.
func TestALoginThatCannotStartSaysWhy(t *testing.T) {
	const refused, failed = "Claude Code sign-in could not start: operation not permitted; try again", "Claude Code sign-in could not start; the piko daemon log has the details"
	for name, tc := range map[string]struct {
		err    error
		status int
		says   string
		logged bool
	}{
		"refused by the system":   {&fs.PathError{Op: "fork/exec", Path: "/home/owner/bin/claude", Err: syscall.EPERM}, http.StatusInternalServerError, refused, true},
		"refused a terminal":      {syscall.EPERM, http.StatusInternalServerError, refused, true},
		"another system error":    {&fs.PathError{Op: "open", Path: "/home/owner/ptmx", Err: syscall.ENOENT}, http.StatusInternalServerError, failed, true},
		"as Windows reports it":   {fmt.Errorf("starting %q: %w", `C:\Users\owner\claude.exe`, syscall.Errno(5)), http.StatusInternalServerError, failed, true},
		"a folder open to others": {errors.New("/home/owner/.config/pw keeps mode -rwxr-xr-x after a chmod to -rwx------"), http.StatusInternalServerError, failed, true},
		"called off":              {fmt.Errorf("lock /home/owner/.config/pw/profiles: %w", context.Canceled), http.StatusInternalServerError, "context canceled", false},
		"already explained":       {problems.ClaudeAccountNameTaken.New("taken").WithCause(&fs.PathError{Op: "mkdir", Path: "/home/owner", Err: fs.ErrExist}), http.StatusConflict, "taken", false},
	} {
		t.Run(name, func(t *testing.T) {
			rig, _ := newClaudeLoginRig(t)
			rig.server.claudeLogins.cli.start = func(context.Context, string, uint16, uint16) (*logincli.Terminal, func(context.Context) (string, error), error) {
				return nil, nil, tc.err
			}
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/claude-code/logins", strings.NewReader(`{"account":"work","columns":80,"rows":24}`))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			// The daemon's log is its stderr.
			log := capturePipe(t, &os.Stderr, func() { rig.server.handler().ServeHTTP(response, request) })
			require.Equal(t, tc.status, response.Code, response.Body.String())
			require.Contains(t, response.Body.String(), tc.says)
			require.NotContains(t, response.Body.String(), "owner")
			require.Equal(t, tc.logged, strings.Contains(log, tc.err.Error()), "log: %s", log)
		})
	}
}

func TestClaudeLoginServiceChecksOfficialSignInStatus(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	t.Setenv("PW_CLAUDE_AUTH_SIGNED_OUT", "1")
	login, err := rig.server.startClaudeLogin(t.Context(), "", "", "work", 80, 24)
	require.NoError(t, err)
	awaitClaudeLogin(t, login, false)
	_, err = login.terminal.Write([]byte("confirm\n"))
	require.NoError(t, err)
	awaitClaudeLogin(t, login, true)
	state, _, _ := login.snapshot(0)
	require.Equal(t, 0, state.Login.ExitCode)
	require.Equal(t, "failed", state.Login.Status)
}

func TestClaudeLoginServiceClearingStopsOnlyItsSessionLogin(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	require.NoError(t, settings.SaveCodeRemoteStart(true))
	id := rig.newSession(t)
	ls := rig.server.get(id)
	ls.agent.SetPermissionModeByName(t.Context(), "accept-edits")
	ls.agent.SetRemoteControl(true)
	scoped, err := rig.server.startClaudeLogin(t.Context(), id, "owner", "session-profile", 80, 24)
	require.NoError(t, err)
	other, err := rig.server.startClaudeLogin(t.Context(), "", "owner", "machine-profile", 80, 24)
	require.NoError(t, err)
	awaitClaudeLogin(t, scoped, false)
	awaitClaudeLogin(t, other, false)
	_, _, err = rig.server.clearSession(t.Context(), id, false, "")
	require.NoError(t, err)
	require.True(t, scoped.finished())
	require.False(t, other.finished())
	state, _, _ := scoped.snapshot(0)
	require.Equal(t, "canceled", state.Login.Status)
}

func TestClaudeLoginServiceClearCannotStrandAStartingLogin(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	ls.agent.SetPermissionModeByName(t.Context(), "accept-edits")
	ls.agent.SetRemoteControl(true)
	start := make(chan struct{})
	var login *loginRecord
	var startErr, clearErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		login, startErr = rig.server.startClaudeLogin(t.Context(), id, "owner", "racing-profile", 80, 24)
	})
	wg.Go(func() {
		<-start
		_, _, clearErr = rig.server.clearSession(t.Context(), id, false, "")
	})
	close(start)
	wg.Wait()
	require.NoError(t, clearErr)
	if startErr != nil {
		require.True(t, errors.Is(startErr, errSessionClosed) || strings.Contains(startErr.Error(), "not live"), "%v", startErr)
		return
	}
	require.NotNil(t, login)
	require.True(t, login.finished())
	state, _, _ := login.snapshot(0)
	require.Equal(t, "canceled", state.Login.Status)
}

func TestClaudeLoginServiceBoundsCompletedResults(t *testing.T) {
	rig, _ := newClaudeLoginRig(t)
	var all []*loginRecord
	for range 17 {
		login, err := rig.server.startClaudeLogin(t.Context(), "", "", "work", 80, 24)
		require.NoError(t, err)
		awaitClaudeLogin(t, login, false)
		_, err = login.terminal.Write([]byte("confirm\n"))
		require.NoError(t, err)
		awaitClaudeLogin(t, login, true)
		all = append(all, login)
	}
	var evicted int
	for _, login := range all[:16] {
		_, err := rig.server.claudeLogins.find(login.info.Id, "")
		if errors.Is(err, errClaudeLoginNotFound) {
			evicted++
		} else {
			require.NoError(t, err)
		}
	}
	require.Equal(t, 1, evicted)
	last := all[16]
	retained, err := rig.server.claudeLogins.find(last.info.Id, "")
	require.NoError(t, err)
	require.Same(t, last, retained)
	state, _, _ := last.snapshot(0)
	require.Equal(t, "signed_in", state.Login.Status)
}
