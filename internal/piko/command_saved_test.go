package piko

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const waitForRelease = "while [ ! -f release ]; do sleep 0.05; done; printf background-workflow-evidence"

// startReleasedCommand has the session's model start a command that ends once the workspace holds a release file, and
// closes its window. The model's third request has to carry the command's result.
func startReleasedCommand(t *testing.T, backend string) (rig *clientTestRig, ls *liveSession, turns *atomic.Int32) {
	t.Helper()
	turns = &atomic.Int32{}
	rig, ls = workflowRig(t, backend, func(request workflowRequest) workflowReply {
		if strings.Contains(request.Body, namingMarker) {
			return workflowReply{Text: "Background task"}
		}
		switch turns.Add(1) {
		case 1:
			return workflowReply{Tool: "Bash", Arguments: `{"command":"` + waitForRelease + `","run_in_background":true}`}
		case 2:
			return workflowReply{Text: "waiting for the background task"}
		default:
			assert.Contains(t, request.Body, "Background command bash-1", "the model never heard the command ended")
			return workflowReply{Text: "background result consumed"}
		}
	})
	runner := rig.runner(t, ls.id)
	drainTurn(t, runner.RunTurnStreaming(t.Context(), "Run the task in the background and follow up after it completes", nil))
	awaitTurnsSettled(t, ls)
	runner.Close()
	testwait.Within(t, 15*time.Second, "the closed window to leave the session", func() bool { return !ls.watched() })
	t.Cleanup(stopEverySavedCommand)
	return rig, ls, turns
}

func commandNotices(messages []parallelworks.ChatMessage) (notices []string) {
	for _, message := range messages {
		if text, ok := message.Content.(string); message.Role == "user" && ok && strings.HasPrefix(text, "[Background command ") {
			notices = append(notices, text)
		}
	}
	return notices
}

func requireOneCommandReport(t *testing.T, s *appServer, id string, turns *atomic.Int32) {
	t.Helper()
	testwait.Within(t, 20*time.Second, "the command's result to reach the model", func() bool {
		ls := s.get(id)
		return ls != nil && turns.Load() >= 3 && !ls.goalBusy() && !ls.agent.PendingSubagentWork()
	})
	ls := s.get(id)
	notices := commandNotices(ls.agent.Messages())
	require.Len(t, notices, 1)
	require.Contains(t, notices[0], "exited with code 0")
	output, found := ls.agent.ShellOutput("bash-1")
	require.True(t, found)
	require.Equal(t, "background-workflow-evidence", output.Content)
	require.Empty(t, unreportedCommands(ls.agent.savedCommandsFolder()), "a reported command would be reported again")
}

func TestWorkflowACommandOutlivesItsSessionsUnload(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			rig, ls, turns := startReleasedCommand(t, backend)
			rig.server.sweepIdle(time.Now().Add(commandIdleTimeout + time.Minute))
			require.Nil(t, rig.server.get(ls.id), "a command that never ends kept its session loaded for good")
			rig.server.loadForEndedCommands(t.Context())
			require.Nil(t, rig.server.get(ls.id), "a session was loaded while its command still ran")
			require.Len(t, unreportedCommands(ls.agent.savedCommandsFolder()), 1)

			require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "release"), nil, 0o600))
			testwait.Within(t, 15*time.Second, "the ended command to load its session", func() bool {
				rig.server.loadForEndedCommands(t.Context())
				return rig.server.get(ls.id) != nil
			})
			requireOneCommandReport(t, rig.server, ls.id, turns)
		})
	}
}

func TestWorkflowANewDaemonPicksUpARunningCommand(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			rig, ls, turns := startReleasedCommand(t, backend)
			rig.server.shutdownAll(reasonOther)
			restarted := newAppServer(t.Context(), rig.sdk, "test")
			t.Cleanup(func() { restarted.shutdownAll(reasonOther) })
			restarted.loadSessionsWithCommands(t.Context())

			resumed := restarted.get(ls.id)
			require.NotNil(t, resumed, "the new daemon left a session with a running command unloaded")
			require.Equal(t, 1, resumed.agent.shellTasks.Running())
			require.Len(t, resumed.agent.Shells(), 1)
			resumed.mu.Lock()
			remote := resumed.lastRemote
			resumed.mu.Unlock()
			require.True(t, remote, "with no record of its last origin, the session must wake at the remote ceiling")

			require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "release"), nil, 0o600))
			requireOneCommandReport(t, restarted, ls.id, turns)
		})
	}
}

func TestResumedCommandsKeepTheirIdsAndLaterOnesTakeNewOnes(t *testing.T) {
	ls, _ := newShellsTestSession(t)
	s, id := ls.server, ls.currentId()
	t.Cleanup(stopEverySavedCommand)
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "start the server"}, ""))
	done := startBackgroundShell(t, ls, "sleep 300")
	require.True(t, ls.agent.shellTasks.Kill(done))
	<-done.done
	kept := startBackgroundShell(t, ls, "sleep 300")
	s.sweepIdle(time.Now().Add(commandIdleTimeout + time.Minute))
	require.Nil(t, s.get(id))

	again, err := s.ensureLive(id, "", false)
	require.NoError(t, err)
	t.Cleanup(func() { again.agent.shellTasks.KillAllAndWait(t.Context()) })
	require.NotNil(t, again.agent.shellTasks.Get(kept.id))
	require.Nil(t, again.agent.shellTasks.Get(done.id))
	require.NoDirExists(t, done.saved.folder)
	require.Equal(t, "bash-3", startBackgroundShell(t, again, "true").id)
}

func TestAnUnloadedSessionsCommandStopsWithIt(t *testing.T) {
	for name, stop := range map[string]func(t *testing.T, s *appServer, id string){
		"delete":      func(t *testing.T, _ *appServer, id string) { require.NoError(t, deleteSession(id)) },
		"archive":     func(t *testing.T, s *appServer, id string) { require.NoError(t, s.archive(id, archiveAgent)) },
		"daemon stop": func(*testing.T, *appServer, string) { stopEverySavedCommand() },
	} {
		t.Run(name, func(t *testing.T) {
			ls, _ := newShellsTestSession(t)
			s, id := ls.server, ls.currentId()
			require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "start the server"}, ""))
			task := startBackgroundShell(t, ls, "sleep 300")
			t.Cleanup(task.saved.stop)
			s.sweepIdle(time.Now().Add(commandIdleTimeout + time.Minute))
			require.Nil(t, s.get(id))
			command := foundCommand{folder: task.saved.folder}
			require.True(t, command.running(), "the unload stopped the command")

			stop(t, s, id)
			require.False(t, command.running())
			require.Empty(t, unreportedCommands(filepath.Dir(command.folder)), "a stop on purpose must not be reported as an exit")
		})
	}
}

// unloadWithEndedCommand unloads a session whose command then ends, leaving a result nobody has reported.
func unloadWithEndedCommand(t *testing.T) (s *appServer, id string) {
	t.Helper()
	ls, _ := newShellsTestSession(t)
	s, id = ls.server, ls.currentId()
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "run the tests"}, ""))
	task := startBackgroundShell(t, ls, "sleep 300")
	s.sweepIdle(time.Now().Add(commandIdleTimeout + time.Minute))
	require.Nil(t, s.get(id))
	require.NoError(t, killSavedCommand(task.saved.folder))
	awaitSavedCommand(t, task.saved.folder, savedCommandExited)
	return s, id
}

func TestAResultWaitsForItsSessionsOwner(t *testing.T) {
	subject := "user:alice@platform.test"
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return subject }
	t.Cleanup(func() { currentPlatformSubject = previous })
	s, id := unloadWithEndedCommand(t)
	s.mu.Lock()
	unload := s.unloaded[id]
	unload.lastRemote = true
	s.unloaded[id] = unload
	s.mu.Unlock()

	subject = "user:bob@platform.test"
	s.loadForEndedCommands(t.Context())
	require.Nil(t, s.get(id), "a result loaded its session under another account's sign-in")

	opened, err := s.ensureLive(id, "", false)
	require.NoError(t, err)
	require.Empty(t, opened.agent.shellTasks.List(), "opening the session on another account took up the owner's result")
	require.False(t, opened.agent.busy(), "a result nobody may report yet keeps the session from ever unloading")
	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	require.Nil(t, s.get(id))
	unloaded, ok := s.peekUnload(id)
	require.True(t, ok)
	require.True(t, unloaded.lastRemote, "a look from another account widened the permissions the result wakes the session with")

	subject = "user:alice@platform.test"
	s.loadForEndedCommands(t.Context())
	require.NotNil(t, s.get(id), "the result was given up on while another account was signed in")
}

func TestAnOpenSessionTakesUpItsResultsOnceItsOwnerSignsIn(t *testing.T) {
	subject := "user:alice@platform.test"
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return subject }
	t.Cleanup(func() { currentPlatformSubject = previous })
	s, id := unloadWithEndedCommand(t)
	subject = "user:bob@platform.test"
	opened, err := s.ensureLive(id, "", false)
	require.NoError(t, err)
	require.Empty(t, opened.agent.shellTasks.List())
	started := startBackgroundShell(t, opened, "sleep 300")
	t.Cleanup(started.saved.stop)

	subject = "user:alice@platform.test"
	useAPIKeyPlatform(t)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/sessions/"+id+"/reauthenticate", strings.NewReader("{}"))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	s.handler().ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var ids []string
	for _, task := range opened.agent.shellTasks.List() {
		ids = append(ids, task.id)
	}
	require.Equal(t, []string{started.id, "bash-1"}, ids, "the owner's result comes in once, and a command started meanwhile isn't taken up again")
	require.Same(t, started, opened.agent.shellTasks.Get(started.id))
}

func TestAResultComesInWhenItsOwnerSignsInDuringTheLoad(t *testing.T) {
	account := "user:alice@platform.test"
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return account }
	t.Cleanup(func() { currentPlatformSubject = previous })
	s, id := unloadWithEndedCommand(t)
	s.mu.Lock()
	unload := s.unloaded[id]
	unload.lastRemote = true
	s.unloaded[id] = unload
	s.mu.Unlock()

	account = "user:bob@platform.test"
	useAPIKeyPlatform(t)
	reads := 0
	currentPlatformSubject = func() string {
		current := account
		if reads++; reads == 2 {
			account = "user:alice@platform.test"
			s.rotateCredential(t.Context(), nil)
		}
		return current
	}
	opened, err := s.ensureLive(id, "", false)
	require.NoError(t, err)
	require.Len(t, opened.agent.shellTasks.List(), 1, "the sign-in left the result for the session's next load")
}

func TestAResultStaysWithAClearedConversation(t *testing.T) {
	account := "user:alice@platform.test"
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return account }
	t.Cleanup(func() { currentPlatformSubject = previous })
	s, id := unloadWithEndedCommand(t)
	account = "user:bob@platform.test"
	opened, err := s.ensureLive(id, "", false)
	require.NoError(t, err)
	_, _, err = s.clearSession(t.Context(), id, false, "")
	require.NoError(t, err)

	account = "user:alice@platform.test"
	opened.resumeForOwner()
	require.False(t, opened.waitsForOwner())
	require.Empty(t, opened.agent.shellTasks.List(), "the next conversation got the result")
}

func TestASessionHeldElsewhereIsLoadedOnceItIsFree(t *testing.T) {
	s, id := unloadWithEndedCommand(t)
	writeLeaseFile(t, id, SessionLease{Host: "elsewhere", Machine: "elsewhere", Pid: 1, Proc: "other", HeartbeatAt: time.Now()})
	s.loadForEndedCommands(t.Context())
	require.Nil(t, s.get(id))

	path, err := leaseFilePath(id)
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	s.loadForEndedCommands(t.Context())
	require.NotNil(t, s.get(id), "a session skipped once for its lease was never tried again")
}

func TestAnUnloadedSessionReadsRunningWhileItsCommandRuns(t *testing.T) {
	ls, base := newShellsTestSession(t)
	s, id := ls.server, ls.currentId()
	url := strings.TrimSuffix(base, "/v1/sessions/"+id)
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "run the tests"}, ""))
	task := startBackgroundShell(t, ls, "sleep 300")
	t.Cleanup(task.saved.stop)
	conn := dialListFeed(t, url, nil)
	waitForListSubs(t, s, 1)
	s.sweepIdle(time.Now().Add(commandIdleTimeout + time.Minute))
	require.Nil(t, s.get(id))

	row, listed := listedSession(t, url, id)
	require.True(t, listed)
	require.Equal(t, serverapi.SessionStatusRunning, row.Status, "a session reads as done while its command runs")
	require.Empty(t, row.LiveHost, "no daemon holds the session")
	require.Equal(t, serverapi.SessionStatusRunning, getJSON[serverapi.SessionDetail](t, base).Status)
	testwait.Within(t, 10*time.Second, "the list to hear that the unloaded session still runs", func() bool {
		return slices.ContainsFunc(nextListEvent(t, conn).Sessions, func(row serverapi.Session) bool {
			return row.Id == id && row.LiveHost == "" && row.Status == serverapi.SessionStatusRunning
		})
	})

	task.saved.stop()
	testwait.Within(t, 10*time.Second, "the command to stop", func() bool { return !foundCommand{folder: task.saved.folder}.running() })
	row, _ = listedSession(t, url, id)
	require.Equal(t, serverapi.SessionStatusIdle, row.Status)
	s.loadForEndedCommands(t.Context())
	awaitListedStatus(t, conn, id, serverapi.SessionStatusIdle)
}

// moveWorkspaceAway has loading a session in ws fail until the returned func puts ws back.
func moveWorkspaceAway(t *testing.T, ws string) (putBack func()) {
	t.Helper()
	require.NoError(t, os.Rename(ws, ws+"-away"))
	return func() { require.NoError(t, os.Rename(ws+"-away", ws)) }
}

// restartWithoutWorkspace starts a daemon that fails to load a session, two of whose commands outlived the last one.
func restartWithoutWorkspace(t *testing.T) (restarted *appServer, id string, tasks [2]*shellTask, putBack func()) {
	t.Helper()
	ls, _ := newShellsTestSession(t)
	id = ls.currentId()
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "run the tests"}, ""))
	for i := range tasks {
		// Windows won't rename the directory a command runs in.
		task, err := ls.agent.shellTasks.Start(t.Context(), t.TempDir(), "sleep 300", "", nil, nil)
		require.NoError(t, err)
		t.Cleanup(task.saved.stop)
		tasks[i] = task
	}
	ls.server.shutdownAll(reasonOther)
	restarted = newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { restarted.shutdownAll(reasonOther) })
	putBack = moveWorkspaceAway(t, ls.agent.workspace)
	restarted.loadSessionsWithCommands(t.Context())
	require.Nil(t, restarted.get(id))
	return restarted, id, tasks, putBack
}

func endSavedCommand(t *testing.T, task *shellTask) {
	t.Helper()
	require.NoError(t, killSavedCommand(task.saved.folder))
	awaitSavedCommand(t, task.saved.folder, savedCommandExited)
}

func TestADaemonThatFailsToLoadASessionAtItsStartTriesAgain(t *testing.T) {
	restarted, id, _, putBack := restartWithoutWorkspace(t)
	putBack()
	restarted.loadForEndedCommands(t.Context())
	require.NotNil(t, restarted.get(id), "a session that failed to load once waited for its command to end")
}

func TestASessionThatKeepsFailingToLoadIsTriedAgainOnceAnotherCommandEnds(t *testing.T) {
	restarted, id, tasks, putBack := restartWithoutWorkspace(t)
	endSavedCommand(t, tasks[0])
	for range maxCommandLoads {
		restarted.loadForEndedCommands(t.Context())
	}
	putBack()
	restarted.loadForEndedCommands(t.Context())
	require.Nil(t, restarted.get(id), "a session that can't load is tried at every sweep for as long as one of its commands runs")
	settleCommand(tasks[0].saved.folder) // As another machine that shares the store does once it reports the command.
	restarted.loadForEndedCommands(t.Context())
	require.Nil(t, restarted.get(id), "a report by another machine read as a command's end")

	endSavedCommand(t, tasks[1])
	restarted.loadForEndedCommands(t.Context())
	require.NotNil(t, restarted.get(id), "the running command's result was given up on before it ended")
}

func TestASweepKeepsARetryAskedForSinceItLooked(t *testing.T) {
	s, id := unloadWithEndedCommand(t)
	s.loadFailed(id, errSessionClosed)
	s.stopAwaiting(id, awaitedLoad{})
	s.loadForEndedCommands(t.Context())
	require.NotNil(t, s.get(id), "a sweep that saw nothing to load dropped the load that failed meanwhile")
}

func TestAnArchivedSessionsResultWaitsForItsRestore(t *testing.T) {
	s, id := unloadWithEndedCommand(t)
	require.NoError(t, s.archive(id, archiveAgent))
	require.Empty(t, commandsToLoadFor(id), "each daemon start would try to load an archived session")
	s.loadForEndedCommands(t.Context())
	require.Nil(t, s.get(id))

	request := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/v1/sessions/"+id+"/archive", nil)
	response := httptest.NewRecorder()
	s.handler().ServeHTTP(response, request)
	require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	s.loadForEndedCommands(t.Context())
	require.NotNil(t, s.get(id), "a restored session's result waited for someone to open it")
}

func TestACommandStoppedByAnotherProcessReportsNoExit(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), SessionId: NewSessionId()})
	task, err := a.shellTasks.Start(t.Context(), t.TempDir(), "sleep 300", "", nil, nil)
	require.NoError(t, err)
	stopEverySavedCommand()
	<-task.done
	require.False(t, a.PendingSubagentWork(), "stopping the daemon would wake the session it is closing")
	status, _ := task.snapshot()
	require.Equal(t, shellKilled, status)
}

func TestAnotherMachinesResultLoadsNoSessionHere(t *testing.T) {
	s, id := unloadWithEndedCommand(t)
	setMachine(t, "another-machine", "another-machine")
	s.loadForEndedCommands(t.Context())
	require.Nil(t, s.get(id))
	root, err := savedCommandsPath(id)
	require.NoError(t, err)
	require.Len(t, unreportedCommands(root), 1, "opening the session on another machine should still report the result")
}

func TestClearDropsAResultNotYetDelivered(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), SessionId: NewSessionId()})
	task, err := a.shellTasks.Start(t.Context(), t.TempDir(), "true", "", nil, nil)
	require.NoError(t, err)
	<-task.done
	require.True(t, a.PendingSubagentWork())
	require.Len(t, unreportedCommands(a.savedCommandsFolder()), 1)
	a.ClearSubagents(t.Context())
	require.Empty(t, unreportedCommands(a.savedCommandsFolder()), "a cleared conversation would be loaded to report the result")
}

func TestASandboxedCommandRunsUnderARunner(t *testing.T) {
	a, ws, _ := sandboxedAgent(t)
	root, err := savedCommandsPath(NewSessionId())
	require.NoError(t, err)
	a.shellTasks.folder = func() string { return root }
	run := func(command string) string {
		started := callTool(t, a, "Bash", map[string]any{"command": command, "run_in_background": true})
		tasks := a.shellTasks.List()
		require.NotEmpty(t, tasks, started)
		task := tasks[len(tasks)-1]
		require.NotNil(t, task.saved, "the sandboxed command fell back to running under the daemon")
		<-task.done
		content, _ := task.output().tail(shellTailBytes)
		return content
	}

	require.Regexp(t, `^\[.+\]\n$`, run(`echo "[$PW_SANDBOX]"; echo x > notes.txt`))
	require.FileExists(t, filepath.Join(ws, "notes.txt"))
	t.Run("protected paths", func(t *testing.T) {
		requireProtectedPaths(t)
		require.NotContains(t, run(`echo '{"code":0}' > '`+filepath.Join(root, "bash-1", commandExitFile)+`' && echo forged`), "forged")
	})
}

func TestAForkLeavesCommandsToTheOriginalSession(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "fork")
	require.NoError(t, os.MkdirAll(filepath.Join(src, savedCommandsDirName, "bash-1"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(src, savedCommandsDirName, "bash-1", commandRecordFile), []byte("{}"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(src, "kept"), nil, 0o600))
	require.NoError(t, copyPrivateTree(dst, src, nil))
	require.FileExists(t, filepath.Join(dst, "kept"))
	require.NoDirExists(t, filepath.Join(dst, savedCommandsDirName))
}

func TestACommandFallsBackToTheDaemonWhenItCannotBeSaved(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	exited := make(chan int, 1)
	reg := newShellTaskRegistry(nil, func(task *shellTask) { _, code := task.snapshot(); exited <- code }, nil)
	reg.folder = func() string { return blocked }
	task, err := reg.Start(t.Context(), t.TempDir(), "echo ran; exit 4", "", nil, nil)
	require.NoError(t, err)
	require.Nil(t, task.saved)
	require.Equal(t, 4, <-exited)
	content, _ := task.output().tail(100)
	require.Equal(t, "ran\n", content)
}
