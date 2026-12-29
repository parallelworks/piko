package piko

import (
	"cmp"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/hostkey"
	"github.com/parallelworks/piko/internal/process"
	"github.com/parallelworks/piko/procgroup"
	"github.com/spf13/cobra"
)

// A background command runs under a runner: this binary started again, detached from the daemon. Only a command's
// parent learns its exit code, and a pipe dies with its reader, so the runner is what lets the command outlive the
// session's unload and the daemon. It saves the command's output and exit code in the command's folder, where whichever
// daemon hosts the session next finds them.

const (
	commandRecordFile = "command.json"
	commandExitFile   = "exit.json"
	// commandSettledFile marks a command whose end the conversation holds, or that was stopped on purpose, so no daemon
	// reports it again.
	commandSettledFile = "settled"
	// commandRunnerLock is held for as long as the runner lives. The kernel drops it with the runner, so unlike a pid it
	// never names another process.
	commandRunnerLock = "runner"

	commandRunnerStartTimeout = 30 * time.Second
	commandRunnerKillWait     = 5 * time.Second
)

// savedCommand is what a daemon that didn't start a command needs to go on with it.
type savedCommand struct {
	ID          string    `json:"id"`
	Command     string    `json:"command"`
	Description string    `json:"description,omitempty"`
	SandboxHint string    `json:"sandboxHint,omitempty"`
	Remote      bool      `json:"remote,omitempty"`
	Started     time.Time `json:"started"`
	// Machine is the hostkey.Current of the machine it runs on, as sessions can share a store across machines.
	Machine string `json:"machine"`
	Pid     int    `json:"pid"`
}

type commandExit struct {
	Code int `json:"code"`
}

// commandLaunch crosses to the runner as gob, which keeps strings that aren't UTF-8, such as a Latin-1 variable, and
// over a pipe, as Env can hold secrets.
type commandLaunch struct {
	Folder    string
	Record    savedCommand
	Path      string
	Args, Env []string
	Dir       string
	// Files counts the descriptors from 3 on that the command inherits, which a sandbox launch reads.
	Files int
}

type commandRunnerReply struct {
	Pid int `json:"pid,omitempty"`
	// Saved ends the replies: the command runs, and its folder says so.
	Saved bool   `json:"saved,omitempty"`
	Error string `json:"error,omitempty"`
}

// errCommandNotStarted says the runner failed before the command ran, so running it another way can't run it twice.
var errCommandNotStarted = errors.New("the command's runner did not start it")

func commandRunnerArgs() []string { return host.Current().Args("daemon", "run-command") }

func newDaemonRunCommandCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "run-command",
		Short:       "Run a session's background command, read from stdin, apart from the daemon",
		Hidden:      true,
		Args:        cobra.NoArgs,
		Annotations: map[string]string{"skipUpdateCheck": "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runBackgroundCommand(cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
}

// settleCommand marks the command kept in folder as needing no report.
func settleCommand(folder string) {
	_ = os.WriteFile(filepath.Join(folder, commandSettledFile), nil, 0o600)
}

func commandSettled(folder string) bool {
	_, err := os.Stat(filepath.Join(folder, commandSettledFile))
	return err == nil
}

// runBackgroundCommand is the runner's whole life. It replies with the command's pid once it runs, then that the pid is
// saved, or with an error in place of either.
func runBackgroundCommand(in io.Reader, out io.Writer) error {
	// Replying to a daemon that died would otherwise end the runner. Notify rather than Ignore, which the command inherits.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	reply := func(r commandRunnerReply) error { return json.NewEncoder(out).Encode(r) }
	var launch commandLaunch
	if err := gob.NewDecoder(in).Decode(&launch); err != nil {
		return reply(commandRunnerReply{Error: "read the command: " + err.Error()})
	}
	release, err := appdirs.AcquireFileLock(filepath.Join(launch.Folder, commandRunnerLock))
	if err != nil {
		return reply(commandRunnerReply{Error: err.Error()})
	}
	defer release()
	output := newOutputWriter(launch.Folder)
	defer output.Close()
	cmd := &exec.Cmd{Path: launch.Path, Args: launch.Args, Env: launch.Env, Dir: launch.Dir, Stdout: output, Stderr: output, WaitDelay: shellWaitDelay}
	for i := range launch.Files {
		cmd.ExtraFiles = append(cmd.ExtraFiles, os.NewFile(uintptr(3+i), "sandbox launch input"))
	}
	procgroup.Set(cmd)
	// Saved before the command starts, so a folder with no record proves it never did.
	if err := writeCommandFile(launch.Folder, commandRecordFile, launch.Record); err != nil {
		return reply(commandRunnerReply{Error: "save the command: " + err.Error()})
	}
	if err := cmd.Start(); err != nil {
		_ = os.Remove(filepath.Join(launch.Folder, commandRecordFile))
		return reply(commandRunnerReply{Error: err.Error()})
	}
	for _, f := range cmd.ExtraFiles {
		_ = f.Close()
	}
	launch.Record.Pid = cmd.Process.Pid
	// Told before it is saved, so the daemon can stop the command should saving hang. The daemon may already be gone,
	// which the command is meant to survive.
	_ = reply(commandRunnerReply{Pid: launch.Record.Pid})
	if err := writeCommandFile(launch.Folder, commandRecordFile, launch.Record); err != nil {
		_ = procgroup.Kill(cmd)
		_ = cmd.Wait()
		return reply(commandRunnerReply{Error: "save the command's pid: " + err.Error()})
	}
	// Whoever stops a command settles it and then looks for its pid, so one that looked before the save left this mark.
	if commandSettled(launch.Folder) {
		_ = procgroup.Kill(cmd)
	}
	_ = reply(commandRunnerReply{Saved: true})
	return writeCommandFile(launch.Folder, commandExitFile, commandExit{Code: commandExitCode(cmd.Wait())})
}

func commandExitCode(err error) int {
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return 0
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}
	return -1
}

func writeCommandFile(folder, name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(filepath.Join(folder, name), data, 0o600)
}

func readCommandFile[T any](folder, name string) (T, error) {
	var v T
	data, err := os.ReadFile(filepath.Join(folder, name))
	if err != nil {
		return v, err
	}
	return v, json.Unmarshal(data, &v)
}

// commandRunnerPath is the binary a runner starts from. Linux can start the one this daemon runs even after an update
// replaced it on disk.
func commandRunnerPath() (string, error) {
	if runtime.GOOS == "linux" {
		return "/proc/self/exe", nil
	}
	return host.Current().Executable()
}

// startCommandRunner starts cmd, prepared but not started, under a runner that keeps it in folder. An error that is
// errCommandNotStarted means cmd never ran; exited closes once the runner is gone.
func startCommandRunner(ctx context.Context, folder string, record savedCommand, cmd *exec.Cmd) (exited <-chan struct{}, err error) {
	notStarted := func(err error) (<-chan struct{}, error) {
		return nil, fmt.Errorf("%w: %w", errCommandNotStarted, err)
	}
	if cmd.Err != nil {
		return notStarted(cmd.Err)
	}
	exe, err := commandRunnerPath()
	if err != nil {
		return notStarted(err)
	}
	if err := os.MkdirAll(filepath.Dir(folder), 0o700); err != nil {
		return notStarted(err)
	}
	// Mkdir refuses a folder another command already has.
	if err := os.Mkdir(folder, 0o700); err != nil {
		return notStarted(err)
	}
	runner := exec.CommandContext(context.WithoutCancel(ctx), exe, commandRunnerArgs()...)
	runner.Env = host.Current().Environ()
	runner.Dir = folder
	runner.ExtraFiles = cmd.ExtraFiles
	runner.SysProcAttr = process.DaemonSysProcAttr()
	in, err := runner.StdinPipe()
	if err != nil {
		return notStarted(err)
	}
	out, err := runner.StdoutPipe()
	if err != nil {
		return notStarted(err)
	}
	if err := runner.Start(); err != nil {
		return notStarted(err)
	}
	var pid atomic.Int64
	replies := make(chan commandRunnerReply, 1)
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		var reply commandRunnerReply
		for decoder := json.NewDecoder(out); !reply.Saved && reply.Error == ""; {
			if err := decoder.Decode(&reply); err != nil {
				reply.Error = "the runner gave no answer"
				_ = runner.Process.Kill()
			}
			pid.Store(int64(reply.Pid))
		}
		replies <- reply
		_ = runner.Wait() // Reaped, or the exited runner lingers as a zombie.
	}()
	launch := commandLaunch{Folder: folder, Record: record, Path: cmd.Path, Args: cmd.Args, Env: cmd.Environ(), Dir: cmd.Dir, Files: len(cmd.ExtraFiles)}
	if err = gob.NewEncoder(in).Encode(launch); err == nil {
		err = in.Close()
	}
	if err == nil {
		select {
		case reply := <-replies:
			if reply.Error == "" {
				return gone, nil
			}
			err = errors.New(reply.Error)
		case <-time.After(commandRunnerStartTimeout):
			err = fmt.Errorf("the runner did not answer within %s", commandRunnerStartTimeout)
		}
	}
	_ = runner.Process.Kill()
	select {
	case <-gone:
	case <-time.After(commandRunnerKillWait):
	}
	return nil, abandonStart(folder, int(pid.Load()), err)
}

// abandonStart cleans up in folder after a runner that failed with cause and is gone, having replied with pid if that is
// set. The result is errCommandNotStarted only when folder proves the command never ran.
func abandonStart(folder string, pid int, cause error) error {
	settleCommand(folder)
	record, err := readCommandFile[savedCommand](folder, commandRecordFile)
	if pid == 0 && errors.Is(err, os.ErrNotExist) {
		_ = os.RemoveAll(folder)
		return fmt.Errorf("%w: %w", errCommandNotStarted, cause)
	}
	// The runner gave this pid moments ago, so it is still the command's even though the runner's lock is gone.
	if pid = cmp.Or(pid, record.Pid); pid > 0 {
		_ = procgroup.KillPID(pid)
		return fmt.Errorf("the command was stopped as it started, so it may have partly run: %w", cause)
	}
	return fmt.Errorf("the command may have started and may still be running, so check before running it again: %w", cause)
}

type savedCommandState int

const (
	savedCommandRunning savedCommandState = iota
	savedCommandExited
	// savedCommandLost: its runner died without recording an exit, as when the machine restarted.
	savedCommandLost
)

// savedCommandStatus is how the command kept in folder stands. The lock is read first: the runner records the exit
// before letting go of it.
func savedCommandStatus(folder string) (state savedCommandState, exitCode int, err error) {
	// Probing a lock creates its file, which fails for good in a folder that was deleted.
	if _, err := os.Stat(folder); errors.Is(err, os.ErrNotExist) {
		return savedCommandLost, -1, nil
	}
	held, err := appdirs.ProbeFileLock(filepath.Join(folder, commandRunnerLock))
	if err != nil {
		return 0, 0, err
	}
	if held {
		return savedCommandRunning, 0, nil
	}
	exit, err := readCommandFile[commandExit](folder, commandExitFile)
	if errors.Is(err, os.ErrNotExist) {
		return savedCommandLost, -1, nil
	}
	return savedCommandExited, exit.Code, err
}

// killSavedCommand stops the command kept in folder, whose runner then records the exit. The held lock is what says its
// pid is still the command's, and only on the machine that started it.
func killSavedCommand(folder string) error {
	// Read now, as a command only just starting had no pid when it was listed.
	record, err := readCommandFile[savedCommand](folder, commandRecordFile)
	if err != nil || record.Machine != hostkey.Current() {
		return err
	}
	if state, _, err := savedCommandStatus(folder); err != nil || state != savedCommandRunning {
		return err
	}
	return procgroup.KillPID(record.Pid)
}
