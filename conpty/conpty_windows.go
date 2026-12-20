//go:build windows

package conpty

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"github.com/rs/zerolog"
	"golang.org/x/sys/windows"
)

var createPseudoConsole = windows.NewLazySystemDLL("kernel32.dll").NewProc("CreatePseudoConsole")

// ExitError reports a process that exited with a nonzero code.
type ExitError uint32

func (e ExitError) Error() string { return fmt.Sprintf("exit status %d", uint32(e)) }

// Pty runs one process attached to a Windows pseudo console.
type Pty struct {
	ctx context.Context
	// ClosePseudoConsole frees the console, so closing zeroes it under consoleMu first;
	// consoleClosed closes once ClosePseudoConsole has returned.
	consoleMu     sync.Mutex
	console       windows.Handle
	consoleClosed chan struct{}
	// output carries everything the process writes (ConPTY merges stdout and
	// stderr, like a real terminal); input feeds the process's console input.
	output *os.File
	input  *os.File

	process windows.Handle
	thread  windows.Handle

	mu     sync.Mutex
	closed bool
	reaped bool
}

// Supported reports whether this Windows release has pseudo consoles.
func Supported() bool { return createPseudoConsole.Find() == nil }

// Start runs commandLine, already quoted for its program, attached to a new pseudo console.
func Start(ctx context.Context, commandLine string, env []string, dir string, cols, rows uint32) (*Pty, error) {
	return StartAs(ctx, 0, commandLine, env, dir, cols, rows)
}

// StartAs is Start with the process running as token's user; a zero token runs it as this process's user.
func StartAs(ctx context.Context, token windows.Token, commandLine string, env []string, dir string, cols, rows uint32) (*Pty, error) {
	if err := createPseudoConsole.Find(); err != nil {
		return nil, fmt.Errorf("pseudo consoles require Windows 10 1809 or Windows Server 2019 or later: %w", err)
	}
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}

	var inputRead, inputWrite, outputRead, outputWrite windows.Handle
	if err := windows.CreatePipe(&inputRead, &inputWrite, nil, 0); err != nil {
		return nil, fmt.Errorf("creating input pipe: %w", err)
	}
	if err := windows.CreatePipe(&outputRead, &outputWrite, nil, 0); err != nil {
		_ = windows.CloseHandle(inputRead)
		_ = windows.CloseHandle(inputWrite)
		return nil, fmt.Errorf("creating output pipe: %w", err)
	}

	size := windows.Coord{X: int16(cols), Y: int16(rows)}
	var console windows.Handle
	if err := windows.CreatePseudoConsole(size, inputRead, outputWrite, 0, &console); err != nil {
		_ = windows.CloseHandle(inputRead)
		_ = windows.CloseHandle(inputWrite)
		_ = windows.CloseHandle(outputRead)
		_ = windows.CloseHandle(outputWrite)
		return nil, fmt.Errorf("creating pseudo console: %w", err)
	}
	// The console holds its own duplicates of these two ends.
	_ = windows.CloseHandle(inputRead)
	_ = windows.CloseHandle(outputWrite)

	pty := &Pty{
		ctx:           ctx,
		console:       console,
		consoleClosed: make(chan struct{}),
		output:        os.NewFile(uintptr(outputRead), "|conpty-out"),
		input:         os.NewFile(uintptr(inputWrite), "|conpty-in"),
	}

	if err := pty.spawn(token, commandLine, env, dir); err != nil {
		pty.Close()
		return nil, err
	}
	return pty, nil
}

func (p *Pty) spawn(token windows.Token, commandLine string, env []string, dir string) error {
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return fmt.Errorf("creating attribute list: %w", err)
	}
	defer attrs.Delete()
	// The Win32 contract for this attribute passes the HPCON itself where other
	// attributes pass a pointer to their value, so the handle's bits go in as the pointer.
	if err := attrs.Update(
		windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE,
		*(*unsafe.Pointer)(unsafe.Pointer(&p.console)),
		unsafe.Sizeof(p.console),
	); err != nil {
		return fmt.Errorf("attaching pseudo console: %w", err)
	}

	cmdline, err := windows.UTF16PtrFromString(commandLine)
	if err != nil {
		return err
	}
	var dirPtr *uint16
	if dir != "" {
		if dirPtr, err = windows.UTF16PtrFromString(dir); err != nil {
			return err
		}
	}
	envBlock, err := environmentBlock(env)
	if err != nil {
		return err
	}

	si := &windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(*si))
	// Null standard handles attach to ConPTY instead of inheriting the agent's redirected I/O.
	si.Flags = windows.STARTF_USESTDHANDLES
	var pi windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT)
	if token != 0 {
		err = windows.CreateProcessAsUser(token, nil, cmdline, nil, nil, false, flags, envBlock, dirPtr, &si.StartupInfo, &pi)
	} else {
		err = windows.CreateProcess(nil, cmdline, nil, nil, false, flags, envBlock, dirPtr, &si.StartupInfo, &pi)
	}
	if err != nil {
		// Only the program: the rest of the command line can hold a user's secrets.
		program := "the console process"
		if args, splitErr := windows.DecomposeCommandLine(commandLine); splitErr == nil && len(args) > 0 {
			program = args[0]
		}
		return fmt.Errorf("starting %q: %w", program, err)
	}
	p.process = pi.Process
	p.thread = pi.Thread
	return nil
}

func environmentBlock(env []string) (*uint16, error) {
	if len(env) == 0 {
		return nil, nil
	}
	var block []uint16
	for _, kv := range dedupEnv(env) {
		entry, err := windows.UTF16FromString(kv)
		if err != nil {
			return nil, fmt.Errorf("environment entry %q: %w", kv, err)
		}
		block = append(block, entry...)
	}
	// Each entry keeps its terminating NUL; the block itself ends with a second one.
	block = append(block, 0)
	return &block[0], nil
}

// dedupEnv keeps each name's last entry, as os/exec does; Windows itself would
// read the first. Names are case-insensitive, and drive entries such as
// "=C:=C:\" start with "=".
func dedupEnv(env []string) []string {
	seen := make(map[string]bool, len(env))
	kept := make([]string, 0, len(env))
	for _, kv := range slices.Backward(env) {
		if kv == "" {
			continue
		}
		name := strings.ToUpper(kv[:strings.IndexByte(kv[1:], '=')+1])
		if seen[name] {
			continue
		}
		seen[name] = true
		kept = append(kept, kv)
	}
	slices.Reverse(kept)
	return kept
}

func (p *Pty) Read(b []byte) (int, error)  { return p.output.Read(b) }
func (p *Pty) Write(b []byte) (int, error) { return p.input.Write(b) }

func (p *Pty) Resize(cols, rows uint32) error {
	if cols == 0 || rows == 0 {
		return nil
	}
	p.consoleMu.Lock()
	defer p.consoleMu.Unlock()
	if p.console == 0 {
		return os.ErrClosed
	}
	return windows.ResizePseudoConsole(p.console, windows.Coord{X: int16(cols), Y: int16(rows)})
}

// Wait blocks until the process exits and returns its exit code. It owns the
// process and thread handles: closing them anywhere else would leave this
// waiting on a handle Windows is free to reassign.
func (p *Pty) Wait() (uint32, error) {
	defer p.reap()

	if _, err := windows.WaitForSingleObject(p.process, windows.INFINITE); err != nil {
		return 255, err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p.process, &code); err != nil {
		return 255, err
	}
	p.closeConsole()
	return code, nil
}

func (p *Pty) reap() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reaped {
		return
	}
	p.reaped = true
	if p.thread != 0 {
		_ = windows.CloseHandle(p.thread)
	}
	if p.process != 0 {
		_ = windows.CloseHandle(p.process)
	}
}

func (p *Pty) Kill() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.killLocked()
}

func (p *Pty) killLocked() error {
	if p.reaped || p.process == 0 {
		return nil
	}
	return windows.TerminateProcess(p.process, 1)
}

// closeConsole closes the console once, returning only after ClosePseudoConsole has, whichever caller ran it.
func (p *Pty) closeConsole() {
	p.consoleMu.Lock()
	console := p.console
	p.console = 0
	p.consoleMu.Unlock()
	if console == 0 {
		<-p.consoleClosed
		return
	}
	// Outside the lock: older Windows releases block here until the output drains.
	windows.ClosePseudoConsole(console)
	close(p.consoleClosed)
}

// Close ends the process and closes the console, returning once the console has closed, even when
// Wait is the one closing it.
func (p *Pty) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	err := p.killLocked()
	p.mu.Unlock()
	if err != nil {
		zerolog.Ctx(p.ctx).Debug().Err(err).Msg("conpty.Close: terminating console process failed")
	}
	p.input.Close()
	// Before Windows 11 24H2, ClosePseudoConsole waits for its last output to be read, and closing the
	// reading end doesn't reliably release it, so Close reads and discards the output until the console
	// has closed. That also releases a Wait already blocked closing it.
	drained := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, p.output)
		close(drained)
	}()
	p.closeConsole()
	p.output.Close()
	<-drained
}
