//go:build !windows

package piko

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testhome"
)

// A pipe in the tree is passed over: opening it would block the search until something wrote to it.
func TestGrepFallbackPassesOverAPipe(t *testing.T) {
	ws := t.TempDir()
	testhome.WriteFile(t, filepath.Join(ws, "a.txt"), "needle\n")
	if err := syscall.Mkfifo(filepath.Join(ws, "b.pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	out, err := (&GrepTool{workspace: ws}).executeFallback(ctx, grepArgs{Pattern: "needle"}, ws, "files_with_matches", 250, 0, nil)
	if err != nil || out != "Found 1 file\na.txt" || ctx.Err() != nil {
		t.Fatalf("search past a pipe = %q, %v (deadline: %v)", out, err, ctx.Err())
	}
}
