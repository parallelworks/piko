package code

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeGrepFixture(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	for _, name := range []string{"a.ts", "b.tsx", "c.go"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte("needle\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

// The tool's own glob parameter documents "*.{ts,tsx}" as valid syntax, so the
// no-ripgrep fallback has to honor brace groups too.
func TestGrepFallbackGlobBraceGroup(t *testing.T) {
	ws := writeGrepFixture(t)
	tool := &GrepTool{workspace: ws}

	out, err := tool.executeFallback(t.Context(), grepArgs{Pattern: "needle", Glob: "*.{ts,tsx}"}, ws, "files_with_matches", 250, 0)
	if err != nil {
		t.Fatalf("executeFallback: %v", err)
	}
	if !strings.Contains(out, "a.ts") || !strings.Contains(out, "b.tsx") {
		t.Fatalf("output missing brace-group matches: %q", out)
	}
	if strings.Contains(out, "c.go") {
		t.Fatalf("output has unexpected match: %q", out)
	}
}

func TestGrepFallbackStopsOnCanceledContext(t *testing.T) {
	ws := writeGrepFixture(t)
	tool := &GrepTool{workspace: ws}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := tool.executeFallback(ctx, grepArgs{Pattern: "needle"}, ws, "files_with_matches", 250, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("executeFallback error = %v, want context.Canceled", err)
	}
}
