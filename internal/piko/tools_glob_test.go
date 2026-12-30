package piko

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
)

func globOutput(t *testing.T, ws string, args globArgs) string {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := (&GlobTool{workspace: ws}).Execute(t.Context(), raw)
	if err != nil {
		t.Fatalf("Execute(%+v): %v", args, err)
	}
	return out
}

func writeFiles(t *testing.T, ws string, rel ...string) {
	t.Helper()
	for _, r := range rel {
		full := filepath.Join(ws, filepath.FromSlash(r))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Common glob patterns, including those the tool's description gives, match as
// a model expects.
func TestGlobToolMatchesDocumentedPatterns(t *testing.T) {
	ws := t.TempDir()
	writeFiles(t, ws, "main.js", "a/b/deep.js", "src/a.ts", "src/x/y/z/deep.ts", "other/src/nope.ts",
		"pkg.json", "conf.yaml", "sub/nested.yaml", "notes.md", "docs/guide.txt", "main.go",
		"src/x/test/y/w/case.go")

	tests := []struct {
		pattern string
		want    []string
		absent  []string
	}{
		{"**/*.js", []string{"main.js", "a/b/deep.js"}, nil},
		{"src/**/*.ts", []string{"src/a.ts", "src/x/y/z/deep.ts"}, []string{"other/src/nope.ts"}},
		{"*.{json,yaml}", []string{"pkg.json", "conf.yaml"}, []string{"sub/nested.yaml"}},
		{"**/*.{md,txt,pdf,doc,docx}", []string{"notes.md", "docs/guide.txt"}, []string{"main.go"}},
		// Every "**" is a real globstar, not just the first one.
		{"src/**/test/**/*.go", []string{"src/x/test/y/w/case.go"}, []string{"main.go"}},
		{"*.go", []string{"main.go"}, []string{"src/x/test/y/w/case.go"}},
	}

	for _, tt := range tests {
		out := globOutput(t, ws, globArgs{Pattern: tt.pattern})
		for _, want := range tt.want {
			if !strings.Contains(out, want) {
				t.Errorf("pattern %q missing %q; got:\n%s", tt.pattern, want, out)
			}
		}
		for _, absent := range tt.absent {
			if strings.Contains(out, absent) {
				t.Errorf("pattern %q unexpectedly matched %q; got:\n%s", tt.pattern, absent, out)
			}
		}
	}
}

func TestGlobToolSortsByModTimeDescending(t *testing.T) {
	ws := t.TempDir()
	writeFiles(t, ws, "old.go", "middle.go", "newest.go")

	base := time.Now().Add(-time.Hour)
	for i, name := range []string{"old.go", "middle.go", "newest.go"} {
		stamp := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(filepath.Join(ws, name), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}

	out := globOutput(t, ws, globArgs{Pattern: "**/*.go"})
	got := strings.Fields(out)
	want := []string{"newest.go", "middle.go", "old.go"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestGlobToolTruncatesToMostRecent(t *testing.T) {
	ws := t.TempDir()
	base := time.Now().Add(-24 * time.Hour)
	for i := range maxGlobResults + 10 {
		name := filepath.Join(ws, "f"+strconv.Itoa(i)+".go")
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		stamp := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(name, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}

	out := globOutput(t, ws, globArgs{Pattern: "**/*.go"})
	if !strings.Contains(out, "truncated") {
		t.Fatalf("expected a truncation notice, got:\n%s", out)
	}
	// The newest file must survive truncation and the oldest must not.
	if !strings.Contains(out, "f"+strconv.Itoa(maxGlobResults+9)+".go") {
		t.Fatalf("newest file dropped by truncation; got:\n%s", out)
	}
	if strings.Contains(out, "f0.go\n") {
		t.Fatalf("oldest file survived truncation; got:\n%s", out)
	}
}

func TestGlobToolRejectsMalformedPattern(t *testing.T) {
	tool := &GlobTool{workspace: t.TempDir()}
	args, err := json.Marshal(globArgs{Pattern: "src/[unclosed"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Execute(t.Context(), args); err == nil {
		t.Fatal("expected an error for a malformed pattern")
	}
}

func TestGlobToolStopsOnCanceledContext(t *testing.T) {
	ws := t.TempDir()
	writeFiles(t, ws, "a.md", "b.md")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	args, err := json.Marshal(globArgs{Pattern: "**/*.md"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&GlobTool{workspace: ws}).Execute(ctx, args); !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute error = %v, want context.Canceled", err)
	}
}

func TestGlobOutsideWorkspaceUsesWorkspaceAccess(t *testing.T) {
	ws := t.TempDir()
	outside := fspath.Canonicalize(t.TempDir())
	if err := os.WriteFile(filepath.Join(outside, "found.go"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(globArgs{Pattern: "*.go", Path: outside})

	t.Run("fails closed naming the directory", func(t *testing.T) {
		out, err := (&GlobTool{workspace: ws, access: testAccess(nil, nil)}).Execute(t.Context(), raw)
		if err != nil || !strings.Contains(out, "cannot prompt") || !strings.Contains(out, "--add-dir "+outside+" ") {
			t.Fatalf("fail-closed glob = %q, %v", out, err)
		}
	})
	t.Run("--add-dir searches silently", func(t *testing.T) {
		noPrompt := func(_ context.Context, _, command, _ string) approval.Answer {
			t.Errorf("unexpected prompt: %s", command)
			return approval.Answer{}
		}
		out, err := (&GlobTool{workspace: ws, access: testAccess(nil, noPrompt, outside)}).Execute(t.Context(), raw)
		if err != nil || !strings.Contains(out, "found.go") {
			t.Fatalf("glob in an --add-dir directory = %q, %v", out, err)
		}
	})
	t.Run("prompts for the directory", func(t *testing.T) {
		var got string
		tool := &GlobTool{workspace: ws, access: testAccess(nil, func(_ context.Context, _, command, _ string) approval.Answer {
			got = command
			return approval.Answer{DenyMessage: "stay home"}
		})}
		_, err := tool.Execute(t.Context(), raw)
		declined(t, err)
		if want := "GlobSearch " + outside + string(filepath.Separator); got != want {
			t.Errorf("confirm = %q, want %q", got, want)
		}
	})
}

// A walk reads only the folder a pattern's literal leading folders name.
func TestGlobRootIsThePatternsLiteralFolder(t *testing.T) {
	base := filepath.Join(string(filepath.Separator), "ws")
	for pattern, want := range map[string]string{
		"docs/*.md":         filepath.Join(base, "docs"),
		"src/x/**/*.ts":     filepath.Join(base, "src", "x"),
		"src/a.ts":          filepath.Join(base, "src"),
		"**/*.go":           base,
		"*.{json,yaml}":     base,
		"{docs,src}/*.md":   base,
		"../outside/*.go":   base,
		"/etc/*.conf":       base,
		"docs/../../x/*.md": base,
	} {
		if got := globRoot(base, pattern); got != want {
			t.Errorf("globRoot(%q) = %q, want %q", pattern, got, want)
		}
	}
}

// A pattern naming a folder through a symlinked one lists nothing past the link, as a walk from the workspace would.
func TestGlobRootDoesNotFollowASymlinkedFolder(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	writeFiles(t, outside, "secret/key.pem")
	if err := os.Symlink(outside, filepath.Join(ws, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if out := globOutput(t, ws, globArgs{Pattern: "link/secret/*"}); strings.Contains(out, "key.pem") {
		t.Errorf("glob through a symlinked folder = %q, want nothing outside the workspace", out)
	}
}

// A pattern that names a folder the walk otherwise skips searches it.
func TestGlobSearchesASkippedFolderItsPatternNames(t *testing.T) {
	ws := t.TempDir()
	writeFiles(t, ws, "node_modules/pkg/index.js", "main.js")
	if out := globOutput(t, ws, globArgs{Pattern: "node_modules/pkg/*.js"}); strings.TrimSpace(out) != "node_modules/pkg/index.js" {
		t.Errorf("named node_modules search = %q", out)
	}
	if out := globOutput(t, ws, globArgs{Pattern: "**/*.js"}); strings.TrimSpace(out) != "main.js" {
		t.Errorf("workspace search = %q, want node_modules left out", out)
	}
}
