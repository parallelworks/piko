package piko

import (
	"bufio"
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/hostkey"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/procgroup"
	"github.com/stretchr/testify/require"
)

func startSavedCommand(t *testing.T, folder, command string, env ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", "-c", command)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), env...)
	_, err := startCommandRunner(t.Context(), folder, savedCommand{ID: "bash-1", Command: command, Started: time.Now(), Machine: hostkey.Current()}, cmd)
	require.NoError(t, err)
	t.Cleanup(func() { _ = killSavedCommand(folder) })
}

// launchRunner starts a runner by hand, as startCommandRunner does, with its replies going to out.
func launchRunner(t *testing.T, folder, command string, out *os.File) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	require.NoError(t, err)
	var launch bytes.Buffer
	require.NoError(t, gob.NewEncoder(&launch).Encode(commandLaunch{
		Folder: folder, Record: savedCommand{ID: "bash-1", Machine: hostkey.Current()}, Path: bash, Args: []string{"bash", "-c", command}, Env: os.Environ(), Dir: t.TempDir(),
	}))
	runner := exec.CommandContext(t.Context(), os.Args[0], commandRunnerArgs()...)
	runner.Stdin, runner.Stdout = &launch, out
	require.NoError(t, runner.Start())
	t.Cleanup(func() {
		_ = killSavedCommand(folder)
		_ = runner.Wait()
	})
}

func TestARunnerOutlivesADaemonThatDiedBeforeItsReply(t *testing.T) {
	setTestHome(t)
	folder := t.TempDir()
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	launchRunner(t, folder, "sleep 0.2; echo ran; exit 5", writer)
	require.NoError(t, writer.Close())
	testwait.Within(t, 15*time.Second, "the runner to record the command's exit", func() bool {
		exit, err := readCommandFile[commandExit](folder, commandExitFile)
		return err == nil && exit.Code == 5
	})
}

func TestACommandStoppedBeforeItsPidWasSavedDoesNotRunOn(t *testing.T) {
	setTestHome(t)
	folder := t.TempDir()
	settleCommand(folder)
	discard, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	require.NoError(t, err)
	defer discard.Close()
	launchRunner(t, folder, "sleep 300", discard)
	testwait.Within(t, 15*time.Second, "the runner to stop the command", func() bool {
		exit, err := readCommandFile[commandExit](folder, commandExitFile)
		return err == nil && exit.Code != 0
	})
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
	folder := filepath.Join(t.TempDir(), "bash-1")
	startSavedCommand(t, folder, `printf 'out %s\n' "$RUNNER_TEST"; echo err >&2; exit 3`, "RUNNER_TEST=caf\xe9")
	require.Equal(t, 3, awaitSavedCommand(t, folder, savedCommandExited))

	content, _ := savedOutput{dir: folder}.tail(100)
	require.Equal(t, "out caf\xe9\nerr\n", content)
	saved, err := readCommandFile[savedCommand](folder, commandRecordFile)
	require.NoError(t, err)
	require.Positive(t, saved.Pid)
	require.Equal(t, "bash-1", saved.ID)
}

func TestKillingASavedCommandStopsWhatItStarted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no process groups, so a kill reaches only the command itself")
	}
	setTestHome(t)
	marker := filepath.Join(t.TempDir(), "survived")
	folder := filepath.Join(t.TempDir(), "bash-1")
	startSavedCommand(t, folder, `(sleep 3; touch "$MARKER") & echo ready; wait`, "MARKER="+marker)
	testwait.Within(t, 15*time.Second, "the command to start its child", func() bool {
		content, _ := savedOutput{dir: folder}.tail(100)
		return content == "ready\n"
	})
	state, _, err := savedCommandStatus(folder)
	require.NoError(t, err)
	require.Equal(t, savedCommandRunning, state)

	require.NoError(t, killSavedCommand(folder))
	require.Equal(t, -1, awaitSavedCommand(t, folder, savedCommandExited))
	time.Sleep(4 * time.Second) //nolint:forbidigo // outlasting the child's own sleep is the test
	require.NoFileExists(t, marker)
}

func TestACommandThatCannotStartIsReportedAsNotStarted(t *testing.T) {
	setTestHome(t)
	folder := filepath.Join(t.TempDir(), "bash-1")
	cmd := exec.CommandContext(t.Context(), "bash", "-c", "true")
	cmd.Dir = filepath.Join(t.TempDir(), "missing")
	_, err := startCommandRunner(t.Context(), folder, savedCommand{ID: "bash-1"}, cmd)
	require.ErrorIs(t, err, errCommandNotStarted)
	require.NoFileExists(t, filepath.Join(folder, commandRecordFile))
}

func TestAStartThatFailsHalfwayIsNotReportedAsNotStarted(t *testing.T) {
	setTestHome(t)
	for name, tc := range map[string]struct{ saved, replied bool }{
		"with its pid saved":            {saved: true},
		"with its pid only replied":     {replied: true},
		"with its pid nowhere to found": {},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			command := exec.CommandContext(t.Context(), "sleep", "300")
			procgroup.Set(command)
			require.NoError(t, command.Start())
			record, replied := savedCommand{ID: "bash-1", Machine: hostkey.Current()}, 0
			if tc.saved {
				record.Pid = command.Process.Pid
			}
			if tc.replied {
				replied = command.Process.Pid
			}
			require.NoError(t, writeCommandFile(folder, commandRecordFile, record))

			err := abandonStart(folder, replied, errors.New("the runner gave no answer"))
			require.NotErrorIs(t, err, errCommandNotStarted, "the daemon would run the command a second time")
			require.True(t, commandSettled(folder))
			if !tc.saved && !tc.replied {
				require.ErrorContains(t, err, "may still be running")
				require.NoError(t, procgroup.Kill(command))
			} else {
				require.ErrorContains(t, err, "may have partly run")
			}
			require.Error(t, command.Wait(), "the abandoned command was left running")
		})
	}

	empty := filepath.Join(t.TempDir(), "bash-2")
	require.NoError(t, os.Mkdir(empty, 0o700))
	require.ErrorIs(t, abandonStart(empty, 0, errors.New("no runner")), errCommandNotStarted)
	require.NoDirExists(t, empty, "a leftover folder would take the id from a later command")
}

const commandParentTestEnv = "PW_CODE_COMMAND_PARENT_TEST"

// runCommandParent stands in for a daemon: it starts a command under a runner, says so, and waits to be killed.
func runCommandParent(folder string) {
	cmd := exec.CommandContext(context.Background(), "bash", "-c", "echo started; while [ ! -f release ]; do sleep 0.05; done; echo finished; exit 7")
	cmd.Dir = filepath.Dir(folder)
	if _, err := startCommandRunner(context.Background(), folder, savedCommand{ID: "bash-1", Machine: hostkey.Current()}, cmd); err != nil {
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
	t.Cleanup(func() { _ = killSavedCommand(folder) })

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
	record := savedCommand{ID: "bash-1", Pid: 1 << 30, Machine: hostkey.Current()}
	require.NoError(t, writeCommandFile(folder, commandRecordFile, record))
	state, _, err := savedCommandStatus(folder)
	require.NoError(t, err)
	require.Equal(t, savedCommandLost, state)
	require.NoError(t, killSavedCommand(folder), "a dead runner's pid must not be signalled")
}
