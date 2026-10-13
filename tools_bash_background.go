package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/procgroup"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
)

const maxShellBufferBytes = 200 * 1024

type shellTaskStatus string

const (
	shellRunning   shellTaskStatus = "running"
	shellCompleted shellTaskStatus = "completed"
	shellKilled    shellTaskStatus = "killed"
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
	id          string
	command     string
	description string
	epoch       int
	started     time.Time
	out         shellBuffer

	mu       sync.Mutex
	cmd      *exec.Cmd
	cancel   context.CancelFunc
	status   shellTaskStatus
	exitCode int
	readPos  int
	// reaped: the foreground waiter saw the command exit, so send now can no longer move it.
	reaped bool
}

func (t *shellTask) label() string {
	if t.description != "" {
		return t.description
	}
	return shellDisplayLabel(t.command, 40)
}

func (t *shellTask) consume() (chunk string, dropped int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	chunk, t.readPos, dropped = t.out.readFrom(t.readPos)
	return chunk, dropped
}

func (t *shellTask) snapshot() (status shellTaskStatus, exitCode int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status, t.exitCode
}

func shellDisplayLabel(s string, max int) string {
	return textutil.Clip(strings.Join(strings.Fields(s), " "), max)
}

type shellTaskRegistry struct {
	mu    sync.Mutex
	tasks map[string]*shellTask
	order []string
	seq   int

	epoch  func() int
	onExit func(*shellTask)
	// onChange runs, outside every lock, once a command starts, moves in, ends or is stopped.
	onChange func()
}

func newShellTaskRegistry(epoch func() int, onExit func(*shellTask), onChange func()) *shellTaskRegistry {
	return &shellTaskRegistry{tasks: map[string]*shellTask{}, epoch: epoch, onExit: onExit, onChange: onChange}
}

func (r *shellTaskRegistry) changed() {
	if r.onChange != nil {
		r.onChange()
	}
}

func (r *shellTaskRegistry) Start(ctx context.Context, workspace, command, description string, env map[string]string) (*shellTask, error) {
	t := r.newTask(command, description)
	if err := t.launch(ctx, workspace, env, &t.out, &t.out); err != nil {
		return nil, err
	}
	r.add(t)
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
	}
	if r.epoch != nil {
		t.epoch = r.epoch()
	}
	return t
}

func (t *shellTask) launch(ctx context.Context, workspace string, env map[string]string, stdout, stderr io.Writer) error {
	// The command outlives the turn that started it, so it hangs off a detached
	// context that only Kill and session teardown cancel.
	cmdCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cmd := exec.CommandContext(cmdCtx, "bash", "-c", t.command)
	cmd.Dir = workspace
	cmd.Env = commandEnv(env)
	procgroup.Set(cmd)
	// Kill the whole process group on cancel so backgrounded children don't outlive the command.
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	t.cmd = cmd
	t.cancel = cancel
	return nil
}

func (r *shellTaskRegistry) add(t *shellTask) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	t.id = fmt.Sprintf("bash-%d", r.seq)
	r.tasks[t.id] = t
	r.order = append(r.order, t.id)
}

// adopt moves a foreground command into the registry, reporting false once it has exited.
func (r *shellTaskRegistry) adopt(t *shellTask) bool {
	t.mu.Lock()
	if t.reaped {
		t.mu.Unlock()
		return false
	}
	r.add(t)
	t.mu.Unlock()
	r.changed()
	return true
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
	t.cancel()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	exitCode := 0
	if err != nil {
		exitCode = -1
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			exitCode = exitErr.ExitCode()
		}
	}
	t.mu.Lock()
	if t.status == shellRunning {
		t.status = shellCompleted
	}
	t.exitCode = exitCode
	t.mu.Unlock()
	if r.onExit != nil {
		r.onExit(t)
	}
	r.changed()
}

func (r *shellTaskRegistry) Kill(t *shellTask) bool {
	t.mu.Lock()
	if t.status != shellRunning {
		t.mu.Unlock()
		return false
	}
	t.status = shellKilled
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
	content, written := t.out.tail(shellTailBytes)
	return serverapi.ShellOutput{Content: content, Bytes: written}, true
}

// StopShell stops a running background command for the user; the model is told at its next turn, which this doesn't start.
func (a *Agent) StopShell(id string) (found, stopped bool) {
	t := a.shellTasks.Get(id)
	if t == nil {
		return false, false
	}
	if !a.shellTasks.Kill(t) {
		return true, false
	}
	a.queueSubagentOutcome(subagentOutcome{id: t.id, description: t.label(), shellStopped: true, err: context.Canceled}, t.epoch)
	return true, true
}

func (a *Agent) queueShellExit(t *shellTask) {
	status, exitCode := t.snapshot()
	if status == shellKilled {
		return
	}
	a.queueSubagentOutcome(subagentOutcome{id: t.id, description: t.label(), shellExit: &exitCode}, t.epoch)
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
	fg boundedCommandOutput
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

// moveTo sends later output to w and returns what came before, which nothing writes to again.
func (o *movableOutput) moveTo(w io.Writer) *boundedCommandOutput {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.bg = w
	return &o.fg
}

// runMovable runs a foreground command that send now can move into the background registry.
func (t *BashTool) runMovable(ctx context.Context, args bashArgs, workdir string, timeout time.Duration, moved <-chan struct{}) (string, error) {
	description := ""
	if args.Description != nil {
		description = *args.Description
	}
	// A send now during the command's own prompt came before it ran.
	select {
	case <-moved:
		return "", errNotRun
	default:
	}
	shells := t.movableShells()
	task := shells.newTask(args.Command, description)
	var stdout, stderr movableOutput
	if err := task.launch(ctx, workdir, args.Env, &stdout, &stderr); err != nil {
		return shellResult(&stdout.fg, &stderr.fg, err), nil
	}
	exited := make(chan error, 1)
	go shells.reapForeground(task, exited)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-exited:
		return shellResult(&stdout.fg, &stderr.fg, err), nil
	case <-moved:
		if !shells.adopt(task) {
			return shellResult(&stdout.fg, &stderr.fg, <-exited), nil
		}
		before := shellResult(stdout.moveTo(&task.out), stderr.moveTo(&task.out), nil)
		if t.shells == nil {
			return fmt.Sprintf("The user sent a message while this command ran, so it moved to the main session's background commands with ID: %s and is still running. Its output so far:\n%s\nThe main session is told when it exits; do not run it again or wait for it.", task.id, before), nil
		}
		return fmt.Sprintf("The user sent a message while this command ran, so it moved to the background with ID: %s and is still running. Its output so far:\n%s\nRead the rest with BashOutput (bash_id %s); stop it with KillShell. You will be notified when it exits.", task.id, before, task.id), nil
	case <-ctx.Done():
	case <-timer.C:
	}
	task.cancel()
	return shellResult(&stdout.fg, &stderr.fg, <-exited), nil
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
