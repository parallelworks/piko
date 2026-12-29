//go:build !windows

package serverapi

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The line is looked up before an edit runs and whenever its session is read, so a pipe must not hold either up.
func TestDiffStartLineOnAPipe(t *testing.T) {
	ws := t.TempDir()
	pipe := filepath.Join(ws, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	line := make(chan int, 1)
	go func() { line <- DiffStartLine(ws, "EditFile", `{"path":"pipe","old_string":"a","new_string":"b"}`) }()
	select {
	case got := <-line:
		if got != 0 {
			t.Errorf("line = %d, want none", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("still waiting for something to write to the pipe")
		if f, err := os.OpenFile(pipe, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		select {
		case <-line:
		case <-time.After(5 * time.Second):
			t.Error("still waiting after something wrote to the pipe")
		}
	}
}
