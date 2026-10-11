package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
}

func newShellTaskRegistry(epoch func() int, onExit func(*shellTask)) *shellTaskRegistry {
	return &shellTaskRegistry{tasks: map[string]*shellTask{}, epoch: epoch, onExit: onExit}
}

func (r *shellTaskRegistry) Start(ctx context.Context, workspace, command, description string, env map[string]string) (*shellTask, error) {
	t := &shellTask{
		command:     command,
		description: description,
		started:     time.Now(),
		status:      shellRunning,
	}
	if r.epoch != nil {
		t.epoch = r.epoch()
	}
	// The command outlives the turn that started it, so it hangs off a detached
	// context that only Kill and session teardown cancel.
	cmdCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cmd := exec.CommandContext(cmdCtx, "bash", "-c", command)
	cmd.Dir = workspace
	cmd.Env = commandEnv(env)
	procgroup.Set(cmd)
	// Kill the whole process group on cancel so backgrounded children don't outlive the command.
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdout = &t.out
	cmd.Stderr = &t.out
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	t.cmd = cmd
	t.cancel = cancel

	r.mu.Lock()
	r.seq++
	t.id = fmt.Sprintf("bash-%d", r.seq)
	r.tasks[t.id] = t
	r.order = append(r.order, t.id)
	r.mu.Unlock()

	go r.reap(t)
	return t, nil
}

func (r *shellTaskRegistry) reap(t *shellTask) {
	err := t.cmd.Wait()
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

func (r *shellTaskRegistry) Running() int {
	n := 0
	for _, t := range r.List() {
		if status, _ := t.snapshot(); status == shellRunning {
			n++
		}
	}
	return n
}

func (r *shellTaskRegistry) KillAll() {
	for _, t := range r.List() {
		r.Kill(t)
	}
}

func (a *Agent) queueShellExit(t *shellTask) {
	status, exitCode := t.snapshot()
	if status == shellKilled {
		return
	}
	a.queueSubagentOutcome(subagentOutcome{id: t.id, description: t.label(), shellExit: &exitCode}, t.epoch)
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
