//go:build windows

package conpty

import (
	"errors"
	"io"
	"os"
	"testing"
	"time"
	"unsafe"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestCloseWithoutOutputReader(t *testing.T) {
	pty := startTestPty(t, fullOutputCommand)
	fillOutput(t, pty)
	done := make(chan struct{})
	go func() { pty.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("ConPTY shutdown waited for an output reader")
	}
	_, _ = pty.Wait()
}

// Before Windows 11 24H2, Wait's ClosePseudoConsole blocks on unread output in only some closes, so
// without Close's drain this fails in only some runs.
func TestCloseReleasesAWaitClosingTheConsole(t *testing.T) {
	pty := startTestPty(t, fullOutputCommand)
	fillOutput(t, pty)
	require.NoError(t, pty.Kill())
	waited := make(chan struct{})
	go func() { _, _ = pty.Wait(); close(waited) }()
	testwait.For(t, "Wait to start closing the console", func() bool {
		pty.consoleMu.Lock()
		defer pty.consoleMu.Unlock()
		return pty.console == 0
	})
	closed := make(chan struct{})
	go func() { pty.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close stayed blocked behind Wait closing the console")
	}
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("Wait stayed blocked closing the console after Close")
	}
}

func TestDrainsOutput(t *testing.T) {
	pty := startTestPty(t, "for /L %i in (1,1,4096) do @echo 0123456789abcdef & echo PW-CONPTY-END")
	output := make(chan string, 1)
	go func() { data, _ := io.ReadAll(pty); output <- string(data) }()
	done := make(chan error, 1)
	go func() { _, err := pty.Wait(); done <- err }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("ConPTY wait did not finish while output was draining")
	}
	select {
	case data := <-output:
		require.Contains(t, data, "0123456789abcdef")
		require.Contains(t, data, "PW-CONPTY-END")
	case <-time.After(time.Second):
		t.Fatal("ConPTY output did not reach EOF")
	}
}

func TestResizeAfterExitReportsClosed(t *testing.T) {
	pty := startTestPty(t, "echo ready")
	go func() { _, _ = io.Copy(io.Discard, pty) }()
	_, err := pty.Wait()
	require.NoError(t, err)
	require.ErrorIs(t, pty.Resize(100, 30), os.ErrClosed)
}

func TestDedupEnvKeepsTheLastEntry(t *testing.T) {
	env := dedupEnv([]string{`=C:=C:\work`, "Term=cygwin", "PATH=a", `=D:=D:\`, "TERM=xterm-256color"})
	require.Equal(t, []string{`=C:=C:\work`, "PATH=a", `=D:=D:\`, "TERM=xterm-256color"}, env)
}

func startTestPty(t *testing.T, command string) *Pty {
	t.Helper()
	if windows.NewLazySystemDLL("ntdll.dll").NewProc("wine_get_version").Find() == nil {
		t.Skip("requires native Windows console support")
	}
	// cmd.exe parses /s /c "..." itself rather than through CommandLineToArgvW.
	pty, err := Start(t.Context(), windows.EscapeArg(os.Getenv("ComSpec"))+` /d /s /c "`+command+`"`, os.Environ(), t.TempDir(), 80, 24)
	if errors.Is(err, windows.ERROR_CALL_NOT_IMPLEMENTED) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		t.Skipf("ConPTY is unavailable: %v", err)
	}
	require.NoError(t, err)
	t.Cleanup(pty.Close)
	return pty
}

// fullOutputCommand writes far more than the output pipe holds.
const fullOutputCommand = "for /L %i in (1,1,4096) do @echo 0123456789abcdef"

// fillOutput waits until the console is blocked on pty's full, unread output pipe, the state in which
// ClosePseudoConsole waits for a reader before Windows 11 24H2.
func fillOutput(t *testing.T, pty *Pty) {
	t.Helper()
	output := windows.Handle(pty.output.Fd())
	var capacity uint32
	require.NoError(t, windows.GetNamedPipeInfo(output, nil, nil, &capacity, nil))
	require.NotZero(t, capacity)
	testwait.For(t, "the console to fill the unread output pipe", func() bool {
		return unreadOutput(t, output) >= capacity
	})
}

var peekNamedPipe = windows.NewLazySystemDLL("kernel32.dll").NewProc("PeekNamedPipe")

// unreadOutput counts the bytes waiting in pipe, including a write still blocked for room.
func unreadOutput(t *testing.T, pipe windows.Handle) uint32 {
	t.Helper()
	var available uint32
	ok, _, err := peekNamedPipe.Call(uintptr(pipe), 0, 0, 0, uintptr(unsafe.Pointer(&available)), 0)
	require.NotZero(t, ok, "PeekNamedPipe: %v", err)
	return available
}
