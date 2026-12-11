//go:build unix

package podinit

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
)

func TestRunExitsAsTheDaemonDid(t *testing.T) {
	if got := Run([]string{"/bin/sh", "-c", "exit 3"}, Options{}); got != 3 {
		t.Fatalf("exit code %d, want 3", got)
	}
	if got := Run([]string{"/bin/sh", "-c", "kill -KILL $$"}, Options{}); got != 128+int(syscall.SIGKILL) {
		t.Fatalf("exit code %d, want the shell's for a SIGKILL", got)
	}
}

func TestRunStartsTheDaemonWithTheEnvironmentGiven(t *testing.T) {
	if got := Run([]string{"/bin/sh", "-c", `test "$PATH" = /opt/pw`}, Options{Env: []string{"PATH=/opt/pw"}}); got != 0 {
		t.Fatalf("exit code %d: the daemon didn't get the PATH given", got)
	}
}

func TestRunReportsADaemonThatWontStart(t *testing.T) {
	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	if got := Run([]string{filepath.Join(t.TempDir(), "missing")}, Options{Stderr: stderr}); got != 127 {
		t.Fatalf("exit code %d, want 127", got)
	}
	if got := Run(nil, Options{Stderr: stderr}); got != 2 {
		t.Fatalf("exit code %d with nothing to run, want 2", got)
	}
}

func TestRunPassesSignalsToTheDaemon(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	signals := make(chan os.Signal, 1)
	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"/bin/sh", "-c", `trap 'exit 7' TERM; : > "$1"; while :; do sleep 0.05; done`, "sh", ready}, Options{Signals: signals})
	}()
	testwait.Within(t, 10*time.Second, "the daemon to trap SIGTERM", func() bool {
		_, err := os.Stat(ready)
		return err == nil
	})
	signals <- syscall.SIGTERM
	select {
	case got := <-done:
		if got != 7 {
			t.Fatalf("exit code %d, want the daemon's 7", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon never got SIGTERM")
	}
}
