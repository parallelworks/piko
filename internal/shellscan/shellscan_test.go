package shellscan

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// isolate keeps what Read takes from the process environment out of the result: the git variables a call would inherit, CDPATH, OLDPWD and the home a bare cd goes to.
func isolate(t *testing.T) (home string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("reads commands as bash")
	}
	home = t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range []string{"CDPATH", "OLDPWD", "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_TEMPLATE_DIR"} {
		t.Setenv(name, "")
	}
	return home
}

func TestReadFollowsDirectories(t *testing.T) {
	home := isolate(t)
	wd, other := t.TempDir(), t.TempDir()
	at := func(p ...string) string { return filepath.Join(append([]string{wd}, p...)...) }
	var deep strings.Builder
	for i := range maxShellDirs {
		fmt.Fprintf(&deep, "cd d%d; ", i)
	}
	for _, c := range []struct {
		command           string
		dirs              []string
		complete, unknown bool
	}{
		{"cd a && cd b", []string{wd, at("a"), at("a", "b")}, true, false},
		{"pushd a && popd && cd b", []string{wd, at("a"), at("b")}, true, false},
		{"cd '" + other + "' && cd ..", []string{wd, other, filepath.Dir(other)}, true, false},
		{"cd", []string{wd, home}, true, false},
		{"cd - && cd a", []string{wd, at("a")}, false, true},
		{"pushd +1", []string{wd}, false, true},
		{deep.String(), []string{wd, at("d0"), at("d0", "d1"), at("d0", "d1", "d2"), at("d0", "d1", "d2", "d3"), at("d0", "d1", "d2", "d3", "d4"), at("d0", "d1", "d2", "d3", "d4", "d5"), at("d0", "d1", "d2", "d3", "d4", "d5", "d6")}, false, true},
	} {
		got := Read(c.command, wd, nil)
		if !slices.Equal(got.Dirs, c.dirs) || got.Complete != c.complete || got.UnknownDir != c.unknown {
			t.Errorf("Read(%q): dirs %q, complete %v, unknown dir %v; want %q, %v, %v", c.command, got.Dirs, got.Complete, got.UnknownDir, c.dirs, c.complete, c.unknown)
		}
	}
}

// Past a word's brace or parameter cap, Read leaves the command unchecked rather than expanding it.
func TestReadCapsWords(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	for _, c := range []struct {
		command  string
		complete bool
		opaque   string
	}{
		{"echo " + strings.Repeat("{a}", MaxWordBraces), true, ""},
		{"echo " + strings.Repeat("{a}", MaxWordBraces+1), false, "piko can't expand all of its words"},
		{"echo " + strings.Repeat("$HOME", MaxWordParams), true, ""},
		{"echo " + strings.Repeat("$HOME", MaxWordParams+1), false, ""},
		{`git -C "$(pwd)" log`, true, "an option git reads before its subcommand is only known when the command runs"},
	} {
		got := Read(c.command, wd, nil)
		if got.Complete != c.complete || got.Opaque != c.opaque {
			t.Errorf("Read(%.40q): complete %v, opaque %q; want %v, %q", c.command, got.Complete, got.Opaque, c.complete, c.opaque)
		}
	}
}

func TestReadGitCalls(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	t.Setenv("V", "x")
	at := func(p ...string) string { return filepath.Join(append([]string{wd}, p...)...) }
	common, template := at("common"), at("template")
	for _, c := range []struct {
		command   string
		overrides map[string]string
		want      GitCall
		// dirs are the GitDirs Read returns, checked when not nil.
		dirs []string
	}{
		{"git -C sub --git-dir=.g log -1", nil, GitCall{Dir: at("sub"), GitDir: at("sub", ".g"), Cwd: at("sub"), Sub: "log", Args: []string{"-1"}}, []string{at("sub"), at("sub", ".g")}},
		{"GIT_DIR=.g GIT_WORK_TREE=tree git -C sub status", nil, GitCall{Dir: at("sub"), GitDir: at("sub", ".g"), WorkTree: at("sub", "tree"), Cwd: at("sub"), Sub: "status"}, nil},
		{"GIT_DIR=.g git log", nil, GitCall{GitDir: at(".g"), Cwd: wd, Sub: "log"}, []string{at(".g")}},
		{"GIT_WORK_TREE=other git --work-tree=w status", nil, GitCall{WorkTree: at("w"), Cwd: wd, Sub: "status"}, []string{at("w"), at("other")}},
		{"git init repo", map[string]string{"GIT_COMMON_DIR": common, "GIT_INDEX_FILE": "idx", "GIT_TEMPLATE_DIR": template}, GitCall{CommonDir: common, IndexFile: "idx", Config: []string{"init.templatedir=" + template}, Cwd: wd, Sub: "init", Args: []string{"repo"}}, []string{}},
		{"git status", map[string]string{"GIT_DIR": ".g", "GIT_WORK_TREE": "tree"}, GitCall{GitDir: at(".g"), WorkTree: at("tree"), Cwd: wd, Sub: "status"}, []string{at(".g"), at("tree")}},
		{"git -c core.pager=cat log", nil, GitCall{Config: []string{"core.pager=cat"}, Cwd: wd, Sub: "log"}, []string{}},
		{"cd sub && git status", nil, GitCall{Cwd: at("sub"), Sub: "status"}, nil},
		{`git config core.fsmonitor "$V"`, nil, GitCall{Computed: true, Cwd: wd, Sub: "config", Args: []string{"core.fsmonitor", "x"}}, nil},
		{"env GIT_DIR=.g git status", nil, GitCall{GitDir: at(".g"), Cwd: wd, Sub: "status"}, []string{at(".g")}},
		{"nice -n 5 git status", nil, GitCall{Cwd: wd, Sub: "status"}, nil},
		{"xargs git log", nil, GitCall{Unknown: true, Cwd: wd, Sub: "log"}, nil},
		{"sudo -D sub git status", nil, GitCall{Unknown: true, Cwd: wd, Sub: "status"}, nil},
	} {
		read := Read(c.command, wd, c.overrides)
		if len(read.GitCalls) != 1 || !sameCall(read.GitCalls[0], c.want) {
			t.Errorf("Read(%q) git calls %+v, want %+v", c.command, read.GitCalls, c.want)
		}
		if c.dirs != nil && !slices.Equal(read.GitDirs, c.dirs) {
			t.Errorf("Read(%q) git dirs %q, want %q", c.command, read.GitDirs, c.dirs)
		}
	}
}

// Named holds each word a command's paths may be, its redirections' targets too; Globs the patterns among them, and Programs which entries a call only runs, when its name stays one word.
func TestReadNamesPaths(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	for _, name := range []string{"a.go", "b.go"} {
		if err := os.WriteFile(filepath.Join(wd, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		command      string
		named, globs []string
		programs     []int
	}{
		{"echo hi > out.txt", []string{"echo", "hi", "out.txt"}, nil, []int{0}},
		{"ls *.go", []string{"ls", "a.go", "b.go"}, []string{"*.go"}, []int{0}},
		{"./bin/tool --out=x.json && /usr/bin/sort -o sorted names", []string{"./bin/tool", "--out=x.json", "/usr/bin/sort", "-o", "sorted", "names"}, nil, []int{0, 2}},
		{"{tee,.mcp.json} x", []string{"tee", ".mcp.json", "x"}, nil, nil},
	} {
		got := Read(c.command, wd, nil)
		if !slices.Equal(got.Named, c.named) || !slices.Equal(got.Globs, c.globs) || !slices.Equal(got.Programs, c.programs) {
			t.Errorf("Read(%q): named %q, globs %q, programs %v; want %q, %q, %v", c.command, got.Named, got.Globs, got.Programs, c.named, c.globs, c.programs)
		}
	}
}

func sameCall(a, b GitCall) bool {
	return a.Dir == b.Dir && a.GitDir == b.GitDir && a.CommonDir == b.CommonDir && a.Unknown == b.Unknown && a.Computed == b.Computed &&
		a.Cwd == b.Cwd && slices.Equal(a.Config, b.Config) && a.WorkTree == b.WorkTree && a.IndexFile == b.IndexFile && a.Sub == b.Sub && slices.Equal(a.Args, b.Args)
}
