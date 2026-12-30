package piko

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/internal/hostkey"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
	"github.com/rs/zerolog"
)

const savedCommandsDirName = "commands"

// savedTask is a background command's runner, as the session hosting it sees it.
type savedTask struct {
	folder string
	// left closes once the session stops watching a command it leaves running.
	left chan struct{}
	// lost is set before the command settles: its runner died without recording an exit.
	lost bool
}

func newSavedTask(folder string) *savedTask {
	return &savedTask{folder: folder, left: make(chan struct{})}
}

func (s *savedTask) settle() { settleCommand(s.folder) }

// stop marks the command settled first, so no daemon mistakes the kill for an exit worth reporting.
func (s *savedTask) stop() {
	s.settle()
	_ = killSavedCommand(s.folder)
}

func (t *shellTask) output() retainedOutput {
	if t.saved != nil {
		return savedOutput{dir: t.saved.folder}
	}
	return &t.out
}

func savedCommandsPath(sessionId string) (string, error) {
	dir, err := statedirs.Sessions()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, sessionId, savedCommandsDirName), nil
}

func (a *Agent) savedCommandsFolder() string {
	a.labelMu.Lock()
	id := a.sessionId
	a.labelMu.Unlock()
	if id == "" {
		return ""
	}
	path, err := savedCommandsPath(id)
	if err != nil {
		return ""
	}
	return path
}

// startSaved starts t under a runner, reporting false when it has to run under the daemon instead.
func (r *shellTaskRegistry) startSaved(ctx context.Context, t *shellTask, workspace string, overrides map[string]string, sb *shellSandbox) (bool, error) {
	// A prompt run's command must not outlive the daemon, which is what stops it when the run ends.
	if r.folder == nil || t.ofPromptRun {
		return false, nil
	}
	root := r.folder()
	if root == "" {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	cmd, sandboxed, err := t.process(context.WithoutCancel(ctx), workspace, "bash", overrides, sb)
	if err != nil {
		return false, err
	}
	defer sandboxed.Close()
	if err := sandboxed.Prepare(cmd); err != nil {
		return false, err
	}
	r.mu.Lock()
	r.seq++
	t.id = fmt.Sprintf("bash-%d", r.seq)
	r.mu.Unlock()
	folder := filepath.Join(root, t.id)
	exited, err := startCommandRunner(ctx, folder, savedCommand{
		ID: t.id, Command: t.command, Description: t.description, SandboxHint: t.sandboxHint, Remote: t.remote, Started: t.started, Machine: hostkey.Current(),
	}, cmd)
	if errors.Is(err, errCommandNotStarted) {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Running a background command under the daemon, which it won't outlive")
		return false, nil
	}
	if err != nil {
		return false, err
	}
	t.saved = newSavedTask(folder)
	t.cancel = t.saved.stop
	if !r.add(t) {
		t.saved.stop()
		return false, errShellsClosed
	}
	go r.watchSaved(t, exited)
	r.changed()
	return true, nil
}

const savedCommandPoll = time.Second

// watchSaved settles t once its command ends, or stops watching once the session leaves it running. exited, when it
// closes, has it look at once; a command another daemon started is only polled.
func (r *shellTaskRegistry) watchSaved(t *shellTask, exited <-chan struct{}) {
	defer close(t.done)
	delay := 50 * time.Millisecond
	for {
		select {
		case <-t.saved.left:
			return
		case <-exited:
			exited = nil
		case <-time.After(delay):
		}
		if state, exitCode, err := savedCommandStatus(t.saved.folder); err == nil && state != savedCommandRunning {
			t.saved.lost = state == savedCommandLost
			if commandSettled(t.saved.folder) {
				t.mu.Lock()
				if t.status == shellRunning {
					t.status = shellKilled // By another process, as `daemon stop` does.
				}
				t.mu.Unlock()
			}
			r.settle(t, exitCode)
			return
		}
		delay = min(2*delay, savedCommandPoll)
	}
}

// leaveSaved lets go of the saved commands still running, so closing the registry doesn't stop them.
func (r *shellTaskRegistry) leaveSaved() {
	for _, t := range r.List() {
		if t.saved == nil {
			continue
		}
		t.mu.Lock()
		running := t.status == shellRunning
		if running {
			t.status = shellLeft
		}
		t.mu.Unlock()
		if running {
			close(t.saved.left)
		}
	}
}

type foundCommand struct {
	folder string
	record savedCommand
}

func (c foundCommand) settled() bool { return commandSettled(c.folder) }

// here reports that c ran on this machine, whose locks and pids say how it stands.
func (c foundCommand) here() bool { return c.record.Machine == hostkey.Current() }

func (c foundCommand) running() bool {
	state, _, err := savedCommandStatus(c.folder)
	return err == nil && state == savedCommandRunning
}

// savedCommandsIn lists the commands saved in root, oldest first.
func savedCommandsIn(root string) []foundCommand {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var found []foundCommand
	for _, e := range entries {
		folder := filepath.Join(root, e.Name())
		if record, err := readCommandFile[savedCommand](folder, commandRecordFile); err == nil {
			found = append(found, foundCommand{folder: folder, record: record})
		}
	}
	slices.SortFunc(found, func(x, y foundCommand) int { return textutil.CompareTaskIds(x.record.ID, y.record.ID) })
	return found
}

// unreportedCommands lists the commands saved in root that this machine can still report on: those running here, and
// those that ended without the conversation hearing of it.
func unreportedCommands(root string) []foundCommand {
	return slices.DeleteFunc(savedCommandsIn(root), func(c foundCommand) bool {
		if c.settled() {
			return true
		}
		if c.here() {
			return false
		}
		// Another machine's lock may not show here, so only a recorded exit says that command ended.
		_, err := os.Stat(filepath.Join(c.folder, commandExitFile))
		return err != nil
	})
}

// resumeSavedCommands takes up commands an earlier host of this session left. Those that ended meanwhile are reported
// to the model as they would have been then.
func (a *Agent) resumeSavedCommands(commands []foundCommand) {
	epoch := a.currentSubagentEpoch()
	for _, c := range commands {
		saved := newSavedTask(c.folder)
		t := &shellTask{
			id: c.record.ID, command: c.record.Command, description: c.record.Description, sandboxHint: c.record.SandboxHint, remote: c.record.Remote,
			started: c.record.Started, epoch: epoch, status: shellRunning, done: make(chan struct{}), saved: saved, cancel: saved.stop,
		}
		if !a.shellTasks.add(t) {
			return
		}
		lookNow := make(chan struct{})
		close(lookNow)
		go a.shellTasks.watchSaved(t, lookNow)
	}
	if len(commands) > 0 {
		a.shellTasks.changed()
	}
}

// clearSettledCommands removes what root keeps of commands the conversation is done with, and has later commands take
// ids past every one it held.
func (r *shellTaskRegistry) clearSettledCommands(root string) {
	for _, c := range savedCommandsIn(root) {
		if n, err := strconv.Atoi(strings.TrimPrefix(c.record.ID, "bash-")); err == nil {
			r.mu.Lock()
			r.seq = max(r.seq, n)
			r.mu.Unlock()
		}
		if c.settled() && !c.running() {
			_ = os.RemoveAll(c.folder)
		}
	}
}

const savedCommandStopWait = 3 * time.Second

// stopSavedCommands stops the commands in root still running on this machine, waiting for their runners to let go of
// folders the caller may be about to remove.
func stopSavedCommands(root string) {
	var stopping sync.WaitGroup
	for _, c := range savedCommandsIn(root) {
		if !c.here() || !c.running() {
			continue
		}
		stopping.Go(func() {
			newSavedTask(c.folder).stop()
			for deadline := time.Now().Add(savedCommandStopWait); c.running() && time.Now().Before(deadline); {
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
	stopping.Wait()
}

// sessionsWithSavedCommands lists the sessions that ever kept a command, whether or not one still needs anything.
func sessionsWithSavedCommands() []string {
	dir, err := statedirs.Sessions()
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, e.Name(), savedCommandsDirName)); err == nil {
			ids = append(ids, e.Name())
		}
	}
	return ids
}

// stopEverySavedCommand is `daemon stop` reaching the commands of sessions the daemon had unloaded.
func stopEverySavedCommand() {
	for _, id := range sessionsWithSavedCommands() {
		if root, err := savedCommandsPath(id); err == nil {
			stopSavedCommands(root)
		}
	}
}

// awaitedLoad is how the idle sweep loads an unloaded session: once a command it left running ends or, with retry set as
// loading it failed, at the next sweep.
type awaitedLoad struct {
	retry    bool
	failures int
	// running is how many of its commands still ran when loading it was given up on, so only the end of one of those has
	// it tried again; zero while it has not been given up on.
	running int
}

// awaitCommands has the idle sweep load session id again once a command it left running ends, to report the result.
func (s *appServer) awaitCommands(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.awaitLoadLocked(id, awaitedLoad{})
}

func (s *appServer) awaitLoadLocked(id string, load awaitedLoad) {
	if s.awaitingCommands == nil {
		s.awaitingCommands = map[string]awaitedLoad{}
	}
	s.awaitingCommands[id] = load
	s.lists.notify(id) // The session's row can read running from now on, through fillLeftRunning.
}

// fillLeftRunning has the row of each session unloaded here read running while a command it left still runs.
func (s *appServer) fillLeftRunning(rows []serverapi.Session) {
	s.mu.Lock()
	awaited := maps.Clone(s.awaitingCommands)
	s.mu.Unlock()
	for i := range rows {
		row := &rows[i]
		// Looking for the command files of every session in the store would slow each listing.
		if _, ok := awaited[row.Id]; !ok || row.LiveHost != "" || row.Status != serverapi.SessionStatusIdle {
			continue
		}
		if slices.ContainsFunc(commandsToLoadFor(row.Id), foundCommand.running) {
			row.Status = serverapi.SessionStatusRunning
		}
	}
}

func countRunning(commands []foundCommand) (running int) {
	for _, c := range commands {
		if c.running() {
			running++
		}
	}
	return running
}

// loadForEndedCommands loads each unloaded session one of whose commands ended, which reports it and wakes the model,
// and tries again to load each that failed to load.
func (s *appServer) loadForEndedCommands(ctx context.Context) {
	if s.handoff.Load() != nil {
		return // The successor hosts what is unloaded here.
	}
	s.mu.Lock()
	waiting := map[string]awaitedLoad{}
	for id, load := range s.awaitingCommands {
		if s.sessions[id] != nil {
			delete(s.awaitingCommands, id)
			continue
		}
		waiting[id] = load
	}
	s.mu.Unlock()
	for id, load := range waiting {
		if ctx.Err() != nil {
			return
		}
		if load.retry && readSessionView(id).ArchivedAt == nil {
			s.loadForCommands(id)
			continue
		}
		commands := commandsToLoadFor(id)
		if len(commands) == 0 {
			s.stopAwaiting(id, load)
			continue
		}
		if countRunning(commands) < cmp.Or(load.running, len(commands)) {
			s.loadForCommands(id)
		}
	}
}

// loadSessionsWithCommands picks up, as the daemon starts, the sessions whose commands outlived the last one.
func (s *appServer) loadSessionsWithCommands(ctx context.Context) {
	for _, id := range sessionsWithSavedCommands() {
		if ctx.Err() != nil {
			return
		}
		if len(commandsToLoadFor(id)) > 0 {
			s.awaitCommands(id)
			s.loadForCommands(id)
		}
	}
}

// commandsToLoadFor leaves out another machine's commands: a daemon there loads the session, where its workspace is. An
// archived session reports its own once it is restored.
func commandsToLoadFor(id string) []foundCommand {
	root, err := savedCommandsPath(id)
	if err != nil || readSessionView(id).ArchivedAt != nil {
		return nil
	}
	return slices.DeleteFunc(unreportedCommands(root), func(c foundCommand) bool { return !c.here() })
}

// stopAwaiting forgets the load seen for session id, unless another took its place since, as a failed one does.
func (s *appServer) stopAwaiting(id string, seen awaitedLoad) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.awaitingCommands[id] == seen {
		delete(s.awaitingCommands, id)
		s.lists.notify(id)
	}
}

// maxCommandLoads is how often in a row loading a session may fail. After that its results are left for whoever opens
// it next, but a command still running has it tried again once it ends.
const maxCommandLoads = 5

// loadForCommands loads an awaited session, which reports its commands. One it can't load yet stays awaited.
func (s *appServer) loadForCommands(id string) {
	if lease, ok := ReadSessionLease(id); ok && !lease.stale() && !lease.sameProcess() {
		return // The process hosting it reports them, or leaves them for later.
	}
	if header, err := lastSessionHeader(id); err == nil && header != nil && header.Owner != "" {
		if subject := currentPlatformSubject(); subject != "" && subject != header.Owner {
			return // Its turns would spend on another account's sign-in.
		}
	}
	if _, err := s.ensureLive(id, "", false); err != nil {
		s.loadFailed(id, err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.awaitingCommands, id)
}

// loadFailed has the idle sweep try again to load session id, whose background work nothing goes on with until then.
func (s *appServer) loadFailed(id string, err error) {
	zerolog.Ctx(s.ctx).Warn().Err(err).Str("session", id).Msg("Could not load a session to go on with its background work")
	running := countRunning(commandsToLoadFor(id))
	s.mu.Lock()
	defer s.mu.Unlock()
	failures := s.awaitingCommands[id].failures + 1
	switch {
	case failures < maxCommandLoads:
		s.awaitLoadLocked(id, awaitedLoad{retry: true, failures: failures})
	case running > 0:
		s.awaitLoadLocked(id, awaitedLoad{running: running})
	default:
		delete(s.awaitingCommands, id)
		s.lists.notify(id)
	}
}
