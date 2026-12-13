package code

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/internal/auth"
	"github.com/stretchr/testify/require"
)

// upgradeOverTheDaemon is a real daemon whose /upgrade downloads only when the test releases it, and a window on it with no session yet.
func upgradeOverTheDaemon(t *testing.T) (*ClientRunner, *appServer, *httptest.Server, *upgradeFake) {
	t.Helper()
	asRunningPw(t, "v7.62.0", "v7.62.0")
	interval := pwFollowInterval
	t.Cleanup(func() { pwFollowInterval = interval })
	pwFollowInterval = 5 * time.Millisecond

	s, srv := newTestServer(t)
	f := newUpgradeFake(t)
	s.updates = f.updater(t)
	r := &ClientRunner{
		ctx:  t.Context(),
		conn: dialTestDaemon(srv),
		// An attached window: it never reopens on this test binary.
		remote: true,
		ui:     make(chan any, 64),
	}
	return r, s, srv, f
}

func dialTestDaemon(srv *httptest.Server) *daemonConn {
	addr := srv.Listener.Addr().String()
	return newDaemonConn(func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", addr) })
}

type upgradeOutcome struct {
	result tui.PwUpgradeResult
	err    error
}

func upgradeInBackground(t *testing.T, r *ClientRunner) chan upgradeOutcome {
	done := make(chan upgradeOutcome, 1)
	go func() {
		result, err := r.UpgradePw(t.Context())
		done <- upgradeOutcome{result, err}
	}()
	return done
}

func waitForWindowProgress(t *testing.T, r *ClientRunner, want tui.PwUpgradeProgressMsg) {
	t.Helper()
	require.Eventually(t, func() bool {
		for {
			select {
			case msg := <-r.ui:
				if p, ok := msg.(tui.PwUpgradeProgressMsg); ok && p == want {
					return true
				}
			default:
				return false
			}
		}
	}, 5*time.Second, 5*time.Millisecond, "the window never saw %+v", want)
}

func TestUpgradeWorksInAWindowWithNoSessionYet(t *testing.T) {
	r, _, _, f := upgradeOverTheDaemon(t)
	require.Empty(t, r.currentSession())
	done := upgradeInBackground(t, r)

	waitForWindowProgress(t, r, tui.PwUpgradeProgressMsg{Version: "v7.64.0", Percent: 40})
	close(f.release)
	got := <-done
	require.NoError(t, got.err)
	require.True(t, strings.HasPrefix(got.result.Answer, "Installed pw v7.64.0. "), "answer = %q", got.result.Answer)
}

func TestUpgradeTellsTheWindowWhyTheInstallFailed(t *testing.T) {
	r, _, _, f := upgradeOverTheDaemon(t)
	f.downloadErr = os.ErrDeadlineExceeded
	done := upgradeInBackground(t, r)
	waitForWindowProgress(t, r, tui.PwUpgradeProgressMsg{Version: "v7.64.0", Percent: 40})
	close(f.release)
	got := <-done
	require.NoError(t, got.err)
	require.Equal(t, "Could not install pw v7.64.0: "+os.ErrDeadlineExceeded.Error(), got.result.Answer)
}

func TestUpgradeShowsTheDaemonsAnswerWhenThereIsNothingToInstall(t *testing.T) {
	r, _, _, f := upgradeOverTheDaemon(t)
	f.onDisk, f.updates.Pending = pwVersion{"v7.62.0", "v7.62.0"}, nil
	result, err := r.UpgradePw(t.Context())
	require.NoError(t, err)
	require.Equal(t, tui.PwUpgradeResult{Answer: "pw v7.62.0 is the newest; there's nothing to install."}, result)
}

func TestUpgradeOnADaemonThatPredatesIt(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	r := &ClientRunner{ctx: t.Context(), conn: dialTestDaemon(srv), ui: make(chan any, 4)}
	result, err := r.UpgradePw(t.Context())
	require.NoError(t, err)
	require.Contains(t, result.Answer, "predates /upgrade. Run `pw upgrade` instead.")
}

// The web runs /upgrade as a command on the session it drives, and that session hears how it went.
func TestUpgradeOnASessionTellsTheSession(t *testing.T) {
	_, s, srv, f := upgradeOverTheDaemon(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)

	out, err := dialTestDaemon(srv).command(t.Context(), ls.currentId(), "upgrade", "")
	require.NoError(t, err)
	require.Equal(t, "Installing pw v7.64.0.", out.Output)

	close(f.release)
	require.Eventually(t, func() bool {
		return slices.ContainsFunc(sessionNotices(ls), func(n string) bool { return strings.HasPrefix(n, "Installed pw v7.64.0. ") })
	}, 5*time.Second, 5*time.Millisecond, "the session never heard the install went through")
}

func TestUpgradeRouteRefusesARemoteOrigin(t *testing.T) {
	_, _, srv, _ := upgradeOverTheDaemon(t)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/upgrade", nil)
	require.NoError(t, err)
	req.Header.Set("X-PW-User", "someone")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestFollowedOutcome(t *testing.T) {
	require.Equal(t, "pw v7.64.0 is still being installed.", followedOutcome("v7.64.0", nil))
	failed := &serverapi.Status{Os: "linux", Update: &serverapi.PwUpdate{Version: "v7.64.0", State: serverapi.PwUpdateAvailable, Error: "download: status 502"}}
	require.Equal(t, "Could not install pw v7.64.0: download: status 502", followedOutcome("v7.64.0", failed))
	moved := &serverapi.Status{Os: "linux"}
	require.Equal(t, "Installed pw v7.64.0. piko moves this computer's sessions onto it as each finishes what it's doing.", followedOutcome("v7.64.0", moved))
	onWindows := &serverapi.Status{Os: "windows", Update: &serverapi.PwUpdate{Version: "v7.64.0", State: serverapi.PwUpdateInstalled}}
	require.Equal(t, "Installed pw v7.64.0. piko switches to it once no session on this computer is open.", followedOutcome("v7.64.0", onWindows))
}

func sessionNotices(ls *liveSession) []string {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	var notices []string
	for _, ev := range ls.events {
		if ev.Type == "notice" {
			notices = append(notices, ev.Content)
		}
	}
	return notices
}

func TestReopenOnlyOnANewerPwOnDisk(t *testing.T) {
	running := pwVersion{"v7.142.0", "v7.142.0-build.3"}
	onDisk := func(v pwVersion, err error) func() (pwVersion, error) {
		return func() (pwVersion, error) { return v, err }
	}
	tests := []struct {
		name   string
		disk   func() (pwVersion, error)
		want   string
		reopen bool
	}{
		{"a newer release", onDisk(pwVersion{"v7.143.0", "v7.143.0-build.1"}, nil), "v7.143.0", true},
		{"a newer canary build of the same release", onDisk(pwVersion{"v7.142.0", "v7.142.0-build.4"}, nil), "v7.142.0-build.4", true},
		{"the same pw", onDisk(running, nil), "", false},
		{"an older pw", onDisk(pwVersion{"v7.141.0", "v7.141.0"}, nil), "", false},
		{"a pw that can't say", onDisk(pwVersion{}, os.ErrNotExist), "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := reopenOn(running, tt.disk)
			require.Equal(t, tt.reopen, ok)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestResumeArgsReopenTheSessionOnTheSamePlatform(t *testing.T) {
	oldContext, oldHost := auth.ContextOverride, auth.PlatformHostOverride
	t.Cleanup(func() { auth.ContextOverride, auth.PlatformHostOverride = oldContext, oldHost })
	id := "20261123-151500-1a2b3c4d"

	auth.ContextOverride, auth.PlatformHostOverride = "", ""
	require.Equal(t, []string{"code", "--resume=" + id}, sessionSpec{}.resumeArgs(id))

	auth.ContextOverride, auth.PlatformHostOverride = "work", "canary.example.com"
	require.Equal(t, []string{"code", "--resume=" + id, "--context", "work", "--platform-host", "canary.example.com"}, sessionSpec{}.resumeArgs(id))
	require.Equal(t, []string{"code", "attach", "--context", "work", "--platform-host", "canary.example.com", "mycluster/" + id}, sessionSpec{resource: "mycluster"}.resumeArgs(id))

	auth.ContextOverride, auth.PlatformHostOverride = "", ""
	require.Equal(t, []string{"code", "--resume=" + id, "--dangerously-skip-permissions"}, sessionSpec{bypassCycle: true}.resumeArgs(id), "the reopened window lost bypass from its shift+tab cycle")
}
