package gitrepo

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseConfig(t *testing.T) {
	got := parseConfig(`# a comment
[core]
	repositoryformatversion = 0
	bare
[core] fsmonitor = "touch x; false" ; trailing comment
[remote "Origin"]
	url = https://example.com/r.git
[branch.main]
	remote = origin
	; a comment
[alias]
	st = !echo \
	  continued
`)
	want := []ConfigEntry{
		{"core.repositoryformatversion", "0"},
		{"core.bare", ""},
		{"core.fsmonitor", "touch x; false"},
		{"remote.origin.url", "https://example.com/r.git"},
		{"branch.main.remote", "origin"},
		{"alias.st", "!echo 	  continued"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("parseConfig = %v, want %v", got, want)
	}
	// git skips a byte order mark ahead of the first section.
	if got := parseConfig("\xef\xbb\xbf[core]\n\tfsmonitor = x\n"); fmt.Sprint(got) != fmt.Sprint([]ConfigEntry{{"core.fsmonitor", "x"}}) {
		t.Errorf("parseConfig after a byte order mark = %v", got)
	}
}

// A repository's core.worktree counts, read from its git directory, unless the repository is a linked worktree's, which takes it only from config.worktree; a GIT_COMMON_DIR's config counts in place of the repository's own; and git reads neither from an included file. Checked against git 2.56.
func TestConfiguredWorkTreesReadsLikeGit(t *testing.T) {
	root := t.TempDir()
	at := func(name string) string { return filepath.Join(root, name) }
	write := func(name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at(name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("abs/.git/config", "[core]\n\tworktree = "+at("tree")+"\n")
	write("rel/.git/config", "[core]\n\tworktree = ../../tree\n")
	write("inc/.git/config", "[include]\n\tpath = "+at("inc.config")+"\n")
	write("inc.config", "[core]\n\tworktree = "+at("tree")+"\n")
	write("main/.git/config", "[core]\n\tworktree = "+at("tree")+"\n")
	write("main/.git/worktrees/wt/commondir", "../..\n")
	write("main/.git/worktrees/wt/config.worktree", "[core]\n\tworktree = "+at("other")+"\n")
	write("common/config", "[core]\n\tworktree = "+at("tree")+"\n")
	for _, c := range []struct {
		gitDir, common string
		want           []string
	}{
		{at("abs/.git"), "", []string{at("tree")}},
		{at("rel/.git"), "", []string{at("tree")}},
		{at("inc/.git"), "", nil},
		{at("main/.git"), "", []string{at("tree")}},
		{at("main/.git/worktrees/wt"), "", []string{at("other")}},
		{at("inc/.git"), at("common"), []string{at("tree")}},
	} {
		if got, complete := ConfiguredWorkTrees(c.gitDir, c.common); !slices.Equal(got, c.want) || !complete {
			t.Errorf("ConfiguredWorkTrees(%s, %q) = %q, %v; want %q, true", c.gitDir, c.common, got, complete, c.want)
		}
	}
	// git reads a config longer than ConfigEntries does, so its core.worktree may come after what piko reads.
	write("long/.git/config", "[x]\n"+strings.Repeat("\ty = "+strings.Repeat("z", 60)+"\n", MaxConfigBytes/66+1)+"[core]\n\tworktree = "+at("tree")+"\n")
	if got, complete := ConfiguredWorkTrees(at("long/.git"), ""); complete {
		t.Errorf("ConfiguredWorkTrees with a config longer than MaxConfigBytes = %q, complete", got)
	}
}
