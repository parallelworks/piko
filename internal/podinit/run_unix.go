//go:build unix

package podinit

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func (o Options) stdout() *os.File {
	if o.Stdout != nil {
		return o.Stdout
	}
	return os.Stdout
}

// Run starts argv as the container's daemon and stands in for init: it passes the daemon the signals it receives,
// reaps every process orphaned to it so none is left a zombie, and returns the daemon's exit code once it exits.
// Nothing else may wait on this process's children while it runs, since it collects whichever exits.
func Run(argv []string, opts Options) int {
	if len(argv) == 0 {
		fmt.Fprintln(opts.stderr(), "pw code pod run: nothing to run")
		return 2
	}
	subreap(opts.stderr())
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:noctx // Run passes the daemon its signals and waits on it to exit.
	cmd.Stdout, cmd.Stderr, cmd.Env = opts.stdout(), opts.stderr(), opts.Env
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(opts.stderr(), "pw code pod run: %v\n", err)
		return 127
	}
	exited := make(chan int, 1)
	go reap(cmd.Process.Pid, exited, opts.OnReap)
	for {
		select {
		case sig := <-opts.Signals:
			_ = cmd.Process.Signal(sig)
		case code := <-exited:
			return code
		}
	}
}

// reap collects each child that exits, the daemon and anything orphaned to this process, until the daemon is one.
func reap(daemon int, exited chan<- int, onReap func(int)) {
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			exited <- 1
			return
		}
		if onReap != nil {
			onReap(pid)
		}
		if pid == daemon {
			exited <- exitCode(status)
			return
		}
	}
}

// exitCode is what a shell reports for status: the code, or 128 plus the signal that killed it.
func exitCode(status syscall.WaitStatus) int {
	switch {
	case status.Exited():
		return status.ExitStatus()
	case status.Signaled():
		return 128 + int(status.Signal())
	}
	return 1
}
