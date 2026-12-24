package piko

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/procgroup"
	"github.com/stretchr/testify/require"
)

func startSavedCommand(t *testing.T, command string, env ...string) (folder string, record savedCommand) {
	t.Helper()
	folder = filepath.Join(t.TempDir(), "bash-1")
	cmd := exec.CommandContext(t.Context(), "bash", "-c", command)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), env...)
	record, _, err := startCommandRunner(t.Context(), folder, savedCommand{ID: "bash-1", Command: command, Started: time.Now(), Machine: hostKey()}, cmd)
	require.NoError(t, err)
	t.Cleanup(func() { _ = killSavedCommand(folder, record) })
	return folder, record
}

func awaitSavedCommand(t *testing.T, folder string, want savedCommandState) (exitCode int) {
	t.Helper()
	testwait.Within(t, 15*time.Second, "the saved command's state", func() bool {
		state, code, err := savedCommandStatus(folder)
		exitCode = code
		return err == nil && state == want
	})
	return exitCode
}

func TestCommandRunnerSavesOutputAndExitCode(t *testing.T) {
	setTestHome(t)
	folder, record := startSavedCommand(t, `printf 'out %s\n' "$RUNNER_TEST"; echo err >&2; exit 3`, "RUNNER_TEST=caf\xe9")
	require.Equal(t, 3, awaitSavedCommand(t, folder, savedCommandExited))

	content, _ := savedOutput{dir: folder}.tail(100)
	require.Equal(t, "out caf\xe9\nerr\n", content)
	saved, err := readCommandFile[savedCommand](folder, commandRecordFile)
	require.NoError(t, err)
	require.Equal(t, record.Pid, saved.Pid)
	require.Equal(t, "bash-1", saved.ID)
}

func TestKillingASavedCommandStopsWhatItStarted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no process groups, so a kill reaches only the command itself")
	}
	setTestHome(t)
	marker := filepath.Join(t.TempDir(), "survived")
	folder, record := startSavedCommand(t, `(sleep 3; touch "$MARKER") & echo ready; wait`, "MARKER="+marker)
	testwait.Within(t, 15*time.Second, "the command to start its child", func() bool {
		content, _ := savedOutput{dir: folder}.tail(100)
		return content == "ready\n"
	})
	state, _, err := savedCommandStatus(folder)
	require.NoError(t, err)
	require.Equal(t, savedCommandRunning, state)

	require.NoError(t, killSavedCommand(folder, record))
	require.Equal(t, -1, awaitSavedCommand(t, folder, savedCommandExited))
	time.Sleep(4 * time.Second) //nolint:forbidigo // outlasting the child's own sleep is the test
	require.NoFileExists(t, marker)
}

func TestACommandThatCannotStartIsReportedAsNotStarted(t *testing.T) {
	setTestHome(t)
	folder := filepath.Join(t.TempDir(), "bash-1")
	cmd := exec.CommandContext(t.Context(), "bash", "-c", "true")
	cmd.Dir = filepath.Join(t.TempDir(), "missing")
	_, _, err := startCommandRunner(t.Context(), folder, savedCommand{ID: "bash-1"}, cmd)
	require.ErrorIs(t, err, errCommandNotStarted)
	require.NoFileExists(t, filepath.Join(folder, commandRecordFile))
}

func TestAStartThatFailsHalfwayIsNotReportedAsNotStarted(t *testing.T) {
	setTestHome(t)
	folder := t.TempDir()
	command := exec.CommandContext(t.Context(), "sleep", "300")
	procgroup.Set(command)
	require.NoError(t, command.Start())
	require.NoError(t, writeCommandFile(folder, commandRecordFile, savedCommand{ID: "bash-1", Pid: command.Process.Pid, Machine: hostKey()}))

	err := abandonStart(folder, errors.New("the runner gave no answer"))
	require.NotErrorIs(t, err, errCommandNotStarted, "the daemon would run the command a second time")
	require.ErrorContains(t, err, "may have partly run")
	require.Error(t, command.Wait(), "the abandoned command was left running")
	require.FileExists(t, filepath.Join(folder, commandSettledFile))

	empty := filepath.Join(t.TempDir(), "bash-2")
	require.NoError(t, os.Mkdir(empty, 0o700))
	require.ErrorIs(t, abandonStart(empty, errors.New("no runner")), errCommandNotStarted)
	require.NoDirExists(t, empty, "a leftover folder would take the id from a later command")
}

const commandParentTestEnv = "PW_CODE_COMMAND_PARENT_TEST"

// runCommandParent stands in for a daemon: it starts a command under a runner, says so, and waits to be killed.
func runCommandParent(folder string) {
	cmd := exec.CommandContext(context.Background(), "bash", "-c", "echo started; while [ ! -f release ]; do sleep 0.05; done; echo finished; exit 7")
	cmd.Dir = filepath.Dir(folder)
	if _, _, err := startCommandRunner(context.Background(), folder, savedCommand{ID: "bash-1", Machine: hostKey()}, cmd); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	fmt.Println("ready")
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func TestACommandOutlivesTheProcessThatStartedIt(t *testing.T) {
	setTestHome(t)
	folder := filepath.Join(t.TempDir(), "bash-1")
	daemon := exec.CommandContext(t.Context(), os.Args[0])
	daemon.Env = append(os.Environ(), commandParentTestEnv+"="+folder)
	procgroup.Set(daemon)
	_, err := daemon.StdinPipe()
	require.NoError(t, err)
	out, err := daemon.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, daemon.Start())
	line, err := bufio.NewReader(out).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "ready\n", line)
	record, err := readCommandFile[savedCommand](folder, commandRecordFile)
	require.NoError(t, err)
	t.Cleanup(func() { _ = killSavedCommand(folder, record) })

	require.NoError(t, procgroup.Kill(daemon))
	require.Error(t, daemon.Wait())
	state, _, err := savedCommandStatus(folder)
	require.NoError(t, err)
	require.Equal(t, savedCommandRunning, state, "the command died with the process that started it")

	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(folder), "release"), nil, 0o600))
	require.Equal(t, 7, awaitSavedCommand(t, folder, savedCommandExited))
	content, _ := savedOutput{dir: folder}.tail(100)
	require.Equal(t, "started\nfinished\n", content)
}

func TestACommandWhoseRunnerDiedIsLost(t *testing.T) {
	setTestHome(t)
	folder := t.TempDir()
	record := savedCommand{ID: "bash-1", Pid: 1 << 30, Machine: hostKey()}
	require.NoError(t, writeCommandFile(folder, commandRecordFile, record))
	state, _, err := savedCommandStatus(folder)
	require.NoError(t, err)
	require.Equal(t, savedCommandLost, state)
	require.NoError(t, killSavedCommand(folder, record), "a dead runner's pid must not be signalled")
}
