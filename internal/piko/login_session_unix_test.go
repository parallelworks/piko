//go:build !windows

package piko

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/process"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

func TestDaemonWithoutALoginSessionHandsOverToADaemonTheClientStarts(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	stubLoginSessionEnded(t, true)
	s, _, served := serveUpdatableDaemon(t, t.Context())
	ls := hostedSession(t, s)
	setTurnActive(ls, true)

	require.NoError(t, takeOverDaemon(t.Context()))
	status, err := DaemonStatus(t.Context())
	require.NoError(t, err)
	require.NotEqual(t, os.Getpid(), status.Pid, "the old daemon still answers on the socket")
	require.Empty(t, status.Health)
	require.Equal(t, serverapi.SessionStatusRunning, daemonSessionStatus(t, ls.id), "the turn under way stops reaching its windows")
	select {
	case err := <-served:
		t.Fatalf("the old daemon exited mid-turn: %v", err)
	default:
	}

	setTurnActive(ls, false)
	awaitServed(t, served, "the old daemon did not exit once its turn ended")
	require.Equal(t, serverapi.SessionStatusIdle, daemonSessionStatus(t, ls.id))
}

func TestDaemonWithItsLoginSessionRefusesToHandOver(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	stubLoginSessionEnded(t, false)
	_, _, served := serveUpdatableDaemon(t, t.Context())

	err := takeOverDaemon(t.Context())
	require.ErrorContains(t, err, "this daemon still has its login session")
	status, err := DaemonStatus(t.Context())
	require.NoError(t, err)
	require.Equal(t, os.Getpid(), status.Pid)
	stopServedDaemon(t, served)
}

func stopServedDaemon(t *testing.T, served <-chan error) {
	t.Helper()
	stopped, err := shutdownDaemon(t.Context())
	require.NoError(t, err)
	require.True(t, stopped)
	awaitServed(t, served, "the daemon did not stop")
}

func TestDaemonStopsTheDaemonAClientStartedWhenTheClientGoesAway(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	stubLoginSessionEnded(t, true)
	s, _, served := serveUpdatableDaemon(t, t.Context())

	var started *exec.Cmd
	clientGone := make(chan struct{})
	go func() {
		defer close(clientGone)
		_ = takeOverDaemonWith(t.Context(), func(ctx context.Context, _ string, _ []string, _ string, _ []*os.File, announce func(int) error) (<-chan error, error) {
			var err error
			if started, err = startStandInDaemon(t, ctx); err != nil {
				return nil, err
			}
			if err := announce(started.Process.Pid); err != nil {
				return nil, err
			}
			runtime.Goexit()
			return nil, nil
		})
	}()
	<-clientGone
	require.NotNil(t, started)

	exited := make(chan struct{})
	go func() { _ = started.Wait(); close(exited) }()
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon a client started outlived the handoff it was started for")
	}
	require.False(t, process.Alive(started.Process.Pid))
	testwait.Within(t, 5*time.Second, "the old daemon to take handoffs again", func() bool { return !s.handingOver.Load() })
	status, err := DaemonStatus(t.Context())
	require.NoError(t, err)
	require.Equal(t, os.Getpid(), status.Pid)
	require.Equal(t, serverapi.HealthLoginSessionEnded, status.Health)
	stopServedDaemon(t, served)
}

func TestDaemonLeavesAPidAloneOnceTheClientStoppedItsDaemon(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	stubLoginSessionEnded(t, true)
	s, _, served := serveUpdatableDaemon(t, t.Context())

	var started *exec.Cmd
	err := takeOverDaemonWith(t.Context(), func(ctx context.Context, _ string, _ []string, _ string, _ []*os.File, announce func(int) error) (<-chan error, error) {
		var err error
		if started, err = startStandInDaemon(t, ctx); err != nil {
			return nil, err
		}
		if err := announce(started.Process.Pid); err != nil {
			return nil, err
		}
		return nil, errors.New("the daemon did not start")
	})
	require.Error(t, err)

	testwait.Within(t, 5*time.Second, "the old daemon to take handoffs again", func() bool { return !s.handingOver.Load() })
	require.True(t, process.Alive(started.Process.Pid), "the client already stopped and reaped its daemon, so its pid may be another process's by now")
	stopServedDaemon(t, served)
}

func startStandInDaemon(t *testing.T, ctx context.Context) (*exec.Cmd, error) {
	cmd := exec.CommandContext(context.WithoutCancel(ctx), "sleep", "60")
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd, nil
}

func TestClientWhoseHandoffFailsReplacesTheDaemonOnlyWhenIdle(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   serverapi.Status
		replaced bool
	}{
		{name: "idle", status: serverapi.Status{Pid: os.Getpid()}, replaced: true},
		{name: "busy", status: serverapi.Status{Pid: os.Getpid(), Busy: true}},
		{name: "already moved by another client", status: serverapi.Status{Pid: 42}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			setShortStateDir(t)
			stubLoginSessionEnded(t, false)
			_, _, served := serveUpdatableDaemon(t, t.Context())
			tc.status.Health = serverapi.HealthLoginSessionEnded

			require.NoError(t, moveOffEndedLoginSession(t.Context(), &tc.status))
			if !tc.replaced {
				status, err := DaemonStatus(t.Context())
				require.NoError(t, err)
				require.Equal(t, os.Getpid(), status.Pid)
				stopServedDaemon(t, served)
				return
			}
			awaitServed(t, served, "the idle daemon was left running")
			status, err := DaemonStatus(t.Context())
			require.NoError(t, err)
			require.NotEqual(t, os.Getpid(), status.Pid)
		})
	}
}

func TestDaemonRefusesASuccessorLackingABackendItsSessionsUse(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	stubLoginSessionEnded(t, true)
	s, _, served := serveUpdatableDaemon(t, t.Context())
	hostedSession(t, s).agent.SetModel(serverapi.ClaudeModelPrefix + "sonnet")

	client, err := DaemonClient()
	require.NoError(t, err)
	defer client.CloseIdleConnections()
	body, err := json.Marshal(successorBody{Executable: "/usr/local/bin/pw", Backends: []string{backendNative}})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://daemon/v1/daemon/successor", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", successorUpgrade)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusConflict, resp.StatusCode)
	require.Contains(t, decodeDaemonError(resp), "lacks the "+backendClaudeCode+" backend")

	require.False(t, s.handingOver.Load())
	status, err := DaemonStatus(t.Context())
	require.NoError(t, err)
	require.Equal(t, os.Getpid(), status.Pid)
	stopServedDaemon(t, served)
}
