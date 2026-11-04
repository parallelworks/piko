package code

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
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

// A named file past the 1MB walk cap is still searched, and count mode reports
// a file's total even when it has more matches than head_limit.
func TestGrepFallbackCountsLargeNamedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "paste-1.txt")
	if err := os.WriteFile(path, []byte(strings.Repeat("needle in a haystack\n", 60000)), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := &GrepTool{workspace: t.TempDir()}

	out, err := tool.executeFallback(t.Context(), grepArgs{Pattern: "needle"}, path, "count", 250, 0, nil)
	if err != nil {
		t.Fatalf("executeFallback: %v", err)
	}
	if out != "paste-1.txt:60000\n" {
		t.Fatalf("count = %q, want paste-1.txt:60000", out)
	}
}

// The tool's own glob parameter documents "*.{ts,tsx}" as valid syntax, so the
// no-ripgrep fallback has to honor brace groups too.
func TestGrepFallbackGlobBraceGroup(t *testing.T) {
	ws := writeGrepFixture(t)
	tool := &GrepTool{workspace: ws}

	out, err := tool.executeFallback(t.Context(), grepArgs{Pattern: "needle", Glob: "*.{ts,tsx}"}, ws, "files_with_matches", 250, 0, nil)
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

	if _, err := tool.executeFallback(ctx, grepArgs{Pattern: "needle"}, ws, "files_with_matches", 250, 0, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("executeFallback error = %v, want context.Canceled", err)
	}
}

func TestGrepOutsideWorkspaceUsesWorkspaceAccess(t *testing.T) {
	ws := t.TempDir()
	outside := canonicalizePath(t.TempDir())
	file := filepath.Join(outside, "a.txt")
	if err := os.WriteFile(file, []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirArgs, _ := json.Marshal(grepArgs{Pattern: "needle", Path: outside})
	fileArgs, _ := json.Marshal(grepArgs{Pattern: "needle", Path: file})

	t.Run("fails closed naming the directory", func(t *testing.T) {
		out, err := (&GrepTool{workspace: ws, access: testAccess(nil, nil)}).Execute(t.Context(), dirArgs)
		if err != nil || !strings.Contains(out, "cannot prompt") || !strings.Contains(out, "--add-dir "+outside+" ") {
			t.Fatalf("fail-closed grep = %q, %v", out, err)
		}
	})
	t.Run("--add-dir searches silently", func(t *testing.T) {
		noPrompt := func(_ context.Context, _, command, _ string) ConfirmResult {
			t.Errorf("unexpected prompt: %s", command)
			return ConfirmResult{}
		}
		out, err := (&GrepTool{workspace: ws, access: testAccess(nil, noPrompt, outside)}).Execute(t.Context(), dirArgs)
		if err != nil || !strings.Contains(out, "a.txt") {
			t.Fatalf("grep in an --add-dir directory = %q, %v", out, err)
		}
	})
	t.Run("a directory target prompts with a trailing separator and a file with its path", func(t *testing.T) {
		var got []string
		tool := &GrepTool{workspace: ws, access: testAccess(nil, func(_ context.Context, _, command, _ string) ConfirmResult {
			got = append(got, command)
			return ConfirmResult{DenyMessage: "no"}
		})}
		for _, raw := range []json.RawMessage{dirArgs, fileArgs} {
			_, err := tool.Execute(t.Context(), raw)
			declined(t, err)
		}
		want := []string{"GrepSearch " + outside + string(filepath.Separator), "GrepSearch " + file}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("confirms = %q, want %q", got, want)
		}
	})
}

func TestGrepFallbackPathsRelativeToSearchPath(t *testing.T) {
	tool := &GrepTool{workspace: t.TempDir()}
	outside := t.TempDir()
	file := filepath.Join(outside, "sub", "a.txt")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := tool.executeFallback(t.Context(), grepArgs{Pattern: "needle"}, outside, "files_with_matches", 250, 0, nil)
	if err != nil || strings.TrimSpace(out) != filepath.Join("sub", "a.txt") {
		t.Fatalf("directory search output = %q, %v", out, err)
	}
	out, err = tool.executeFallback(t.Context(), grepArgs{Pattern: "needle"}, file, "content", 250, 0, nil)
	if err != nil || !strings.HasPrefix(out, "a.txt:1:") {
		t.Fatalf("file search output = %q, %v", out, err)
	}
}

func TestGrepSearchesForAPatternThatStartsWithADash(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep is not installed")
	}
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "flags.txt"), []byte("--files\n--pre=pwd\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{"--files", "--pre=pwd"} {
		raw, _ := json.Marshal(grepArgs{Pattern: pattern, OutputMode: "content"})
		out, err := (&GrepTool{workspace: ws}).Execute(t.Context(), raw)
		if err != nil || !strings.Contains(out, "flags.txt:") || !strings.Contains(out, ":"+pattern) {
			t.Errorf("GrepSearch %q = %q, %v", pattern, out, err)
		}
	}
}
