package code

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// grepFiles is the files a files_with_matches search found, sorted, or its whole output when it found none.
func grepFiles(out string) []string {
	head, list, ok := strings.Cut(out, "\n")
	if !ok || !strings.HasPrefix(head, "Found ") {
		return []string{out}
	}
	files := strings.Split(list, "\n")
	slices.Sort(files)
	return files
}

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
	ws := t.TempDir()
	path := filepath.Join(ws, "paste-1.txt")
	if err := os.WriteFile(path, []byte(strings.Repeat("needle in a haystack\n", 60000)), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := &GrepTool{workspace: ws}

	out, err := tool.executeFallback(t.Context(), grepArgs{Pattern: "needle"}, path, "count", 250, 0, nil)
	if err != nil {
		t.Fatalf("executeFallback: %v", err)
	}
	if want := "paste-1.txt:60000\n\nFound 60000 total occurrences across 1 file."; out != want {
		t.Fatalf("count = %q, want %q", out, want)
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

// As in Claude Code, a path shows from the workspace, so it reads as shown, and whole outside it; a search of one file
// shows its lines without its path, and its count with it.
func TestGrepShowsPathsFromTheWorkspace(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	file := filepath.Join(ws, "sub", "a.txt")
	writeTestFile(t, file, "needle\n")
	writeTestFile(t, filepath.Join(outside, "b.txt"), "needle\n")
	dotted := filepath.Join(ws, "..c.txt")
	writeTestFile(t, dotted, "needle\n")
	for _, c := range []struct{ path, mode, want string }{
		{filepath.Join(ws, "sub"), "files_with_matches", "Found 1 file\n" + filepath.Join("sub", "a.txt")},
		{filepath.Join(ws, "sub"), "content", filepath.Join("sub", "a.txt") + ":1:needle"},
		{outside, "files_with_matches", "Found 1 file\n" + filepath.Join(outside, "b.txt")},
		{file, "content", "1:needle"},
		{file, "count", filepath.Join("sub", "a.txt") + ":1\n\nFound 1 total occurrence across 1 file."},
		{dotted, "count", "..c.txt:1\n\nFound 1 total occurrence across 1 file."},
	} {
		for how, out := range grepPaths(t, ws, grepArgs{Pattern: "needle"}, c.path, c.mode, 0, 250) {
			if out != c.want {
				t.Errorf("%s, %s search of %s = %q; want %q", how, c.mode, c.path, out, c.want)
			}
		}
	}
}

// grepPaths runs a search without ripgrep and, when it is installed, with it.
func grepPaths(t *testing.T, ws string, args grepArgs, path, mode string, offset, limit int) map[string]string {
	t.Helper()
	tool := &GrepTool{workspace: ws}
	out, err := tool.executeFallback(t.Context(), args, path, mode, limit, offset, nil)
	if err != nil {
		t.Fatal(err)
	}
	outs := map[string]string{"without ripgrep": out}
	if rg, err := exec.LookPath("rg"); err == nil {
		out, err := tool.executeRipgrep(t.Context(), rg, args, path, mode, limit, offset, nil)
		if err != nil {
			t.Fatal(err)
		}
		outs["with ripgrep"] = out
	}
	return outs
}

// As in Claude Code, a line longer than 500 characters, counted as JavaScript counts them, is named rather than shown,
// so one minified file can't fill the context.
func TestGrepLeavesOutLongLines(t *testing.T) {
	ws := t.TempDir()
	path := filepath.Join(ws, "min.js")
	edge := strings.Repeat("y", 494) + "needle"
	// A € is three bytes but one character; an emoji four bytes but two.
	wide := strings.Repeat("\u20ac", 300) + "needle"
	emoji := strings.Repeat("\U0001F600", 248) + "needle"
	writeTestFile(t, path, "short needle\n"+strings.Repeat("x", 495)+" needle\n"+strings.Repeat("z", 501)+"\nneedle after\n"+edge+"\n"+wide+"\n"+emoji+"\n")
	after := 1
	want := "1:short needle\n2:[Omitted long matching line]\n3-[Omitted long context line]\n4:needle after\n5:" + edge + "\n6:" + wide + "\n7:[Omitted long matching line]"
	for how, out := range grepPaths(t, ws, grepArgs{Pattern: "needle", After: &after}, path, "content", 0, 250) {
		if out != want {
			t.Errorf("%s: %.200q", how, out)
		}
	}
}

// A binary file named outright is read with each NUL as a line break, and its lines are followed by where the first
// NUL was, as ripgrep reads such a file and Claude Code shows it.
func TestGrepShowsANamedBinaryFile(t *testing.T) {
	ws := t.TempDir()
	path := filepath.Join(ws, "image.bin")
	writeTestFile(t, path, "needle one\nmore\x00binary\nneedle two\n")
	for mode, want := range map[string]string{
		"content":            "1:needle one\n4:needle two\nbinary file matches (found \"\\0\" byte around offset 15)",
		"count":              "image.bin:2\n\nFound 2 total occurrences across 1 file.",
		"files_with_matches": "Found 1 file\nimage.bin",
	} {
		for how, out := range grepPaths(t, ws, grepArgs{Pattern: "needle"}, path, mode, 0, 250) {
			if out != want {
				t.Errorf("%s, %s = %q; want %q", how, mode, out, want)
			}
		}
	}
}

// A file read as a stream gets each NUL as a line break too, wherever its reads fall.
func TestNulLinesReadsEachNULAsALineBreak(t *testing.T) {
	r := &nulLines{r: iotest.OneByteReader(strings.NewReader("ab\x00c\x00")), first: -1}
	if got, err := io.ReadAll(r); err != nil || string(got) != "ab\nc\n" || r.first != 2 {
		t.Errorf("read %q, %v; first NUL at %d", got, err, r.first)
	}
}

// As in Claude Code, the files that matched show the most recently changed first.
func TestGrepListsTheNewestFilesFirst(t *testing.T) {
	ws := t.TempDir()
	changed := time.Now()
	for i, name := range []string{"b.txt", "c.txt", "a.txt"} {
		path := filepath.Join(ws, name)
		writeTestFile(t, path, "needle\n")
		if err := os.Chtimes(path, changed, changed.Add(-time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	for how, out := range grepPaths(t, ws, grepArgs{Pattern: "needle"}, ws, "files_with_matches", 0, 250) {
		if out != "Found 3 files\nb.txt\nc.txt\na.txt" {
			t.Errorf("%s: %q", how, out)
		}
	}
}

// head_limit 0 shows every result, as in Claude Code, where it once stopped at 10,000.
func TestGrepHeadLimitZeroShowsEveryResult(t *testing.T) {
	ws := t.TempDir()
	writeTestFile(t, filepath.Join(ws, "a.txt"), strings.Repeat("needle\n", 10_001))
	zero := 0
	raw, _ := json.Marshal(grepArgs{Pattern: "needle", OutputMode: "content", HeadLimit: &zero})
	out, err := (&GrepTool{workspace: ws}).Execute(t.Context(), raw)
	if err != nil || strings.Count(out, "\n") != 10_000 || strings.Contains(out, "pagination") {
		t.Errorf("head_limit 0 = %d lines ending %q, %v", strings.Count(out, "\n")+1, out[max(len(out)-80, 0):], err)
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

// Without ripgrep, a search still reads what ripgrep would: not what .gitignore covers, a nested repository's own
// ignores and a tracked file included, nor a binary file. A search that names an ignored folder or a binary file
// still reads it.
func TestGrepFallbackReadsWhatGitDoesNotIgnore(t *testing.T) {
	ws := t.TempDir()
	gitInit(t, ws)
	writeTestFile(t, filepath.Join(ws, ".gitignore"), "/build/\n/node_modules/\n/generated/\n")
	writeTestFile(t, filepath.Join(ws, "src", "a.go"), "needle\n")
	writeTestFile(t, filepath.Join(ws, "build", "b.go"), "needle\n")
	writeTestFile(t, filepath.Join(ws, "generated", "tracked.go"), "needle\n")
	if out, err := exec.CommandContext(t.Context(), "git", "-C", ws, "add", "-f", "generated/tracked.go").CombinedOutput(); err != nil {
		t.Fatalf("track an ignored file: %v %s", err, out)
	}
	writeTestFile(t, filepath.Join(ws, "node_modules", "pkg", "c.go"), "needle\n")
	writeTestFile(t, filepath.Join(ws, "image.bin"), "needle\x00\n")
	nested := filepath.Join(ws, "nested")
	writeTestFile(t, filepath.Join(nested, ".gitignore"), "skip.go\n")
	writeTestFile(t, filepath.Join(nested, "n.go"), "needle\n")
	writeTestFile(t, filepath.Join(nested, "skip.go"), "needle\n")
	gitInit(t, nested)
	tool := &GrepTool{workspace: ws}

	out, err := tool.executeFallback(t.Context(), grepArgs{Pattern: "needle"}, ws, "files_with_matches", 250, 0, nil)
	if want := []string{filepath.Join("nested", "n.go"), filepath.Join("src", "a.go")}; err != nil || !slices.Equal(grepFiles(out), want) {
		t.Fatalf("workspace search = %q, %v; want %q", out, err, want)
	}
	for named, want := range map[string]string{"build": filepath.Join("build", "b.go"), "node_modules": filepath.Join("node_modules", "pkg", "c.go"), "image.bin": "image.bin"} {
		out, err := tool.executeFallback(t.Context(), grepArgs{Pattern: "needle"}, filepath.Join(ws, named), "files_with_matches", 250, 0, nil)
		if err != nil || out != "Found 1 file\n"+want {
			t.Errorf("search of %s = %q, %v; want %q", named, out, err, want)
		}
	}
}

// A search past its deadline returns what it found with a note saying so, rather than holding up the turn.
func TestSearchesStopAtTheirDeadline(t *testing.T) {
	ws := writeGrepFixture(t)
	grep, _ := json.Marshal(grepArgs{Pattern: "needle"})
	glob, _ := json.Marshal(globArgs{Pattern: "**/*.ts"})
	for name, tool := range map[string]ToolImpl{
		"GrepSearch": &GrepTool{workspace: ws, timeout: time.Nanosecond},
		"GlobSearch": &GlobTool{workspace: ws, timeout: time.Nanosecond},
	} {
		raw := grep
		if name == "GlobSearch" {
			raw = glob
		}
		out, err := tool.Execute(t.Context(), raw)
		if err != nil || !strings.Contains(out, "The search stopped after 1ns, so these results are partial.") {
			t.Errorf("%s past its deadline = %q, %v", name, out, err)
		}
	}
}

// An uninitialized submodule, which git lists inside itself as ./, neither holds the search up nor hides the files after it.
func TestGrepFallbackPassesAnUninitializedSubmodule(t *testing.T) {
	ws := t.TempDir()
	gitInit(t, ws)
	head, err := exec.CommandContext(t.Context(), "git", "-C", ws, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "git", "-C", ws, "update-index", "--add", "--cacheinfo", "160000,"+strings.TrimSpace(string(head))+",sm").CombinedOutput(); err != nil {
		t.Fatalf("add gitlink: %v %s", err, out)
	}
	if err := os.Mkdir(filepath.Join(ws, "sm"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(ws, "z.go"), "needle\n")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	out, err := (&GrepTool{workspace: ws}).executeFallback(ctx, grepArgs{Pattern: "needle"}, ws, "files_with_matches", 250, 0, nil)
	if err != nil || out != "Found 1 file\nz.go" || ctx.Err() != nil {
		t.Fatalf("search past an uninitialized submodule = %q, %v (deadline: %v)", out, err, ctx.Err())
	}
}

// Exactly head_limit matches leave nothing more to show.
func TestGrepFallbackAtItsLimitSaysNoMoreAreAvailable(t *testing.T) {
	ws := writeGrepFixture(t)
	out, err := (&GrepTool{workspace: ws}).executeFallback(t.Context(), grepArgs{Pattern: "needle"}, ws, "files_with_matches", 3, 0, nil)
	if err != nil || !strings.HasPrefix(out, "Found 3 files\n") || strings.Count(out, "\n") != 3 {
		t.Fatalf("files_with_matches at head_limit = %q, %v", out, err)
	}
}

func TestGrepFallbackLimitsMatchingFiles(t *testing.T) {
	ws := writeGrepFixture(t)
	out, err := (&GrepTool{workspace: ws}).executeFallback(t.Context(), grepArgs{Pattern: "needle"}, ws, "files_with_matches", 2, 0, nil)
	if err != nil || !strings.HasPrefix(out, "Found 2 files limit: 2\n") || strings.Count(out, "\n") != 2 {
		t.Fatalf("files_with_matches past head_limit = %q, %v", out, err)
	}
}

func writeRipgrepFormatFixture(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	for name, text := range map[string]string{
		"a.txt": "one\nneedle a\nthree\nfour\nfive\nsix\nneedle b\neight\n",
		"b.txt": "x\ny\nneedle c\nz\n",
		"c.txt": "crlf needle\r\nend\r\n",
		"d.txt": "last line needle",
		"m.txt": "start foo\nbar end\nfoo\nbar\nnothing\n",
		"o.txt": "a foo\nbar foo\nbar\n",
	} {
		writeTestFile(t, filepath.Join(ws, name), text)
	}
	return ws
}

type grepFormatCase struct {
	args grepArgs
	path string
	mode string
	want string
}

// grepFormatCases are what Claude Code's Grep shows of ripgrep's output for writeRipgrepFormatFixture's files.
func grepFormatCases() map[string]grepFormatCase {
	lines := func(n int) *int { return &n }
	no, yes := false, true
	return map[string]grepFormatCase{
		"context before and after, a -- between groups and files, no carriage returns": {
			args: grepArgs{Pattern: "needle", Before: lines(1), After: lines(1)}, mode: "content",
			want: "a.txt-1-one\na.txt:2:needle a\na.txt-3-three\n--\na.txt-6-six\na.txt:7:needle b\na.txt-8-eight\n--\nb.txt-2-y\nb.txt:3:needle c\nb.txt-4-z\n--\nc.txt:1:crlf needle\nc.txt-2-end\n--\nd.txt:1:last line needle",
		},
		"no line numbers": {
			args: grepArgs{Pattern: "needle", After: lines(1), LineNums: &no}, mode: "content",
			want: "a.txt:needle a\na.txt-three\n--\na.txt:needle b\na.txt-eight\n--\nb.txt:needle c\nb.txt-z\n--\nc.txt:crlf needle\nc.txt-end\n--\nd.txt:last line needle",
		},
		"groups that meet join, and one file's lines have no path": {
			args: grepArgs{Pattern: "needle", Context: lines(2)}, path: "a.txt", mode: "content",
			want: "1-one\n2:needle a\n3-three\n4-four\n5-five\n6-six\n7:needle b\n8-eight",
		},
		"$ before a carriage return doesn't match, as ripgrep's doesn't": {
			args: grepArgs{Pattern: "needle$"}, mode: "content",
			want: "d.txt:1:last line needle",
		},
		`\A matches at each line's start`: {
			args: grepArgs{Pattern: `\Aneedle`}, mode: "content",
			want: "a.txt:2:needle a\na.txt:7:needle b\nb.txt:3:needle c",
		},
		"multiline shows each line a match touches": {
			args: grepArgs{Pattern: "foo.bar", Multiline: &yes, Glob: "m.txt", After: lines(1)}, mode: "content",
			want: "m.txt:1:start foo\nm.txt:2:bar end\nm.txt:3:foo\nm.txt:4:bar\nm.txt-5-nothing",
		},
		"multiline counts matches": {
			args: grepArgs{Pattern: "foo.bar", Multiline: &yes}, mode: "count",
			want: "m.txt:2\no.txt:2\n\nFound 4 total occurrences across 2 files.",
		},
		"a multiline match starting on the line the last one ended": {
			args: grepArgs{Pattern: "foo.bar", Multiline: &yes, Glob: "o.txt"}, mode: "content",
			want: "o.txt:1:a foo\no.txt:2:bar foo\no.txt:3:bar",
		},
		"a multiline pattern that can't cross a line counts lines": {
			args: grepArgs{Pattern: "e", Multiline: &yes, Glob: "b.txt"}, mode: "count",
			want: "b.txt:1\n\nFound 1 total occurrence across 1 file.",
		},
		"count counts lines": {
			args: grepArgs{Pattern: "e"}, mode: "count",
			want: "a.txt:6\nb.txt:1\nc.txt:2\nd.txt:1\nm.txt:1\n\nFound 11 total occurrences across 5 files.",
		},
	}
}

// Without ripgrep, a search shows what Claude Code's Grep shows of ripgrep's output for the same files.
func TestGrepFallbackFormatsResults(t *testing.T) {
	ws := writeRipgrepFormatFixture(t)
	for name, c := range grepFormatCases() {
		t.Run(name, func(t *testing.T) {
			out, err := (&GrepTool{workspace: ws}).executeFallback(t.Context(), c.args, filepath.Join(ws, c.path), c.mode, 250, 0, nil)
			if err != nil || out != c.want {
				t.Errorf("output = %q, %v\nwant %q", out, err, c.want)
			}
		})
	}
}

// With ripgrep, a search shows the same: its output is read and shown as Claude Code's Grep shows it.
func TestGrepRipgrepPathFormatsResultsTheSame(t *testing.T) {
	rg, err := exec.LookPath("rg")
	if err != nil {
		t.Skip("ripgrep is not installed")
	}
	ws := writeRipgrepFormatFixture(t)
	for name, c := range grepFormatCases() {
		t.Run(name, func(t *testing.T) {
			out, err := (&GrepTool{workspace: ws}).executeRipgrep(t.Context(), rg, c.args, filepath.Join(ws, c.path), c.mode, 250, 0, nil)
			// ripgrep searches files in parallel, so they can come in any order; each row carries its line's number.
			body, footer, _ := strings.Cut(out, "\n\nFound ")
			wantBody, wantFooter, _ := strings.Cut(c.want, "\n\nFound ")
			got, want := strings.Split(body, "\n"), strings.Split(wantBody, "\n")
			slices.Sort(got)
			slices.Sort(want)
			if err != nil || footer != wantFooter || !slices.Equal(got, want) {
				t.Errorf("output = %q, %v\nwant %q", out, err, c.want)
			}
		})
	}
}

// A glob with no slash matches a file's name; one with a slash the path from the workspace, which ripgrep runs in; one
// starting with ! every file the rest doesn't match.
func TestGrepFallbackMatchesGlobsAsRipgrepDoes(t *testing.T) {
	ws := t.TempDir()
	for _, name := range []string{"src/a.ts", "src/deep/b.ts", "lib/c.ts"} {
		writeTestFile(t, filepath.Join(ws, filepath.FromSlash(name)), "needle\n")
	}
	for _, c := range []struct {
		path, glob string
		want       []string
	}{
		{"", "*.ts", []string{"lib/c.ts", "src/a.ts", "src/deep/b.ts"}},
		{"", "a.ts", []string{"src/a.ts"}},
		{"", "**/deep/*.ts", []string{"src/deep/b.ts"}},
		{"", "src/*.ts", []string{"src/a.ts"}},
		{"", "/src/**/*.ts", []string{"src/a.ts", "src/deep/b.ts"}},
		{"", "deep/*.ts", []string{"No files found"}},
		{"", "!a.ts", []string{"lib/c.ts", "src/deep/b.ts"}},
		{"", "!src/**", []string{"lib/c.ts"}},
		{"src", "src/deep/*.ts", []string{"src/deep/b.ts"}},
	} {
		out, err := (&GrepTool{workspace: ws}).executeFallback(t.Context(), grepArgs{Pattern: "needle", Glob: c.glob}, filepath.Join(ws, c.path), "files_with_matches", 250, 0, nil)
		for i := range c.want {
			c.want[i] = filepath.FromSlash(c.want[i])
		}
		if err != nil || !slices.Equal(grepFiles(out), c.want) {
			t.Errorf("glob %q in %q = %q, %v; want %q", c.glob, c.path, out, err, c.want)
		}
	}
}

// A line of any length is read whole, so a match past a long line is found, both in a file read whole and in one
// too big to be, which a search no longer passes over.
func TestGrepFallbackFindsMatchesPastLongLines(t *testing.T) {
	ws := t.TempDir()
	long := strings.Repeat("x", 200<<10)
	writeTestFile(t, filepath.Join(ws, "small.txt"), long+"\nneedle small\n")
	writeTestFile(t, filepath.Join(ws, "big.txt"), long+"\n"+strings.Repeat("filler line\n", wholeReadMax/12+1)+"needle big\n"+long+" needle at the end")
	tool := &GrepTool{workspace: ws}

	out, err := tool.executeFallback(t.Context(), grepArgs{Pattern: "needle"}, ws, "count", 250, 0, nil)
	if err != nil || out != "big.txt:2\nsmall.txt:1\n\nFound 3 total occurrences across 2 files." {
		t.Errorf("count = %q, %v", out, err)
	}
	out, err = tool.executeFallback(t.Context(), grepArgs{Pattern: "needle small"}, ws, "content", 250, 0, nil)
	if err != nil || out != "small.txt:2:needle small" {
		t.Errorf("content = %q, %v", out, err)
	}
}

// A stream's lines are a whole file's, however much longer than its buffer they are.
func TestLinesFromReadsAsLinesOfDoes(t *testing.T) {
	collect := func(lines func(func(int, []byte) bool)) []string {
		var got []string
		for n, line := range lines {
			got = append(got, strconv.Itoa(n)+":"+string(line))
		}
		return got
	}
	for _, text := range []string{"", "\n", "a", "a\n", "short\n" + strings.Repeat("y", 100) + "\n\nlast", strings.Repeat("z", 50) + "\n" + strings.Repeat("w", 40)} {
		want := collect(linesOf([]byte(text)))
		if got := collect(linesFrom(bufio.NewReaderSize(strings.NewReader(text), 16))); !slices.Equal(got, want) {
			t.Errorf("linesFrom(%q) = %q, want %q", text, got, want)
		}
	}
}

// However many files a search reads at once, it shows content in file order and the files that matched the most
// recently changed first, and it pages either as Claude Code does, context and separators counting as rows.
func TestGrepFallbackOrdersAndPagesResults(t *testing.T) {
	ws := t.TempDir()
	const n = 3 * grepLookahead
	changed := time.Now()
	for i := range n {
		path := filepath.Join(ws, fmt.Sprintf("f%04d.txt", i))
		writeTestFile(t, path, "needle\nother\n")
		// f0000 the newest, which is also its place in the listing, so only the newest-first order puts it first.
		if err := os.Chtimes(path, changed, changed.Add(-time.Duration(n-i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	tool := &GrepTool{workspace: ws}

	out, err := tool.executeFallback(t.Context(), grepArgs{Pattern: "needle"}, ws, "files_with_matches", 1000, 300, nil)
	var want strings.Builder
	want.WriteString("Found 1000 files limit: 1000, offset: 300")
	for i := n - 1 - 300; i > n-1-1300; i-- {
		fmt.Fprintf(&want, "\nf%04d.txt", i)
	}
	if err != nil || out != want.String() {
		t.Errorf("files_with_matches page = %.300q, %v", out, err)
	}

	after := 1
	out, err = tool.executeFallback(t.Context(), grepArgs{Pattern: "needle", After: &after}, ws, "content", 4, 1, nil)
	if want := "f0000.txt-2-other\n--\nf0001.txt:1:needle\nf0001.txt-2-other\n\n[Showing results with pagination = limit: 4, offset: 1]"; err != nil || out != want {
		t.Errorf("content page = %q, %v; want %q", out, err, want)
	}

	for mode, want := range map[string]string{
		"files_with_matches": "No entries at this offset. [Showing results with pagination = offset: 1536]",
		"content":            "No entries at this offset\n\n[Showing results with pagination = offset: 1536]",
		"count":              "No entries at this offset\n\nFound 1536 total occurrences across 1536 files. with pagination = offset: 1536",
	} {
		out, err = tool.executeFallback(t.Context(), grepArgs{Pattern: "needle"}, ws, mode, 250, n, nil)
		if err != nil || out != want {
			t.Errorf("%s past the last result = %q, %v; want %q", mode, out, err, want)
		}
	}
}

// A large file checked in chunks shows what reading it a line at a time shows, context reaching across a chunk with
// no match included.
func TestGrepChunksShowWhatLinesShow(t *testing.T) {
	layouts := map[string]func(n, at int) bool{
		"matches throughout": func(n, _ int) bool { return n%997 == 0 },
		"no match in the middle chunk": func(_, at int) bool {
			return at >= grepChunk-300 && at < grepChunk-50 || at >= 2*grepChunk+100 && at < 2*grepChunk+400
		},
	}
	for name, needle := range layouts {
		var b strings.Builder
		for n := 1; b.Len() < 2*grepChunk+grepChunk/4; n++ {
			word := "filler"
			if needle(n, b.Len()) {
				word = "needle"
			}
			fmt.Fprintf(&b, "%s %d\n", word, n)
		}
		b.WriteString("needle at the end")
		data := []byte(b.String())
		for _, c := range []struct {
			mode   string
			around int
		}{{"content", 0}, {"content", 30}, {"count", 0}, {"files_with_matches", 0}} {
			m, err := newGrepMatcher(grepArgs{Pattern: "needle", Context: &c.around}, c.mode)
			if err != nil {
				t.Fatal(err)
			}
			chunked := &grepOutput{m: m, file: grepFile{path: "f"}, need: 1 << 30, binaryAt: -1}
			chunked.chunks(t.Context(), data)
			lined := &grepOutput{m: m, file: grepFile{path: "f"}, need: 1 << 30, binaryAt: -1}
			lined.lines(t.Context(), linesOf(data), nil)
			got, want := chunked.result(), lined.result()
			if want.count == 0 || got.count != want.count || !slices.Equal(got.rows, want.rows) {
				t.Errorf("%s, %s, context %d: chunked finds %d in %d rows, by line %d in %d", name, c.mode, c.around, got.count, len(got.rows), want.count, len(want.rows))
			}
		}
	}
}

// A type is one of ripgrep's, matched as ripgrep matches it: its globs, file names and classes included, against a
// file's name, case-sensitively. "all" is every type, and a name ripgrep doesn't know, such as rb, fails.
func TestGrepFallbackFiltersByRipgrepsFileTypes(t *testing.T) {
	ws := t.TempDir()
	for _, name := range []string{"app.jsx", "view.vue", "main.go", "MAIN.GO", "Makefile", "GNUmakefile", "lib.rb", "Gemfile", "notes.mdx", "x.c", "x.H", ".bashrc", "LICENSE-MIT", "Dockerfile.dev", "data.zzz"} {
		writeTestFile(t, filepath.Join(ws, name), "needle\n")
	}
	tool := &GrepTool{workspace: ws}
	for fileType, want := range map[string][]string{
		"js":       {"app.jsx", "view.vue"},
		"go":       {"main.go"},
		"make":     {"GNUmakefile", "Makefile"},
		"ruby":     {"Gemfile", "lib.rb"},
		"md":       {"notes.mdx"},
		"markdown": {"notes.mdx"},
		"c":        {"x.H", "x.c"},
		"sh":       {".bashrc"},
		"license":  {"LICENSE-MIT"},
		"docker":   {"Dockerfile.dev"},
		"all":      {".bashrc", "Dockerfile.dev", "GNUmakefile", "Gemfile", "LICENSE-MIT", "Makefile", "app.jsx", "lib.rb", "main.go", "notes.mdx", "view.vue", "x.H", "x.c"},
	} {
		out, err := tool.executeFallback(t.Context(), grepArgs{Pattern: "needle", FileType: fileType}, ws, "files_with_matches", 250, 0, nil)
		if err != nil || !slices.Equal(grepFiles(out), want) {
			t.Errorf("type %s = %q, %v; want %q", fileType, out, err, want)
		}
	}
	if _, err := tool.executeFallback(t.Context(), grepArgs{Pattern: "needle", FileType: "rb"}, ws, "files_with_matches", 250, 0, nil); err == nil || err.Error() != "unrecognized file type: rb" {
		t.Errorf("type rb: %v, want ripgrep's unrecognized file type", err)
	}
}

// As Claude Code's Grep does, a search reads hidden files but leaves out version control folders, such as the copy
// of every file .svn and .hg keep, with ripgrep or without, in a git work tree or not.
func TestGrepReadsHiddenFilesButNotVersionControlFolders(t *testing.T) {
	_, rgErr := exec.LookPath("rg")
	for _, inGit := range []bool{false, true} {
		ws := t.TempDir()
		if inGit {
			gitInit(t, ws)
		}
		for _, name := range []string{".env", ".config/x.yml", "src/a.go", ".svn/pristine/a.go", ".hg/store/a.go", "sub/.jj/x"} {
			writeTestFile(t, filepath.Join(ws, filepath.FromSlash(name)), "needle\n")
		}
		want := []string{".config/x.yml", ".env", "src/a.go"}
		for i := range want {
			want[i] = filepath.FromSlash(want[i])
		}
		out, err := (&GrepTool{workspace: ws}).executeFallback(t.Context(), grepArgs{Pattern: "needle"}, ws, "files_with_matches", 250, 0, nil)
		if err != nil || !slices.Equal(grepFiles(out), want) {
			t.Errorf("without ripgrep, in git %v: %q, %v; want %q", inGit, out, err, want)
		}
		if rgErr != nil {
			continue
		}
		raw, _ := json.Marshal(grepArgs{Pattern: "needle"})
		out, err = (&GrepTool{workspace: ws}).Execute(t.Context(), raw)
		if err != nil || !slices.Equal(grepFiles(out), want) {
			t.Errorf("with ripgrep, in git %v: %q, %v; want %q", inGit, out, err, want)
		}
	}
}

// A file ripgrep finds is searched a buffer at a time, and the buffer a NUL arrives in marks the file binary: what came
// before shows, then where the NUL was, a count leaves the file out, and a multiline search skips it. Each case's
// output is ripgrep's.
func TestGrepStopsAtTheBufferANULArrivesIn(t *testing.T) {
	x := strings.Repeat("x", 99) + "\n"
	note := func(at int) string {
		return fmt.Sprintf("f.txt:binary file matches (found \"\\0\" byte around offset %d)", at)
	}
	withNUL := func(head string, at int) string { return head + strings.Repeat("y", at-len(head)) + "\x00" }
	var kept strings.Builder
	for n := 1; n <= 1500; n++ {
		if slices.Contains([]int{1, 1303, 1304, 1305, 1306, 1310}, n) {
			kept.WriteString("needle" + strings.Repeat("x", 93) + "\n")
			continue
		}
		kept.WriteString(x)
	}
	keptData := []byte(kept.String())
	keptData[140000] = 0
	var keptWant []string
	keptWant = append(keptWant, "f.txt:1:needle"+strings.Repeat("x", 93), "--")
	for n := 1298; n <= 1302; n++ {
		keptWant = append(keptWant, fmt.Sprintf("f.txt-%d-%s", n, strings.Repeat("x", 99)))
	}
	keptWant = append(keptWant, "f.txt:1303:needle"+strings.Repeat("x", 93), "f.txt:1304:needle"+strings.Repeat("x", 93), note(140000))
	five, yes := 5, true
	noFiles, noLines := "No files found", "No matches found"
	noCount := "No matches found\n\nFound 0 total occurrences across 0 files."
	for name, c := range map[string]struct {
		data string
		args grepArgs
		want map[string]string
	}{
		"a NUL past the first buffer": {
			data: "needle one\n" + strings.Repeat(x, 1000) + "needle two\nend\x00tail\n",
			args: grepArgs{Pattern: "needle"},
			want: map[string]string{"content": "f.txt:1:needle one\n" + note(100025), "count": noCount, "files_with_matches": "Found 1 file\nf.txt"},
		},
		"a NUL in the first buffer past 8000 bytes": {
			data: "needle a\n" + strings.Repeat("x", 20000) + "\n\x00\nneedle b\n",
			args: grepArgs{Pattern: "needle"},
			want: map[string]string{"content": noLines, "count": noCount, "files_with_matches": noFiles},
		},
		"a NUL in the buffer a long first line grew": {
			data: withNUL(strings.Repeat("x", 100000)+"\nneedle\n", 140000),
			args: grepArgs{Pattern: "needle"},
			want: map[string]string{"content": noLines, "files_with_matches": noFiles},
		},
		"a NUL past the buffer a long first line grew": {
			data: withNUL(strings.Repeat("x", 100000)+"\nneedle\n", 200000),
			args: grepArgs{Pattern: "needle"},
			want: map[string]string{"content": "f.txt:2:needle\n" + note(200000), "files_with_matches": "Found 1 file\nf.txt"},
		},
		"the lines kept for context leave less room to read": {
			data: string(keptData),
			args: grepArgs{Pattern: "needle", Before: &five},
			want: map[string]string{"content": strings.Join(keptWant, "\n")},
		},
		"a NUL in a file too big to read whole": {
			data: "needle\n" + strings.Repeat("filler line\n", wholeReadMax/12+1) + "\x00",
			args: grepArgs{Pattern: "needle"},
			want: map[string]string{"content": "f.txt:1:needle\n" + note(7+12*(wholeReadMax/12+1)), "count": noCount},
		},
		"a multiline search skips a file with a NUL anywhere": {
			data: "foo\nbar\n" + strings.Repeat("z", 90000) + "\x00 foo\nbar\n",
			args: grepArgs{Pattern: "foo.bar", Multiline: &yes},
			want: map[string]string{"content": noLines, "count": noCount},
		},
	} {
		t.Run(name, func(t *testing.T) {
			ws := t.TempDir()
			writeTestFile(t, filepath.Join(ws, "f.txt"), c.data)
			for mode, want := range c.want {
				for how, out := range grepPaths(t, ws, c.args, ws, mode, 0, 250) {
					if out != want {
						t.Errorf("%s, %s = %.400q\nwant %.400q", how, mode, out, want)
					}
				}
			}
		})
	}
}
