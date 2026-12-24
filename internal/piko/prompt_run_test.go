package piko

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const promptRunServer = `{"command":"touch started; sleep 300","description":"dev server","run_in_background":true}`

// promptRunRig answers a prompt by starting a server in the background, and then with the reply finish gives.
func promptRunRig(t *testing.T, finish func(workflowRequest) workflowReply) (*clientTestRig, *liveSession) {
	t.Helper()
	var turns atomic.Int32
	return workflowRig(t, "native", func(request workflowRequest) workflowReply {
		if strings.Contains(request.Body, namingMarker) {
			return workflowReply{Text: "Dev server"}
		}
		if turns.Add(1) == 1 {
			return workflowReply{Tool: "Bash", Arguments: promptRunServer}
		}
		assert.Contains(t, request.Body, "This run sends one prompt and exits, and stops bash-", "the model was told to end its turn and wait")
		return finish(request)
	})
}

func runPrompt(t *testing.T, ctx context.Context, rig *clientTestRig, resumeId, prompt string) (stderr string, err error) {
	t.Helper()
	previousPrompt, previousFormat := flagPrompt, flagOutputFormat
	flagPrompt, flagOutputFormat = prompt, "text"
	t.Cleanup(func() { flagPrompt, flagOutputFormat = previousPrompt, previousFormat })
	spec := sessionSpec{workspace: rig.ws, resumeId: resumeId, create: serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", PermissionMode: "bypass-permissions"}}
	stderr = capturePipe(t, &os.Stderr, func() {
		captureStdout(t, func() { err = runOneShot(ctx, newDaemonConn(rig.dial), spec) })
	})
	return stderr, err
}

// promptRunCommands are the commands of the sessions rig hosts that a prompt run started.
func promptRunCommands(rig *clientTestRig) (tasks []*shellTask) {
	rig.server.mu.Lock()
	defer rig.server.mu.Unlock()
	for _, ls := range rig.server.sessions {
		for _, task := range ls.agent.shellTasks.List() {
			if task.ofPromptRun {
				tasks = append(tasks, task)
			}
		}
	}
	return tasks
}

func requireStopped(t *testing.T, tasks []*shellTask) {
	t.Helper()
	require.Len(t, tasks, 1)
	status, _ := tasks[0].snapshot()
	require.Equal(t, shellKilled, status)
	select {
	case <-tasks[0].done:
	default:
		t.Fatal("the run exited before its command was gone")
	}
}

func TestAPromptRunStopsItsBackgroundCommandsAsItExits(t *testing.T) {
	rig, _ := promptRunRig(t, func(workflowRequest) workflowReply { return workflowReply{Text: "the server is up"} })
	stderr, err := runPrompt(t, t.Context(), rig, "", "start the dev server")
	require.NoError(t, err)
	tasks := promptRunCommands(rig)
	requireStopped(t, tasks)
	require.Nil(t, tasks[0].saved, "a daemon that crashed would leave the command to the next one")
	require.Contains(t, stderr, "Stopped background commands still running at the end of this run: bash-1 (dev server)")
}

func TestAnInterruptedPromptRunStopsItsBackgroundCommands(t *testing.T) {
	ctx, interrupt := context.WithCancel(t.Context())
	rig, _ := promptRunRig(t, func(request workflowRequest) workflowReply {
		interrupt()
		<-request.Context.Done()
		return workflowReply{}
	})
	_, err := runPrompt(t, ctx, rig, "", "start the dev server")
	require.Error(t, err)
	requireStopped(t, promptRunCommands(rig))
}

func TestAPromptRunLeavesTheSessionsOwnCommands(t *testing.T) {
	rig, ls := promptRunRig(t, func(workflowRequest) workflowReply { return workflowReply{Text: "the server is up"} })
	own := startBackgroundShell(t, ls, "sleep 300")

	stderr, err := runPrompt(t, t.Context(), rig, ls.id, "start the dev server")
	require.NoError(t, err)
	status, _ := own.snapshot()
	require.Equal(t, shellRunning, status, "the run stopped a command it didn't start:\n%s", stderr)
	require.False(t, own.ofPromptRun)
	requireStopped(t, promptRunCommands(rig))
}

// A run that is killed says no goodbye. Its turn goes on in the daemon, and may be using its commands until it ends.
func TestAKilledPromptRunsCommandsLastUntilItsTurnEnds(t *testing.T) {
	release := make(chan struct{})
	rig, ls := promptRunRig(t, func(request workflowRequest) workflowReply {
		select {
		case <-release:
		case <-request.Context.Done():
		}
		return workflowReply{Text: "the server is up"}
	})
	conn := newDaemonConn(rig.dial)
	feed, err := conn.dialPromptRunEvents(t.Context(), ls.id, 0)
	require.NoError(t, err)
	_, err = conn.sendMessage(t.Context(), ls.id, serverapi.MessageRequest{Text: "start the dev server", Unattended: true})
	require.NoError(t, err)
	testwait.Within(t, 15*time.Second, "the command to start", func() bool {
		_, err := os.Stat(filepath.Join(rig.ws, "started"))
		return err == nil
	})
	require.NoError(t, feed.Close())

	testwait.Within(t, 15*time.Second, "the daemon to notice", func() bool { return !ls.watched() })
	testwait.Never(t, 500*time.Millisecond, "the command stopping under the turn using it", func() bool { return ls.agent.shellTasks.Running() == 0 })
	close(release)
	testwait.Within(t, 15*time.Second, "the command to stop once the turn ended", func() bool { return ls.agent.shellTasks.Running() == 0 })
	require.Zero(t, ls.agent.shellTasks.promptRuns.Load())
}

func TestAPromptRunKilledWhileItsPromptIsQueuedStillOwnsItsCommands(t *testing.T) {
	ahead, finish := make(chan struct{}), make(chan struct{})
	hold := func(request workflowRequest, until <-chan struct{}) {
		select {
		case <-until:
		case <-request.Context.Done():
		}
	}
	rig, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
		switch {
		case !strings.Contains(request.Body, "start the dev server"):
			hold(request, ahead)
			return workflowReply{Text: "looked around"}
		case !strings.Contains(request.Body, "Command running in background with ID"):
			return workflowReply{Tool: "Bash", Arguments: promptRunServer}
		}
		hold(request, finish)
		return workflowReply{Text: "the server is up"}
	})
	conn := newDaemonConn(rig.dial)
	_, err := conn.sendMessage(t.Context(), ls.id, serverapi.MessageRequest{Text: "look around"})
	require.NoError(t, err)
	feed, err := conn.dialPromptRunEvents(t.Context(), ls.id, 0)
	require.NoError(t, err)
	sent, err := conn.sendMessage(t.Context(), ls.id, serverapi.MessageRequest{Text: "start the dev server", Unattended: true})
	require.NoError(t, err)
	require.True(t, sent.Queued)
	require.NoError(t, feed.Close())
	testwait.Within(t, 15*time.Second, "the daemon to notice", func() bool { return !ls.watched() })

	close(ahead)
	testwait.Within(t, 15*time.Second, "the queued prompt to start its command", func() bool { return ls.agent.shellTasks.Running() == 1 })
	tasks := promptRunCommands(rig)
	require.Len(t, tasks, 1, "the killed run's command isn't tied to it, so nothing would stop it")
	testwait.Never(t, 300*time.Millisecond, "the command stopping under the turn using it", func() bool { return ls.agent.shellTasks.Running() == 0 })
	close(finish)
	select {
	case <-tasks[0].done:
	case <-time.After(15 * time.Second):
		t.Fatal("the command went on after the run's turn ended")
	}
	requireStopped(t, tasks)
	require.Zero(t, ls.agent.shellTasks.promptRuns.Load())
}

func TestAnApprovalAheadOfAKilledRunsQueuedPromptDoesNotEndTheWait(t *testing.T) {
	ls, feed, task := followTurn(t)
	ls.mu.Lock()
	ls.approvals["approval"] = &pendingApproval{req: serverapi.ApprovalRequest{Id: "approval", CreatedAt: time.Now()}, cancelled: make(chan struct{})}
	ls.queued = append(ls.queued, turnPrompt{text: "start the dev server", unattended: true})
	ls.mu.Unlock()
	require.NoError(t, feed.Close())
	testwait.Within(t, 15*time.Second, "the daemon to notice", func() bool { return !ls.watched() })
	testwait.Never(t, 300*time.Millisecond, "the run losing its tie before its prompt started", func() bool { return ls.agent.shellTasks.promptRuns.Load() == 0 })

	ls.mu.Lock()
	ls.queued = nil
	ls.mu.Unlock()
	requireStopsDuringTheTurn(t, ls, task)
}

// followTurn opens a prompt run's feed on a session in the middle of a turn that started a command.
func followTurn(t *testing.T) (ls *liveSession, feed *websocket.Conn, task *shellTask) {
	t.Helper()
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls = rig.server.get(id)
	feed, err := newDaemonConn(rig.dial).dialPromptRunEvents(t.Context(), id, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = feed.Close() })
	testwait.Within(t, 15*time.Second, "the run to be followed", ls.watched)
	ls.mu.Lock()
	ls.turnActive, ls.turnStartedAt = true, time.Now()
	ls.mu.Unlock()
	t.Cleanup(func() { setTurnActive(ls, false) })
	task = startBackgroundShell(t, ls, "sleep 300")
	require.True(t, task.ofPromptRun)
	return ls, feed, task
}

func requireStopsDuringTheTurn(t *testing.T, ls *liveSession, task *shellTask) {
	t.Helper()
	testwait.Within(t, 15*time.Second, "the command to stop", func() bool {
		status, _ := task.snapshot()
		return status == shellKilled && ls.agent.shellTasks.promptRuns.Load() == 0
	})
	_, active := ls.turnStarted()
	require.True(t, active, "the command stopped only because the turn ended")
}

func TestAKilledPromptRunsCommandsDoNotWaitForAnApprovalNobodyGives(t *testing.T) {
	ls, feed, task := followTurn(t)
	ls.mu.Lock()
	ls.approvals["approval"] = &pendingApproval{req: serverapi.ApprovalRequest{Id: "approval", CreatedAt: time.Now()}, cancelled: make(chan struct{})}
	ls.mu.Unlock()
	require.NoError(t, feed.Close())
	requireStopsDuringTheTurn(t, ls, task)
}

func TestAKilledPromptRunDoesNotClaimTheNextTurnsCommands(t *testing.T) {
	ls, feed, task := followTurn(t)
	require.NoError(t, feed.Close())
	testwait.Within(t, 15*time.Second, "the daemon to notice", func() bool { return !ls.watched() })
	testwait.Never(t, 300*time.Millisecond, "the command stopping under the turn using it", func() bool {
		status, _ := task.snapshot()
		return status != shellRunning
	})
	ls.mu.Lock()
	ls.turnStartedAt = ls.turnStartedAt.Add(time.Minute) // The turn queued behind it took the slot over.
	ls.mu.Unlock()
	requireStopsDuringTheTurn(t, ls, task)
	require.False(t, startBackgroundShell(t, ls, "sleep 300").ofPromptRun)
}

func TestAPromptRunWhoseFeedIsDroppedLearnsItAtOnce(t *testing.T) {
	ls, feed, task := followTurn(t)
	for watcher := range ls.takeWatchers() {
		close(watcher)
	}
	require.NoError(t, feed.SetReadDeadline(time.Now().Add(10*time.Second)))
	for {
		_, _, err := feed.ReadMessage()
		if err == nil {
			continue
		}
		timeout, ok := errors.AsType[net.Error](err)
		require.False(t, ok && timeout.Timeout(), "the run was left waiting on a dead feed")
		break
	}
	status, _ := task.snapshot()
	require.Equal(t, shellRunning, status, "the turn still using the command lost it")
	_, active := ls.turnStarted()
	require.True(t, active)
}

func TestARemoteCallerFollowsNoPromptRun(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/sessions/"+id+"/events?run="+serverapi.FeedOfPromptRun, nil)
	run := rig.server.followPromptRun(id, request)
	require.NotNil(t, run)
	run.leave()
	request.Header.Set(serverapi.UserHeader, "someone")
	require.Nil(t, rig.server.followPromptRun(id, request))
}

func TestAnotherFeedsCommandsOutliveIt(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	feed, err := newDaemonConn(rig.dial).dialEvents(t.Context(), id, 0)
	require.NoError(t, err)
	ls := rig.server.get(id)
	testwait.Within(t, 15*time.Second, "the window to open", ls.watched)
	task := startBackgroundShell(t, ls, "sleep 300")
	require.NoError(t, feed.Close())
	testwait.Within(t, 15*time.Second, "the window to close", func() bool { return !ls.watched() })
	testwait.Never(t, 300*time.Millisecond, "a closed window stopping a command", func() bool {
		status, _ := task.snapshot()
		return status != shellRunning
	})
}
