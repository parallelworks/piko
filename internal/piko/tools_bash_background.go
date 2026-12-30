package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/ossandbox"
	"github.com/parallelworks/piko/procgroup"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog"
)

const maxShellBufferBytes = 200 * 1024

type shellTaskStatus string

const (
	shellRunning   shellTaskStatus = "running"
	shellCompleted shellTaskStatus = "completed"
	shellKilled    shellTaskStatus = "killed"
	// shellLeft: still running, for whichever daemon hosts the session next.
	shellLeft shellTaskStatus = "left running"
)

const shellTailBytes = 16 * 1024

type shellBuffer struct {
	mu  sync.Mutex
	buf []byte
	off int
}

func (b *shellBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - maxShellBufferBytes; over > 0 {
		b.buf = b.buf[over:]
		b.off += over
	}
	return len(p), nil
}

func (b *shellBuffer) readFrom(pos int) (chunk string, newPos, dropped int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if pos < b.off {
		dropped = b.off - pos
		pos = b.off
	}
	i := pos - b.off
	if i >= len(b.buf) {
		return "", pos, dropped
	}
	return string(b.buf[i:]), b.off + len(b.buf), dropped
}

// tail returns up to n of the newest retained bytes, and how many were ever written.
func (b *shellBuffer) tail(n int) (content string, written int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf[max(len(b.buf)-n, 0):]), b.off + len(b.buf)
}

type shellTask struct {
	remote      bool
	id          string
	command     string
	description string
	epoch       int
	started     time.Time
	out         shellBuffer
	// saved is set for a command a runner keeps, which outlives this daemon.
	saved *savedTask
	// ofPromptRun: started during a `piko -p` run, which stops it when it ends.
	ofPromptRun bool

	sandboxHint      string
	deniedBeforeMove bool // A promoted command's earlier output isn't in out.

	mu       sync.Mutex
	cmd      *exec.Cmd
	cancel   context.CancelFunc
	status   shellTaskStatus
	exitCode int
	// readMu guards readPos apart from mu, which the idle sweep waits on: reading a saved command's output can hang on a
	// dead mount.
	readMu  sync.Mutex
	readPos int
	// reaped: the foreground waiter saw the command exit, so send now can no longer move it.
	reaped bool
	// done closes once finish has handled the exit.
	done chan struct{}

	monitor *monitorEvents
	expiry  *time.Timer
	timeout time.Duration
	stopped stopCause
}

type stopCause int

const (
	_ stopCause = iota
	stoppedByKill
	stoppedByTimeout
	stoppedByFlood
)

func (t *shellTask) label() string {
	if t.description != "" {
		return t.description
	}
	return shellDisplayLabel(t.command, 40)
}

func (t *shellTask) consume() (chunk string, dropped int) {
	t.readMu.Lock()
	defer t.readMu.Unlock()
	chunk, t.readPos, dropped = t.output().readFrom(t.readPos)
	return chunk, dropped
}

func (t *shellTask) snapshot() (status shellTaskStatus, exitCode int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status, t.exitCode
}

func (t *shellTask) stoppedBy() stopCause {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stopped
}

func shellDisplayLabel(s string, max int) string {
	return textutil.Clip(strings.Join(strings.Fields(s), " "), max)
}

type shellTaskRegistry struct {
	mu    sync.Mutex
	tasks map[string]*shellTask
	order []string
	seq   int
	// closed: KillAllAndWait ran, so no command may start or move in; closing closes with it.
	closed  bool
	closing chan struct{}
	// foregrounds maps each running foreground command to a channel closed once its caller has it back.
	foregrounds map[*shellTask]chan struct{}
	// exitWait bounds KillAllAndWait's wait.
	exitWait time.Duration
	// drain runs KillAllAndWait's wait once, so a later call returns with the first one's outcome.
	drain sync.Once

	epoch    func() int
	remote   func() bool
	onExit   func(*shellTask)
	onEvents func(*shellTask, monitorBatch)
	// monitorRate is a test's to shorten.
	monitorRate monitorRate
	// onChange runs, outside every lock, once a command starts, moves in, ends or is stopped.
	onChange func()
	// asked closes when the user moves the foreground commands to the background; later ones wait on a fresh one.
	asked chan struct{}
	// launched runs between a command's launch and its registration, for tests.
	launched func(*shellTask)
	// entered runs between a foreground command's count and its launch, for tests.
	entered func(*shellTask)
	// folder is where the session's background commands are saved; unset or empty, they run under the daemon.
	folder func() string
	// promptRuns counts the `piko -p` runs following the session.
	promptRuns atomic.Int32
}

func newShellTaskRegistry(epoch func() int, onExit func(*shellTask), onChange func()) *shellTaskRegistry {
	return &shellTaskRegistry{
		tasks: map[string]*shellTask{}, closing: make(chan struct{}), foregrounds: map[*shellTask]chan struct{}{},
		epoch: epoch, onExit: onExit, onChange: onChange, exitWait: shellExitWait, monitorRate: defaultMonitorRate,
	}
}

// backgroundAsked closes when the user next moves the foreground commands to the background.
func (r *shellTaskRegistry) backgroundAsked() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.asked == nil {
		r.asked = make(chan struct{})
	}
	return r.asked
}

// askBackground moves every foreground Bash call running now to the background.
func (r *shellTaskRegistry) askBackground() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.asked != nil {
		close(r.asked)
		r.asked = nil
	}
}

func (r *shellTaskRegistry) changed() {
	if r.onChange != nil && !r.isClosed() {
		r.onChange()
	}
}

var (
	errShellsClosed = errors.New("the session is closing")
	errShellExited  = errors.New("the command already exited")
)

func (r *shellTaskRegistry) Start(ctx context.Context, workspace, command, description string, overrides map[string]string, sb *shellSandbox) (*shellTask, error) {
	if r.isClosed() {
		return nil, errShellsClosed
	}
	t := r.newTask(command, description)
	t.sandboxHint = sb.deniedHint()
	if started, err := r.startSaved(ctx, t, workspace, overrides, sb); err != nil {
		return nil, err
	} else if started {
		return t, nil
	}
	if err := t.launch(ctx, workspace, "bash", overrides, sb, &t.out, &t.out); err != nil {
		return nil, err
	}
	if r.launched != nil {
		r.launched(t)
	}
	if !r.add(t) {
		t.cancel()
		_ = t.cmd.Wait()
		return nil, errShellsClosed
	}
	go r.reap(t)
	r.changed()
	return t, nil
}

func (r *shellTaskRegistry) newTask(command, description string) *shellTask {
	t := &shellTask{
		command:     command,
		description: description,
		started:     time.Now(),
		status:      shellRunning,
		done:        make(chan struct{}),
		ofPromptRun: r.promptRuns.Load() > 0,
	}
	if r.epoch != nil {
		t.epoch = r.epoch()
	}
	if r.remote != nil {
		t.remote = r.remote()
	}
	return t
}

func (t *shellTask) launch(ctx context.Context, workspace, shell string, overrides map[string]string, sb *shellSandbox, stdout, stderr io.Writer) error {
	// WithoutCancel below would start a command already stopped, as a `!` waiting for the turn ahead can be.
	if err := ctx.Err(); err != nil {
		return err
	}
	// The command outlives the turn that started it, so it hangs off a detached
	// context that only Kill and session teardown cancel.
	cmdCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cmd, sandboxed, err := t.process(cmdCtx, workspace, shell, overrides, sb)
	if err != nil {
		cancel()
		return err
	}
	defer sandboxed.Close()
	procgroup.Set(cmd)
	// Kill the whole process group on cancel so backgrounded children don't outlive the command.
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = shellWaitDelay
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := sandboxed.Prepare(cmd); err != nil {
		cancel()
		return err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	t.cmd = cmd
	t.cancel = cancel
	return nil
}

// process is t's command in workspace with its environment, not yet prepared for its sandbox.
func (t *shellTask) process(ctx context.Context, workspace, shell string, overrides map[string]string, sb *shellSandbox) (*exec.Cmd, ossandbox.Command, error) {
	cmd, sandboxed, err := shellProcess(ctx, sb, workspace, shell, t.command)
	if err != nil {
		return nil, sandboxed, err
	}
	cmd.Dir = workspace
	cmd.Env = env.ChildWith(sb.withOverrides(overrides))
	return cmd, sandboxed, nil
}

func (r *shellTaskRegistry) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

// add registers t, reporting false once the registry is closed.
func (r *shellTaskRegistry) add(t *shellTask) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	if t.id == "" {
		r.seq++
		prefix := "bash"
		if t.monitor != nil {
			prefix = "monitor"
		}
		t.id = fmt.Sprintf("%s-%d", prefix, r.seq)
	}
	r.tasks[t.id] = t
	r.order = append(r.order, t.id)
	return true
}

// adopt moves a foreground command into the registry, refusing one that exited and killing one a closed registry refuses.
func (r *shellTaskRegistry) adopt(t *shellTask, moveOutput func()) error {
	t.mu.Lock()
	if t.reaped {
		t.mu.Unlock()
		return errShellExited
	}
	if !r.add(t) {
		t.mu.Unlock()
		t.cancel()
		return errShellsClosed
	}
	if moveOutput != nil {
		moveOutput()
	}
	t.mu.Unlock()
	r.changed()
	return nil
}

// launchForeground launches t unless the registry closed, outside r.mu so a launch hung on a dead mount cannot stall KillAllAndWait; foreground stops one a close lands during.
func (r *shellTaskRegistry) launchForeground(ctx context.Context, t *shellTask, workdir, shell string, overrides map[string]string, sb *shellSandbox, stdout, stderr io.Writer) error {
	if r.isClosed() {
		return errShellsClosed
	}
	return t.launch(ctx, workdir, shell, overrides, sb, stdout, stderr)
}

// enterForeground counts t among the commands KillAllAndWait stops, refusing it once the registry is closed.
func (r *shellTaskRegistry) enterForeground(t *shellTask) (left func(), err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errShellsClosed
	}
	done := make(chan struct{})
	r.foregrounds[t] = done
	return func() {
		r.mu.Lock()
		delete(r.foregrounds, t)
		r.mu.Unlock()
		close(done)
	}, nil
}

func (r *shellTaskRegistry) reap(t *shellTask) {
	r.finish(t, t.cmd.Wait())
}

// reapForeground hands a foreground command's exit to its caller, or to the registry once it has moved there.
func (r *shellTaskRegistry) reapForeground(t *shellTask, exited chan<- error) {
	err := t.cmd.Wait()
	t.mu.Lock()
	t.reaped = true
	moved := t.id != ""
	t.mu.Unlock()
	if moved {
		r.finish(t, err)
		return
	}
	t.cancel()
	exited <- err
}

func (r *shellTaskRegistry) finish(t *shellTask, err error) {
	defer close(t.done)
	t.cancel()
	r.settle(t, commandExitCode(err))
}

// settle records t's exit and reports it.
func (r *shellTaskRegistry) settle(t *shellTask, exitCode int) {
	t.mu.Lock()
	if t.status == shellRunning {
		t.status = shellCompleted
	}
	t.exitCode = exitCode
	t.mu.Unlock()
	if t.monitor != nil {
		if t.expiry != nil {
			t.expiry.Stop()
		}
		t.monitor.close()
	}
	if r.onExit != nil {
		r.onExit(t)
	}
	r.changed()
}

func (r *shellTaskRegistry) Kill(t *shellTask) bool { return r.stop(t, stoppedByKill) }

func (r *shellTaskRegistry) stop(t *shellTask, cause stopCause) bool {
	t.mu.Lock()
	if t.status != shellRunning {
		t.mu.Unlock()
		return false
	}
	t.status = shellKilled
	t.stopped = cause
	cancel := t.cancel
	t.mu.Unlock()
	cancel()
	r.changed()
	return true
}

func (r *shellTaskRegistry) Get(id string) *shellTask {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tasks[id]
}

func (r *shellTaskRegistry) List() []*shellTask {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*shellTask, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.tasks[id])
	}
	return out
}

func (r *shellTaskRegistry) Running() int { return len(r.running()) }

// unsettled reports whether a command still runs or has yet to queue its result, which happens after it stops counting
// as running. A killed one queues none, so it doesn't count even while its process, stuck on a dead mount, can't exit.
func (r *shellTaskRegistry) unsettled() bool {
	return r.anyUnsettled(func(*shellTask) bool { return true })
}

// tiedToDaemon reports an unsettled command that would die with this daemon, as a monitor or one moved from the
// foreground does. A saved one goes on, and its result waits in its folder, wherever the session is hosted next.
func (r *shellTaskRegistry) tiedToDaemon() bool {
	return r.anyUnsettled(func(t *shellTask) bool { return t.saved == nil })
}

func (r *shellTaskRegistry) anyUnsettled(counts func(*shellTask) bool) bool {
	return slices.ContainsFunc(r.List(), func(t *shellTask) bool {
		if !counts(t) || t.stoppedBy() == stoppedByKill {
			return false
		}
		select {
		case <-t.done:
			return false
		default:
			return true
		}
	})
}

func (r *shellTaskRegistry) RunningCounts() (shells, monitors int) {
	for _, t := range r.running() {
		shells++
		if t.monitor != nil {
			monitors++
		}
	}
	return shells, monitors
}

func (r *shellTaskRegistry) running() []*shellTask {
	var out []*shellTask
	for _, t := range r.List() {
		if status, _ := t.snapshot(); status == shellRunning {
			out = append(out, t)
		}
	}
	return out
}

func (r *shellTaskRegistry) KillAll() {
	for _, t := range r.List() {
		r.Kill(t)
	}
}

const shellWaitDelay = 2 * time.Second

// shellExitWait bounds KillAllAndWait; a killed command's Wait returns within shellWaitDelay.
const shellExitWait = shellWaitDelay + 3*time.Second

// KillAllAndWait closes the registry, kills every command, foreground ones included, and waits for each exit to be handled; that takes session locks, so hold none.
func (r *shellTaskRegistry) KillAllAndWait(ctx context.Context) {
	if r == nil {
		return
	}
	r.drain.Do(func() { r.killAllAndWait(ctx) })
}

func (r *shellTaskRegistry) killAllAndWait(ctx context.Context) {
	r.mu.Lock()
	r.closed = true
	close(r.closing)
	waits := maps.Clone(r.foregrounds)
	r.mu.Unlock()
	for _, t := range r.List() {
		r.Kill(t)
		waits[t] = t.done
	}
	deadline := time.NewTimer(r.exitWait)
	defer deadline.Stop()
	for _, done := range waits {
		select {
		case <-done:
		case <-deadline.C:
			var left []string
			for t, done := range waits {
				select {
				case <-done:
				default:
					left = append(left, t.label())
				}
			}
			log := zerolog.Ctx(ctx)
			log.Warn().Strs("commands", left).Dur("waited", r.exitWait).Msg("Closed a session before its shell commands exited")
			return
		}
	}
}

// shellsChangedMsg reports the running background commands changed, so the daemon pushes the new count to every window.
type shellsChangedMsg struct{}

func (a *Agent) shellsChanged() {
	if a.uiSend != nil {
		a.uiSend(shellsChangedMsg{})
	}
}

// Shells lists the background commands still running.
func (a *Agent) Shells() []serverapi.Shell {
	out := []serverapi.Shell{}
	for _, t := range a.shellTasks.running() {
		out = append(out, serverapi.Shell{ID: t.id, Command: t.command, Started: t.started})
	}
	return out
}

// ShellOutput reads the end of a background command's output without moving where BashOutput reads from.
func (a *Agent) ShellOutput(id string) (serverapi.ShellOutput, bool) {
	t := a.shellTasks.Get(id)
	if t == nil {
		return serverapi.ShellOutput{}, false
	}
	content, written := t.output().tail(shellTailBytes)
	return serverapi.ShellOutput{Content: content, Bytes: written}, true
}

// StopShell stops a running background command for the user; the model is told at its next turn, which this doesn't start.
func (a *Agent) StopShell(id string) (found, stopped bool) {
	t := a.shellTasks.Get(id)
	if t == nil {
		return false, false
	}
	return true, a.stopShell(t, "by the user")
}

// stopShell stops t, reporting whether it still ran; why completes "was stopped …" for the model.
func (a *Agent) stopShell(t *shellTask, why string) bool {
	if !a.shellTasks.Kill(t) {
		return false
	}
	a.queueSubagentOutcome(subagentOutcome{id: t.id, description: t.label(), remote: t.remote, shellStopped: why, err: context.Canceled}, t.epoch)
	return true
}

// recordCommandsStoppedByUnload tells the model which commands an idle unload is about to stop, whose exits it won't hear of.
func (a *Agent) recordCommandsStoppedByUnload() {
	for _, t := range a.shellTasks.running() {
		a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: fmt.Sprintf("[Background command %s (%s) was stopped because its session sat idle for %d hours]\n(its output is gone; run it again if you still need the result)", t.id, sanitizeNoticeField(t.label()), int(commandIdleTimeout.Hours()))})
	}
}

func (a *Agent) queueShellExit(t *shellTask) {
	if t.monitor != nil {
		a.queueMonitorEnd(t)
		return
	}
	status, exitCode := t.snapshot()
	if status == shellKilled || status == shellLeft {
		return
	}
	outcome := subagentOutcome{id: t.id, description: t.label(), remote: t.remote, shellExit: &exitCode}
	if t.sandboxHint != "" && exitCode != 0 {
		if out, _ := t.output().tail(maxShellBufferBytes); t.deniedBeforeMove || likelySandboxDenied(out) {
			outcome.hint = t.sandboxHint
		}
	}
	if t.saved != nil {
		outcome.delivered = t.saved.settle
		if t.saved.lost {
			outcome.hint = "it was cut off before it recorded an exit code, as when the computer restarts, so check its output before relying on it"
		}
	}
	if !a.queueSubagentOutcome(outcome, t.epoch) && t.saved != nil {
		t.saved.settle() // The user cleared the conversation it belonged to.
	}
}

type moveSignalKey struct{}

// withMoveSignal lets a running call hear send now: closing moved asks it to carry on in the background.
func withMoveSignal(ctx context.Context, moved <-chan struct{}) context.Context {
	return context.WithValue(ctx, moveSignalKey{}, moved)
}

func moveSignal(ctx context.Context) <-chan struct{} {
	moved, _ := ctx.Value(moveSignalKey{}).(<-chan struct{})
	return moved
}

// canMoveToBackground: a running command moves into the main session's background shells.
func (t *BashTool) canMoveToBackground() bool { return t.movableShells() != nil }

func (t *BashTool) movableShells() *shellTaskRegistry {
	if t.shells != nil {
		return t.shells
	}
	if t.mainShells == nil {
		return nil
	}
	return t.mainShells()
}

// movableOutput holds a foreground command's output until it moves, then feeds its background buffer.
type movableOutput struct {
	mu sync.Mutex
	fg textutil.BoundedOutput
	bg io.Writer
}

func (o *movableOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.bg != nil {
		return o.bg.Write(p)
	}
	return o.fg.Write(p)
}

const shellTailLines = 5

// tailLineMax keeps the end of a longer line, which is what a window's last rows show of it.
const tailLineMax = 1024

// lineTail keeps and counts non-empty lines; a carriage return ends one too, as a progress bar redraws it.
type lineTail struct {
	mu      sync.Mutex
	lines   []string
	partial []byte
	count   int
}

func (l *lineTail) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, b := range p {
		if b != '\n' && b != '\r' {
			l.partial = append(l.partial, b)
			// Trimmed in batches, so a long line costs no copy per byte.
			if len(l.partial) > 2*tailLineMax {
				l.partial = append(l.partial[:0], l.partial[len(l.partial)-tailLineMax:]...)
			}
			continue
		}
		if len(l.partial) == 0 {
			continue
		}
		l.count++
		l.lines = append(l.lines, lineEnd(l.partial))
		if len(l.lines) > shellTailLines {
			l.lines = l.lines[1:]
		}
		l.partial = l.partial[:0]
	}
	return len(p), nil
}

func lineEnd(line []byte) string {
	line = line[max(len(line)-tailLineMax, 0):]
	// This cut, or Write's, can land inside a rune.
	for len(line) > 0 && !utf8.RuneStart(line[0]) {
		line = line[1:]
	}
	return strings.ToValidUTF8(string(line), "\uFFFD")
}

// newest returns the last shellTailLines lines, the one still being written included, and how many there are in all.
func (l *lineTail) newest() (tail []string, lines int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	tail, lines = slices.Clone(l.lines), l.count
	if len(l.partial) > 0 {
		tail = append(tail, lineEnd(l.partial))
		lines++
	}
	if len(tail) > shellTailLines {
		tail = tail[1:]
	}
	return tail, lines
}

// moveTo sends later output to w and returns what came before, which nothing writes to again.
func (o *movableOutput) moveTo(w io.Writer) *textutil.BoundedOutput {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.bg = w
	return &o.fg
}

// runMovable runs a foreground command that send now or the user can move into the background registry.
func (t *BashTool) runMovable(ctx context.Context, args bashArgs, call shellCall, timeout time.Duration, sendNow <-chan struct{}) (string, error) {
	description := ""
	if args.Description != nil {
		description = *args.Description
	}
	// A send now during the command's own prompt came before it ran.
	select {
	case <-sendNow:
		return "", errNotRun
	default:
	}
	shells := t.movableShells()
	task := shells.newTask(args.Command, description)
	task.remote = call.remote // A moved child's Bash reports to the root, not the child's next turn.
	task.sandboxHint = call.sandbox.deniedHint()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	before, cause, err := shells.foreground(runCtx, task, call.workdir, "bash", call.overrides, call.sandbox, foregroundHooks{sendNow: sendNow, byUser: shells.backgroundAsked()})
	if err != nil {
		return before, err
	}
	switch {
	case cause == notMoved:
		return before, nil
	case cause == movedByUser && t.shells == nil:
		return withOutputSoFar(fmt.Sprintf("Command was moved to the main session's background commands by the user with ID: %s. The main session is told when it exits; carry on without running it again or waiting for it.", task.id), before), nil
	case cause == movedByUser:
		return withOutputSoFar(fmt.Sprintf("Command was moved to the background by the user with ID: %[1]s. Read the rest of its output with BashOutput (bash_id %[1]s) and stop it with KillShell; you will be notified when it exits, so carry on without waiting for it.", task.id), before), nil
	case t.shells == nil:
		return fmt.Sprintf("The user sent a message while this command ran, so it moved to the main session's background commands with ID: %s and is still running. Its output so far:\n%s\nThe main session is told when it exits; do not run it again or wait for it.", task.id, before), nil
	}
	return fmt.Sprintf("The user sent a message while this command ran, so it moved to the background with ID: %s and is still running. Its output so far:\n%s\nRead the rest with BashOutput (bash_id %s); stop it with KillShell. You will be notified when it exits.", task.id, before, task.id), nil
}

type moveCause int

const (
	notMoved moveCause = iota
	movedBySendNow
	movedByUser
)

type foregroundHooks struct {
	// sendNow and byUser move the command to the background once one closes.
	sendNow, byUser <-chan struct{}
	// watch hears the newest lines every foregroundWatchEvery.
	watch func(tail []string, lines int)
}

const foregroundWatchEvery = 500 * time.Millisecond

// foreground runs t until it exits, ctx ends or the registry closes, or moves it into the registry once a hook asks; it returns the output so far, what moved it, and errShellsClosed once the registry closed on it.
func (r *shellTaskRegistry) foreground(ctx context.Context, t *shellTask, workdir, shell string, overrides map[string]string, sb *shellSandbox, hooks foregroundHooks) (string, moveCause, error) {
	var stdout, stderr movableOutput
	var out, errOut io.Writer = &stdout, &stderr
	var watching <-chan time.Time
	var tail lineTail
	if hooks.watch != nil {
		out, errOut = io.MultiWriter(&stdout, &tail), io.MultiWriter(&stderr, &tail)
		ticker := time.NewTicker(foregroundWatchEvery)
		defer ticker.Stop()
		watching = ticker.C
	}
	left, err := r.enterForeground(t)
	if err != nil {
		return "", notMoved, err
	}
	defer left()
	if r.entered != nil {
		r.entered(t)
	}
	if err := r.launchForeground(ctx, t, workdir, shell, overrides, sb, out, errOut); errors.Is(err, errShellsClosed) {
		return "", notMoved, err
	} else if err != nil {
		return "Error: " + err.Error(), notMoved, nil
	}
	exited := make(chan error, 1)
	go r.reapForeground(t, exited)
	var cause moveCause
	for cause == notMoved {
		select {
		case err := <-exited:
			return shellResult(&stdout.fg, &stderr.fg, err, t.sandboxHint), notMoved, nil
		case <-watching:
			hooks.watch(tail.newest())
		case <-hooks.sendNow:
			cause = movedBySendNow
		case <-hooks.byUser:
			cause = movedByUser
		case <-ctx.Done():
			t.cancel()
			return shellResult(&stdout.fg, &stderr.fg, <-exited, t.sandboxHint), notMoved, nil
		case <-r.closing:
			t.cancel()
			return shellResult(&stdout.fg, &stderr.fg, <-exited, t.sandboxHint), notMoved, errShellsClosed
		}
	}
	var before string
	if err := r.adopt(t, func() {
		before = shellResult(stdout.moveTo(&t.out), stderr.moveTo(&t.out), nil, "")
		t.deniedBeforeMove = t.sandboxHint != "" && likelySandboxDenied(before)
	}); err != nil {
		if errors.Is(err, errShellExited) {
			err = nil
		}
		return shellResult(&stdout.fg, &stderr.fg, <-exited, t.sandboxHint), notMoved, err
	}
	return before, cause, nil
}

func shellStatusLine(t *shellTask) string {
	status, exitCode := t.snapshot()
	switch status {
	case shellRunning:
		return fmt.Sprintf("%s (%s) status: running", t.id, t.label())
	case shellKilled:
		return fmt.Sprintf("%s (%s) status: killed", t.id, t.label())
	default:
		return fmt.Sprintf("%s (%s) status: completed (exit code %d)", t.id, t.label(), exitCode)
	}
}

type BashOutputTool struct {
	shells *shellTaskRegistry
}

type bashOutputArgs struct {
	BashID string `json:"bash_id"`
	Filter string `json:"filter,omitempty"`
}

func (t *BashOutputTool) Name() string { return "BashOutput" }

func (t *BashOutputTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "BashOutput", Arg: "bash_id"}
}

func (t *BashOutputTool) Description() string {
	return "Retrieve new output from a background command started with Bash run_in_background. Each call returns only output produced since the last call, plus the command's status and exit code once it finishes. You are notified when the command exits, so use this only when you need interim output before then; never poll for completion."
}

func (t *BashOutputTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"bash_id": map[string]any{
				"type":        "string",
				"description": "The background command id returned by Bash (e.g. bash-1)",
			},
			"filter": map[string]any{
				"type":        "string",
				"description": "Optional regex; only output lines matching it are returned. Non-matching lines are still consumed.",
			},
		},
		"required": []string{"bash_id"},
	}
}

func (t *BashOutputTool) Execute(_ context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[bashOutputArgs](rawArgs)
	if err != nil {
		return "", err
	}
	task := t.shells.Get(args.BashID)
	if task == nil {
		return fmt.Sprintf("Error: no background command with id %s", args.BashID), nil
	}
	var filter *regexp.Regexp
	if args.Filter != "" {
		filter, err = regexp.Compile(args.Filter)
		if err != nil {
			return fmt.Sprintf("Error: invalid filter regex: %s", err), nil
		}
	}
	chunk, dropped := task.consume()
	if filter != nil {
		chunk = filterLines(chunk, filter)
	}

	var b strings.Builder
	b.WriteString(shellStatusLine(task))
	if dropped > 0 {
		fmt.Fprintf(&b, "\n[%d bytes of unread output were dropped; only the most recent %dKB are retained]", dropped, maxShellBufferBytes/1024)
	}
	if chunk == "" {
		b.WriteString("\n(no new output)")
		return b.String(), nil
	}
	b.WriteString("\nNew output:\n")
	b.WriteString(chunk)
	return b.String(), nil
}

func filterLines(s string, re *regexp.Regexp) string {
	var b strings.Builder
	for line := range strings.SplitSeq(s, "\n") {
		if line != "" && re.MatchString(line) {
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	return b.String()
}

type KillShellTool struct {
	shells *shellTaskRegistry
}

type killShellArgs struct {
	ShellID string `json:"shell_id"`
}

func (t *KillShellTool) Name() string { return "KillShell" }

func (t *KillShellTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "KillShell", Arg: "shell_id"}
}

func (t *KillShellTool) Description() string {
	return "Stop a background command started with Bash run_in_background, killing its whole process tree. Output it already produced remains readable with BashOutput."
}

func (t *KillShellTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"shell_id": map[string]any{
				"type":        "string",
				"description": "The background command id returned by Bash (e.g. bash-1)",
			},
		},
		"required": []string{"shell_id"},
	}
}

func (t *KillShellTool) Execute(_ context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[killShellArgs](rawArgs)
	if err != nil {
		return "", err
	}
	task := t.shells.Get(args.ShellID)
	if task == nil {
		return fmt.Sprintf("Error: no background command with id %s", args.ShellID), nil
	}
	if !t.shells.Kill(task) {
		status, exitCode := task.snapshot()
		if status == shellKilled {
			return fmt.Sprintf("%s was already killed", task.id), nil
		}
		return fmt.Sprintf("%s already exited with code %d; nothing to kill", task.id, exitCode), nil
	}
	return fmt.Sprintf("Killed %s (%s)", task.id, task.label()), nil
}
