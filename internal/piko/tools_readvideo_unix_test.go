//go:build unix

package piko

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/textutil"
	"golang.org/x/sys/unix"
)

func videoFIFO(t *testing.T, path string) {
	t.Helper()
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Release a blocking reader too, so a regression does not leave a goroutine behind.
		if f, err := os.OpenFile(path, os.O_RDWR|unix.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	})
}

func TestReadVideoRejectsFIFO(t *testing.T) {
	ws := t.TempDir()
	videoFIFO(t, filepath.Join(ws, "capture.mp4"))
	tool := &ReadVideoTool{workspace: ws}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		res, err := tool.ExecuteResult(ctx, json.RawMessage(`{"path":"capture.mp4"}`))
		done <- result{text: res.Text, err: err}
	}()
	select {
	case got := <-done:
		if got.err != nil || !strings.Contains(got.text, "is not a file") {
			t.Fatalf("FIFO result = %q, %v", got.text, got.err)
		}
	case <-ctx.Done():
		t.Fatal("opening a FIFO blocked instead of rejecting it")
	}
}

func TestReadVideoRejectsSwappedFIFO(t *testing.T) {
	ws := t.TempDir()
	path := filepath.Join(ws, "capture.mp4")
	if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	videoFIFO(t, path)
	// Linux can hand the FIFO the removed file's inode number, so the identity check alone may pass it.
	read := videoRead{tool: &ReadVideoTool{workspace: ws}, path: path, file: info}
	done := make(chan error, 1)
	go func() {
		f, err := read.open(t.Context())
		if f != nil {
			f.Close()
		}
		done <- err
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case err := <-done:
		if !errors.Is(err, errVideoChanged) {
			t.Fatalf("swapped FIFO error = %v, want %v", err, errVideoChanged)
		}
	case <-ctx.Done():
		t.Fatal("opening a replacement FIFO blocked instead of rejecting it")
	}
}

func TestReadVideoRejectsAFIFOWithTheApprovedIdentity(t *testing.T) {
	ws := t.TempDir()
	path := filepath.Join(ws, "capture.mp4")
	videoFIFO(t, path)
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	read := videoRead{tool: &ReadVideoTool{workspace: ws}, path: path, file: info}
	done := make(chan error, 1)
	go func() {
		f, err := read.open(t.Context())
		if f != nil {
			f.Close()
		}
		done <- err
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case err := <-done:
		if !errors.Is(err, errVideoChanged) {
			t.Fatalf("FIFO error = %v, want %v", err, errVideoChanged)
		}
	case <-ctx.Done():
		t.Fatal("opening a FIFO blocked instead of rejecting it")
	}
}

func TestVideoCommandHelper(t *testing.T) {
	switch os.Getenv("PIKO_TEST_VIDEO_COMMAND") {
	case "stderr":
		_, _ = os.Stderr.Write(bytes.Repeat([]byte("e"), textutil.MaxCommandOutput*2))
		fmt.Print("ok")
	case "stdout":
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("x"), modelimage.MaxBytes+1024))
	default:
		return
	}
	os.Exit(0)
}

func TestVideoCommandBoundsOutput(t *testing.T) {
	for _, mode := range []string{"stderr", "stdout"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("PIKO_TEST_VIDEO_COMMAND", mode)
			ws := t.TempDir()
			path := filepath.Join(ws, "capture.mp4")
			if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			read := videoRead{tool: &ReadVideoTool{workspace: ws}, path: path, file: info}
			out, log, err := read.output(t.Context(), os.Args[0], func(string) []string {
				return []string{"-test.run=^TestVideoCommandHelper$"}
			})
			switch mode {
			case "stderr":
				if err != nil || string(out) != "ok" || len(log) != textutil.MaxCommandOutput {
					t.Fatalf("out = %q, log length = %d, err = %v", out, len(log), err)
				}
			case "stdout":
				if err == nil || !strings.Contains(err.Error(), "exceeds the image size limit") || len(out) != modelimage.MaxBytes+1 {
					t.Fatalf("output length = %d, err = %v", len(out), err)
				}
			}
		})
	}
}
