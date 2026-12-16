package piko

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
)

func waitShellExit(t *testing.T, exited chan *shellTask) *shellTask {
	t.Helper()
	select {
	case task := <-exited:
		return task
	case <-time.After(10 * time.Second):
		t.Fatal("background command did not exit")
		return nil
	}
}

func TestShellBufferKeepsTail(t *testing.T) {
	var b shellBuffer
	if _, err := b.Write([]byte(strings.Repeat("a", maxShellBufferBytes))); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte("tail")); err != nil {
		t.Fatal(err)
	}
	chunk, pos, dropped := b.readFrom(0)
	if dropped != 4 {
		t.Errorf("dropped = %d, want 4", dropped)
	}
	if len(chunk) != maxShellBufferBytes || !strings.HasSuffix(chunk, "tail") {
		t.Errorf("chunk length = %d, suffix tail = %v", len(chunk), strings.HasSuffix(chunk, "tail"))
	}
	rest, _, restDropped := b.readFrom(pos)
	if rest != "" || restDropped != 0 {
		t.Errorf("second read = %q (dropped %d), want empty", rest, restDropped)
	}
}

func TestBackgroundShellRoundtrip(t *testing.T) {
	exited := make(chan *shellTask, 1)
	reg := newShellTaskRegistry(func() int { return 0 }, func(task *shellTask) { exited <- task }, nil)
	task, err := reg.Start(t.Context(), t.TempDir(), "printf out; printf err 1>&2; exit 3", "probe", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if task.id != "bash-1" {
		t.Errorf("id = %q, want bash-1", task.id)
	}
	waitShellExit(t, exited)
	status, exitCode := task.snapshot()
	if status != shellCompleted || exitCode != 3 {
		t.Errorf("status = %s exit %d, want completed exit 3", status, exitCode)
	}
	chunk, dropped := task.consume()
	if !strings.Contains(chunk, "out") || !strings.Contains(chunk, "err") || dropped != 0 {
		t.Errorf("consume = %q (dropped %d), want stdout and stderr", chunk, dropped)
	}
	if chunk, _ = task.consume(); chunk != "" {
		t.Errorf("second consume = %q, want empty", chunk)
	}
}

// The tail keeps the newest lines, the one still being written included, and a carriage return ends a line.
func TestLineTailKeepsTheNewestLines(t *testing.T) {
	var l lineTail
	_, _ = io.WriteString(&l, "one\n\ntwo\nthree\r50%\r100%\nfour\nfive\nsix\nseve")
	if tail, lines := l.newest(); !slices.Equal(tail, []string{"100%", "four", "five", "six", "seve"}) || lines != 9 {
		t.Errorf("newest = %q, %d; want the last five of nine", tail, lines)
	}
	_, _ = io.WriteString(&l, "n\nstart"+strings.Repeat("é", 2*tailLineMax)+"end\n")
	if tail, _ := l.newest(); tail[len(tail)-2] != "seven" || !strings.HasSuffix(tail[len(tail)-1], "éend") || strings.Contains(tail[len(tail)-1], "start") || len(tail[len(tail)-1]) > tailLineMax || strings.ContainsRune(tail[len(tail)-1], utf8.RuneError) {
		t.Errorf("newest = %q, want the finished line and a long one cut to its end on a rune", tail)
	}
}

func TestBackgroundShellKillStaysSilent(t *testing.T) {
	agent := &Agent{}
	exited := make(chan *shellTask, 1)
	reg := newShellTaskRegistry(agent.currentSubagentEpoch, func(task *shellTask) {
		agent.queueShellExit(task)
		exited <- task
	}, nil)
	task, err := reg.Start(t.Context(), t.TempDir(), "sleep 30", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reg.Kill(task) {
		t.Fatal("Kill reported the task was not running")
	}
	waitShellExit(t, exited)
	if status, _ := task.snapshot(); status != shellKilled {
		t.Errorf("status = %s, want killed", status)
	}
	if agent.PendingSubagentWork() {
		t.Error("a killed command queued an exit notice")
	}
	if reg.Kill(task) {
		t.Error("Kill reported an already-killed task as running")
	}
}

func TestBashRunInBackgroundDeliversExitNotice(t *testing.T) {
	agent := &Agent{}
	exited := make(chan *shellTask, 1)
	reg := newShellTaskRegistry(agent.currentSubagentEpoch, func(task *shellTask) {
		agent.queueShellExit(task)
		exited <- task
	}, nil)
	tool := &BashTool{workspace: t.TempDir(), engine: permissions.NewEngine(permissions.ModeBypass, nil), shells: reg}
	args, _ := json.Marshal(bashArgs{Command: "printf hello", RunInBackground: new(true), Description: new("say hello")})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "Command running in background with ID: bash-1") {
		t.Errorf("result = %q, want the background id", result)
	}
	waitShellExit(t, exited)
	if !agent.PendingSubagentWork() {
		t.Fatal("exit was not queued for delivery")
	}
	if n := agent.deliverPendingSubagentResults(); n != 1 {
		t.Fatalf("delivered = %d, want 1", n)
	}
	msgs := agent.Messages()
	if len(msgs) != 1 {
		t.Fatalf("messages = %d, want 1", len(msgs))
	}
	content, _ := msgs[0].Content.(string)
	if !strings.HasPrefix(content, "[Background command bash-1 (say hello) exited with code 0]") {
		t.Errorf("notice = %q", content)
	}
	if !isSyntheticUserMessage(content) {
		t.Error("the exit notice is not treated as synthetic")
	}

	out := &BashOutputTool{shells: reg}
	outArgs, _ := json.Marshal(bashOutputArgs{BashID: "bash-1"})
	reply, err := out.Execute(t.Context(), outArgs)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, "status: completed (exit code 0)") || !strings.Contains(reply, "hello") {
		t.Errorf("BashOutput = %q", reply)
	}
	if reply, _ = out.Execute(t.Context(), outArgs); !strings.Contains(reply, "(no new output)") {
		t.Errorf("second BashOutput = %q, want no new output", reply)
	}
}

func TestBashRunInBackgroundUnavailableToSubagents(t *testing.T) {
	tool := &BashTool{workspace: t.TempDir(), engine: permissions.NewEngine(permissions.ModeBypass, nil)}
	args, _ := json.Marshal(bashArgs{Command: "printf hi", RunInBackground: new(true)})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "Error: background execution is only available in the main session") {
		t.Errorf("result = %q", result)
	}
}

func TestBashOutputFilterAndUnknownID(t *testing.T) {
	exited := make(chan *shellTask, 1)
	reg := newShellTaskRegistry(nil, func(task *shellTask) { exited <- task }, nil)
	if _, err := reg.Start(t.Context(), t.TempDir(), "printf 'keep 1\\nskip 2\\nkeep 3\\n'", "emit lines", nil, nil); err != nil {
		t.Fatal(err)
	}
	waitShellExit(t, exited)

	out := &BashOutputTool{shells: reg}
	args, _ := json.Marshal(bashOutputArgs{BashID: "bash-1", Filter: "^keep"})
	reply, err := out.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, "keep 1") || !strings.Contains(reply, "keep 3") || strings.Contains(reply, "skip 2") {
		t.Errorf("filtered output = %q", reply)
	}

	args, _ = json.Marshal(bashOutputArgs{BashID: "bash-1", Filter: "("})
	if reply, _ = out.Execute(t.Context(), args); !strings.Contains(reply, "Error: invalid filter regex") {
		t.Errorf("bad regex reply = %q", reply)
	}

	args, _ = json.Marshal(bashOutputArgs{BashID: "bash-9"})
	if reply, _ = out.Execute(t.Context(), args); reply != "Error: no background command with id bash-9" {
		t.Errorf("unknown id reply = %q", reply)
	}
}

func TestKillShellTool(t *testing.T) {
	exited := make(chan *shellTask, 2)
	reg := newShellTaskRegistry(nil, func(task *shellTask) { exited <- task }, nil)
	if _, err := reg.Start(t.Context(), t.TempDir(), "sleep 30", "server", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Start(t.Context(), t.TempDir(), "true", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	waitShellExit(t, exited)

	kill := &KillShellTool{shells: reg}
	args, _ := json.Marshal(killShellArgs{ShellID: "bash-1"})
	reply, err := kill.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if reply != "Killed bash-1 (server)" {
		t.Errorf("kill reply = %q", reply)
	}
	waitShellExit(t, exited)
	if reply, _ = kill.Execute(t.Context(), args); reply != "bash-1 was already killed" {
		t.Errorf("second kill reply = %q", reply)
	}

	args, _ = json.Marshal(killShellArgs{ShellID: "bash-2"})
	if reply, _ = kill.Execute(t.Context(), args); reply != "bash-2 already exited with code 0; nothing to kill" {
		t.Errorf("kill exited reply = %q", reply)
	}

	args, _ = json.Marshal(killShellArgs{ShellID: "bash-7"})
	if reply, _ = kill.Execute(t.Context(), args); reply != "Error: no background command with id bash-7" {
		t.Errorf("kill unknown reply = %q", reply)
	}
}

// KillAllAndWait returns only once each killed command's exit has been handled, so no reaper outlives it.
func TestKillAllAndWaitReturnsAfterEachExitIsHandled(t *testing.T) {
	exited := make(chan *shellTask, 2)
	reg := newShellTaskRegistry(nil, func(task *shellTask) { exited <- task }, nil)
	var tasks []*shellTask
	for range 2 {
		task, err := reg.Start(t.Context(), t.TempDir(), "sleep 30", "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	reg.KillAllAndWait(t.Context())
	if got := len(exited); got != 2 {
		t.Errorf("exits handled when KillAllAndWait returned = %d, want 2", got)
	}
	for _, task := range tasks {
		select {
		case <-task.done:
		default:
			t.Errorf("KillAllAndWait gave up on %s instead of seeing its exit handled", task.id)
		}
	}
}

// Once closed, the registry starts nothing and kills a foreground command instead of adopting it.
func TestClosedRegistryRefusesNewCommands(t *testing.T) {
	reg := newShellTaskRegistry(nil, nil, nil)
	moving := reg.newTask("sleep 30", "")
	if err := moving.launch(t.Context(), t.TempDir(), "bash", nil, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go reg.reapForeground(moving, exited)
	reg.KillAllAndWait(t.Context())

	if _, err := reg.Start(t.Context(), t.TempDir(), "sleep 30", "", nil, nil); !errors.Is(err, errShellsClosed) {
		t.Errorf("Start after close = %v, want %v", err, errShellsClosed)
	}
	if err := reg.adopt(moving, nil); !errors.Is(err, errShellsClosed) {
		t.Errorf("adopt on a closed registry = %v, want %v", err, errShellsClosed)
	}
	select {
	case err := <-exited:
		if err == nil {
			t.Error("the command a closed registry refused exited successfully instead of being killed")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the command a closed registry refused was left running")
	}
	if got := len(reg.List()); got != 0 {
		t.Errorf("registered commands = %d, want 0", got)
	}
}

func TestShellRegistryListAndKillAll(t *testing.T) {
	exited := make(chan *shellTask, 2)
	reg := newShellTaskRegistry(nil, func(task *shellTask) { exited <- task }, nil)
	if _, err := reg.Start(t.Context(), t.TempDir(), "sleep 30", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Start(t.Context(), t.TempDir(), "sleep 30", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := reg.Running(); got != 2 {
		t.Fatalf("running = %d, want 2", got)
	}
	reg.KillAll()
	waitShellExit(t, exited)
	waitShellExit(t, exited)
	if got := reg.Running(); got != 0 {
		t.Errorf("running after KillAll = %d, want 0", got)
	}
	ids := []string{}
	for _, task := range reg.List() {
		ids = append(ids, task.id)
	}
	if strings.Join(ids, ",") != "bash-1,bash-2" {
		t.Errorf("list order = %v", ids)
	}
}

func TestClearSubagentsKillsShells(t *testing.T) {
	agent := &Agent{}
	exited := make(chan *shellTask, 1)
	reg := newShellTaskRegistry(agent.currentSubagentEpoch, func(task *shellTask) {
		agent.queueShellExit(task)
		exited <- task
	}, nil)
	agent.shellTasks = reg
	task, err := reg.Start(t.Context(), t.TempDir(), "sleep 30", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	agent.ClearSubagents(t.Context())
	waitShellExit(t, exited)
	if status, _ := task.snapshot(); status != shellKilled {
		t.Errorf("status = %s, want killed", status)
	}
	if agent.PendingSubagentWork() {
		t.Error("a cleared conversation still queued a shell exit")
	}
}

func TestStaleEpochShellExitIsDropped(t *testing.T) {
	agent := &Agent{}
	agent.subagentEpoch = 1
	task := &shellTask{id: "bash-1", command: "true", status: shellCompleted}
	agent.queueShellExit(task)
	if agent.PendingSubagentWork() {
		t.Error("an exit from an abandoned conversation was queued")
	}
}

// The running set changes on a start, a move into the registry, a stop and an exit, and each one reaches the windows.
func TestRegistryReportsEveryChangeToTheRunningSet(t *testing.T) {
	changes := make(chan struct{}, 8)
	exited := make(chan *shellTask, 2)
	reg := newShellTaskRegistry(nil, func(task *shellTask) { exited <- task }, func() { changes <- struct{}{} })
	changed := func(what string) {
		t.Helper()
		select {
		case <-changes:
		default:
			t.Fatalf("%s reported no change", what)
		}
		for len(changes) > 0 {
			<-changes
		}
	}

	started, err := reg.Start(t.Context(), t.TempDir(), "sleep 30", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	changed("a start")
	moved := reg.newTask("sleep 30", "")
	if err := moved.launch(t.Context(), t.TempDir(), "bash", nil, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	go reg.reapForeground(moved, make(chan error, 1))
	if err := reg.adopt(moved, nil); err != nil {
		t.Fatal("a running command did not move")
	}
	changed("a move")
	reg.Kill(started)
	changed("a stop")
	reg.Kill(moved)
	waitShellExit(t, exited)
	waitShellExit(t, exited)
	for len(changes) > 0 {
		<-changes
	}
	if _, err := reg.Start(t.Context(), t.TempDir(), "true", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"the start", "the exit"} {
		select {
		case <-changes:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s reported no change", what)
		}
	}
}

// A command that exited just as send now arrived has no exit notice coming, so it must not move.
func TestAdoptRefusesACommandThatAlreadyExited(t *testing.T) {
	reg := newShellTaskRegistry(nil, nil, nil)
	task := reg.newTask("true", "")
	if err := task.launch(t.Context(), t.TempDir(), "bash", nil, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go reg.reapForeground(task, exited)
	if err := <-exited; err != nil {
		t.Fatal(err)
	}
	if reg.adopt(task, nil) == nil {
		t.Error("adopted a command that had already exited")
	}
	if n := len(reg.List()); n != 0 {
		t.Errorf("registry holds %d tasks, want none", n)
	}
}

// A command stopped before it starts never runs, though a running one outlives its caller.
func TestLaunchRefusesACommandAlreadyStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	task := newShellTaskRegistry(nil, nil, nil).newTask("true", "")
	if err := task.launch(ctx, t.TempDir(), "bash", nil, nil, io.Discard, io.Discard); !errors.Is(err, context.Canceled) {
		t.Errorf("launch = %v, want the stop", err)
	}
}

// Closing the registry stops a foreground command and waits for it, so none outlives its session.
func TestClosingTheRegistryStopsAForegroundCommand(t *testing.T) {
	reg := newShellTaskRegistry(nil, nil, nil)
	dir := t.TempDir()
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	task := reg.newTask("touch started; sleep 30", "")
	go func() {
		out, _, err := reg.foreground(t.Context(), task, dir, "bash", nil, nil, foregroundHooks{})
		done <- result{out, err}
	}()
	testwait.Within(t, 10*time.Second, "the command to start", func() bool {
		_, err := os.Stat(filepath.Join(dir, "started"))
		return err == nil
	})
	reg.KillAllAndWait(t.Context())
	if task.cmd.ProcessState == nil {
		t.Fatal("KillAllAndWait returned while a foreground command still ran")
	}
	select {
	case r := <-done:
		if !errors.Is(r.err, errShellsClosed) {
			t.Errorf("foreground = %q, %v; want %v", r.out, r.err, errShellsClosed)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("foreground never returned")
	}
}

func TestAClosedRegistryRunsNoForegroundCommand(t *testing.T) {
	reg := newShellTaskRegistry(nil, nil, nil)
	reg.KillAllAndWait(t.Context())
	dir := t.TempDir()
	_, cause, err := reg.foreground(t.Context(), reg.newTask("touch ran", ""), dir, "bash", nil, nil, foregroundHooks{})
	if !errors.Is(err, errShellsClosed) || cause != notMoved {
		t.Errorf("foreground on a closed registry = %v, %v; want %v", cause, err, errShellsClosed)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("a closed registry ran a foreground command")
	}
}

// A command launched just as the registry closes is killed and waited for instead of registered.
func TestStartKillsACommandLaunchedAsTheRegistryCloses(t *testing.T) {
	reg := newShellTaskRegistry(nil, nil, nil)
	var launched *shellTask
	reg.launched = func(task *shellTask) {
		launched = task
		reg.KillAllAndWait(t.Context())
	}
	if _, err := reg.Start(t.Context(), t.TempDir(), "sleep 30", "", nil, nil); !errors.Is(err, errShellsClosed) {
		t.Fatalf("Start = %v, want %v", err, errShellsClosed)
	}
	if launched == nil {
		t.Fatal("the hook between launch and registration never ran")
	}
	state := launched.cmd.ProcessState
	if state == nil {
		t.Fatal("the command was not waited for")
	}
	if state.Exited() {
		t.Errorf("the command exited on its own (%v), want it killed", state)
	}
	if n := len(reg.List()); n != 0 {
		t.Errorf("registry holds %d tasks, want none", n)
	}
}

// Once closed, an exit the reaper handles late reports no change to the closed session.
func TestAClosedRegistryReportsNoChange(t *testing.T) {
	changes := make(chan struct{}, 8)
	reg := newShellTaskRegistry(nil, nil, func() { changes <- struct{}{} })
	task, err := reg.Start(t.Context(), t.TempDir(), "sleep 30", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-changes
	reg.KillAllAndWait(t.Context())
	<-task.done
	if n := len(changes); n != 0 {
		t.Errorf("a closed registry reported %d changes", n)
	}
}

// A registry that closes after a foreground command is counted but before it launches never starts it.
func TestARegistryClosingBeforeLaunchRunsNoForegroundCommand(t *testing.T) {
	reg := newShellTaskRegistry(nil, nil, nil)
	closed := make(chan struct{})
	reg.entered = func(*shellTask) {
		go func() {
			reg.KillAllAndWait(t.Context())
			close(closed)
		}()
		testwait.Within(t, 10*time.Second, "the registry to close", reg.isClosed)
	}
	task := reg.newTask("sleep 30", "")
	_, cause, err := reg.foreground(t.Context(), task, t.TempDir(), "bash", nil, nil, foregroundHooks{})
	if !errors.Is(err, errShellsClosed) || cause != notMoved {
		t.Errorf("foreground = %v, %v; want %v", cause, err, errShellsClosed)
	}
	if task.cmd != nil {
		t.Error("a closed registry launched a foreground command")
	}
	<-closed
}

// A second close after one that gave up on a command returns at once instead of waiting again.
func TestASecondKillAllAndWaitDoesNotWaitAgain(t *testing.T) {
	reg := newShellTaskRegistry(nil, nil, nil)
	reg.exitWait = 200 * time.Millisecond
	reg.foregrounds[reg.newTask("stuck", "")] = make(chan struct{})

	reg.KillAllAndWait(t.Context())
	start := time.Now()
	reg.KillAllAndWait(t.Context())
	if waited := time.Since(start); waited >= reg.exitWait {
		t.Errorf("the second KillAllAndWait waited %v", waited)
	}
}
