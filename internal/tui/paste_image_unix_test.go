//go:build !windows

package tui

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Opening a pipe would hold up typing until something wrote to it.
func TestPipeIsNotReadAsAnImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shot.png")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		_, _, err := readImageFile(path)
		read <- err
	}()
	select {
	case err := <-read:
		if err == nil {
			t.Fatal("a pipe was read as an image")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading the image is still waiting for the pipe")
	}
}
