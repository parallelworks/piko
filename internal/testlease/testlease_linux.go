// Package testlease holds leases on files, as a file server does for a client. Only tests import it.
package testlease

import (
	"os"
	"os/signal"
	"testing"

	"golang.org/x/sys/unix"
)

// Hold takes a write lease on path. Another open of the file waits until the lease is given up: asked hears that one does, and giveUp lets it go on.
func Hold(t *testing.T, path string) (asked <-chan os.Signal, giveUp func()) {
	t.Helper()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, unix.SIGIO)
	t.Cleanup(func() { signal.Stop(signals) })
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	set := func(lease int) {
		if _, err := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, lease); err != nil {
			t.Error("set lease:", err)
		}
	}
	set(unix.F_WRLCK)
	return signals, func() { set(unix.F_UNLCK) }
}

// HoldUntilAsked takes a write lease on path and gives it up once another open asks for the file, as a working file server does.
func HoldUntilAsked(t *testing.T, path string) {
	t.Helper()
	asked, giveUp := Hold(t, path)
	done := make(chan struct{})
	ended := make(chan struct{})
	t.Cleanup(func() { close(done); <-ended })
	go func() {
		defer close(ended)
		select {
		case <-asked:
			giveUp()
		case <-done:
			t.Error("nothing opened", path)
		}
	}()
}
