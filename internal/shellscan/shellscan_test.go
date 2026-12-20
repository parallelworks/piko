package shellscan

import (
	"fmt"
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
		command              string
		dirs                 []string
		complete, unknownDir bool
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
		if !slices.Equal(got.Dirs, c.dirs) || got.Complete != c.complete || got.UnknownDir != c.unknownDir {
			t.Errorf("Read(%q): dirs %q, complete %v, unknown dir %v; want %q, %v, %v", c.command, got.Dirs, got.Complete, got.UnknownDir, c.dirs, c.complete, c.unknownDir)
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
	}{
		{"git -C sub --git-dir=.g log -1", nil, GitCall{Dir: at("sub"), GitDir: at("sub", ".g"), Cwd: at("sub"), Sub: "log", Args: []string{"-1"}}},
		{"GIT_DIR=.g GIT_WORK_TREE=tree git -C sub status", nil, GitCall{Dir: at("sub"), GitDir: at("sub", ".g"), WorkTree: at("sub", "tree"), Cwd: at("sub"), Sub: "status"}},
		{"GIT_WORK_TREE=other git --work-tree=w status", nil, GitCall{WorkTree: at("w"), Cwd: wd, Sub: "status"}},
		{"git init repo", map[string]string{"GIT_COMMON_DIR": common, "GIT_INDEX_FILE": "idx", "GIT_TEMPLATE_DIR": template}, GitCall{CommonDir: common, IndexFile: "idx", Config: []string{"init.templatedir=" + template}, Cwd: wd, Sub: "init", Args: []string{"repo"}}},
		{"git -c core.pager=cat log", nil, GitCall{Config: []string{"core.pager=cat"}, Cwd: wd, Sub: "log"}},
		{"cd sub && git status", nil, GitCall{Cwd: at("sub"), Sub: "status"}},
		{`git config core.fsmonitor "$V"`, nil, GitCall{Computed: true, Cwd: wd, Sub: "config", Args: []string{"core.fsmonitor", "x"}}},
		{"env GIT_DIR=.g git status", nil, GitCall{GitDir: at(".g"), Cwd: wd, Sub: "status"}},
		{"nice -n 5 git status", nil, GitCall{Cwd: wd, Sub: "status"}},
		{"xargs git log", nil, GitCall{Unknown: true, Cwd: wd, Sub: "log"}},
		{"sudo -D sub git status", nil, GitCall{Unknown: true, Cwd: wd, Sub: "status"}},
	} {
		calls := Read(c.command, wd, c.overrides).GitCalls
		if len(calls) != 1 || !sameCall(calls[0], c.want) {
			t.Errorf("Read(%q) git calls %+v, want %+v", c.command, calls, c.want)
		}
	}
}

func sameCall(a, b GitCall) bool {
	return a.Dir == b.Dir && a.GitDir == b.GitDir && a.CommonDir == b.CommonDir && a.Unknown == b.Unknown && a.Computed == b.Computed &&
		a.Cwd == b.Cwd && slices.Equal(a.Config, b.Config) && a.WorkTree == b.WorkTree && a.IndexFile == b.IndexFile && a.Sub == b.Sub && slices.Equal(a.Args, b.Args)
}
