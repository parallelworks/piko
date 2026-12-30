package piko

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/permissions"
)

type readApprovalResult struct {
	text string
	err  error
}

func runReadApproval(tool *ReadFileTool, ctx context.Context, path string, results chan<- readApprovalResult) {
	res, err := tool.ExecuteResult(ctx, json.RawMessage(`{"path":`+quote(path)+`}`))
	results <- readApprovalResult{text: res.Text, err: err}
}

func TestReadApprovalCoalescesDirectoryAcrossTools(t *testing.T) {
	workspace := t.TempDir()
	dir := t.TempDir()
	firstPath := filepath.Join(dir, "first.txt")
	secondPath := filepath.Join(dir, "second.txt")
	for _, path := range []string{firstPath, secondPath} {
		if err := os.WriteFile(path, []byte("shared approval\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	approved := newApprovedDirectories(nil)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var prompts atomic.Int32
	confirm := func(_ context.Context, _, command, reason string) approval.Answer {
		prompts.Add(1)
		started <- struct{}{}
		<-release
		approved.add(grantRoot(strings.TrimPrefix(command, "ReadFile ")))
		return approval.Answer{Allowed: true}
	}
	newTool := func() *ReadFileTool {
		return &ReadFileTool{
			workspace: workspace,
			access:    &workspaceAccess{engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil), confirm: confirm, read: approved},
		}
	}
	results := make(chan readApprovalResult, 2)
	go runReadApproval(newTool(), t.Context(), firstPath, results)
	<-started
	go runReadApproval(newTool(), t.Context(), secondPath, results)
	select {
	case <-started:
		t.Fatal("concurrent sibling read opened a duplicate prompt")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)

	for range 2 {
		select {
		case got := <-results:
			if got.err != nil || !strings.Contains(got.text, "shared approval") {
				t.Fatalf("coalesced read failed: text=%q err=%v", got.text, got.err)
			}
		case <-time.After(time.Second):
			t.Fatal("coalesced read did not finish")
		}
	}
	if prompts.Load() != 1 {
		t.Fatalf("coalesced reads opened %d prompts, want 1", prompts.Load())
	}
}

func TestReadApprovalDenialWakesWaiters(t *testing.T) {
	workspace := t.TempDir()
	dir := t.TempDir()
	firstPath := filepath.Join(dir, "first.txt")
	secondPath := filepath.Join(dir, "second.txt")
	for _, path := range []string{firstPath, secondPath} {
		if err := os.WriteFile(path, []byte("denied\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	approved := newApprovedDirectories(nil)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var prompts atomic.Int32
	confirm := func(context.Context, string, string, string) approval.Answer {
		prompts.Add(1)
		started <- struct{}{}
		<-release
		return approval.Answer{DenyMessage: "denied"}
	}
	newTool := func() *ReadFileTool {
		return &ReadFileTool{
			workspace: workspace,
			access:    &workspaceAccess{engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil), confirm: confirm, read: approved},
		}
	}
	results := make(chan readApprovalResult, 2)
	go runReadApproval(newTool(), t.Context(), firstPath, results)
	<-started
	go runReadApproval(newTool(), t.Context(), secondPath, results)
	select {
	case <-started:
		t.Fatal("denied concurrent read opened a duplicate prompt")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)

	select {
	case got := <-results:
		declined(t, got.err)
	case <-time.After(time.Second):
		t.Fatal("first denied read did not finish")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("waiting sibling did not prompt after the first denial")
	}
	select {
	case got := <-results:
		declined(t, got.err)
	case <-time.After(time.Second):
		t.Fatal("second denied read did not finish")
	}
	if prompts.Load() != 2 {
		t.Fatalf("denied reads opened %d prompts, want 2 sequential prompts", prompts.Load())
	}
}

func TestReadApprovalCancellationWakesWaiters(t *testing.T) {
	workspace := t.TempDir()
	dir := t.TempDir()
	firstPath := filepath.Join(dir, "first.txt")
	secondPath := filepath.Join(dir, "second.txt")
	for _, path := range []string{firstPath, secondPath} {
		if err := os.WriteFile(path, []byte("cancelled\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	approved := newApprovedDirectories(nil)
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{}, 1)
	confirm := func(context.Context, string, string, string) approval.Answer {
		started <- struct{}{}
		<-ctx.Done()
		return approval.Answer{}
	}
	newTool := func() *ReadFileTool {
		return &ReadFileTool{
			workspace: workspace,
			access:    &workspaceAccess{engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil), confirm: confirm, read: approved},
		}
	}
	results := make(chan readApprovalResult, 2)
	go runReadApproval(newTool(), ctx, firstPath, results)
	<-started
	go runReadApproval(newTool(), ctx, secondPath, results)
	select {
	case <-started:
		t.Fatal("cancelled concurrent read opened a duplicate prompt")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()

	for range 2 {
		select {
		case got := <-results:
			// The prompting read is declined; a waiter reports that its turn ended, which the registry words.
			if _, ok := errors.AsType[*approval.Rejection](got.err); !ok && !errors.Is(got.err, errTurnEnded) {
				t.Fatalf("cancelled read result = %q, %v", got.text, got.err)
			}
		case <-time.After(time.Second):
			t.Fatal("cancelled directory approval left a waiter blocked")
		}
	}
}
