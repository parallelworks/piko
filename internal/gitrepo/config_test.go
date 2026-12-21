package gitrepo

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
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

// A repository's core.worktree counts, read from its git directory, unless the repository is a linked worktree's, which takes it only from config.worktree; a GIT_COMMON_DIR's config counts in place of the repository's own; and git reads neither from an included file. A value that climbs with .. is read through links too, as git moves into the git directory and then into it. Checked against git 2.56.
func TestConfiguredWorkTreesReadsLikeGit(t *testing.T) {
	root := fspath.Canonicalize(t.TempDir())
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
	// s leads to far/deep, so .. after it leaves to far.
	write("far/deep/f", "")
	symlink(t, at("far/deep"), at("s"))
	write("linked/.git/config", "[core]\n\tworktree = ../../s/../tree\n")
	write("linkedabs/.git/config", "[core]\n\tworktree = "+root+"/s/../tree\n")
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
		{at("linked/.git"), "", []string{at("tree"), at("far/tree")}},
		{at("linkedabs/.git"), "", []string{at("tree"), at("far/tree")}},
	} {
		if got, unread := ConfiguredWorkTrees(c.gitDir, c.common); !slices.Equal(got, c.want) || unread != "" {
			t.Errorf("ConfiguredWorkTrees(%s, %q) = %q, %q; want %q, all read", c.gitDir, c.common, got, unread, c.want)
		}
	}
	// A config longer than ConfigEntries reads, and a line longer than piko keeps that sets nothing in [core], are read past.
	write("long/.git/config", "[x]\n"+strings.Repeat("\ty = "+strings.Repeat("z", 60)+"\n", MaxConfigBytes/66+1)+"#"+strings.Repeat(" ", maxConfigLineBytes)+"\\\n"+strings.Repeat("y", 100)+"\n[core]\n\tworktree = "+at("tree")+"\n")
	if got, unread := ConfiguredWorkTrees(at("long/.git"), ""); !slices.Equal(got, []string{at("tree")}) || unread != "" {
		t.Errorf("ConfiguredWorkTrees with a config longer than MaxConfigBytes = %q, %q; want %q, all read", got, unread, at("tree"))
	}
	// Past maxWalkedWorkTrees values with a .., one longer than maxWalkedWorkTreeBytes, a line in [core] longer than piko keeps, or a config longer than MaxWorkTreeConfigBytes, it can't list them all, and says which config holds more.
	var many strings.Builder
	many.WriteString("[core]\n")
	for i := range maxWalkedWorkTrees + 1 {
		fmt.Fprintf(&many, "\tworktree = ../../s/../t%d\n", i)
	}
	write("many/.git/config", many.String())
	write("longvalue/.git/config", "[core]\n\tworktree = "+strings.Repeat("a/../", maxWalkedWorkTreeBytes/5)+"tree\n")
	write("longline/.git/config", "[core]\n\tworktree = "+at("tree")+" ;"+strings.Repeat(" ", maxConfigLineBytes)+"\n")
	write("huge/.git/config", "")
	if err := os.Truncate(at("huge/.git/config"), MaxWorkTreeConfigBytes+1); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"many":      at("many/.git/config") + " sets core.worktree more times than piko reads",
		"longvalue": at("longvalue/.git/config") + " sets a core.worktree longer than piko reads",
		"longline":  at("longline/.git/config") + " is longer than piko reads",
		"huge":      at("huge/.git/config") + " is longer than piko reads",
	} {
		if got, unread := ConfiguredWorkTrees(at(name+"/.git"), ""); unread != want {
			t.Errorf("ConfiguredWorkTrees(%s) = %q, %q; want %q", name, got, unread, want)
		}
	}
}

// scanConfigSection reads a config file's lines as ConfigSettings reads its text: continuations, a byte order mark, line endings, comments, quoting and headers with keys after them.
func TestScanConfigSectionReadsLikeConfigSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	bom, nbsp := string([]byte{0xef, 0xbb, 0xbf}), string(rune(0xa0))
	pieces := []string{
		"[core]", "[Core]", `[core "x"]`, "[core.x]", "[other]", "[core] worktree = a", "[core", "\tworktree = b", `worktree="c d" ; e`, "WorkTree = f # g",
		`worktree = h\`, `worktree = "i\"j"`, `\`, "\\\r", "\r", "#", ";", " ", "", "\t[core]\tworktree = k", "x = y", "worktree", "worktree =", bom,
		`[core]worktree=l\`, `worktree = m \n n`, nbsp + "[core]", "worktree = " + nbsp + "o",
	}
	endings := []string{"\n", "\r\n", "\\\n", "\\\r\n", ""}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 5000 {
		var b strings.Builder
		for range 1 + rng.IntN(8) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
			b.WriteString(endings[rng.IntN(len(endings))])
		}
		text := b.String()
		var want []ConfigSetting
		for _, s := range ConfigSettings(text) {
			if s.Section == "core" {
				want = append(want, s)
			}
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		var got []ConfigSetting
		if err := scanConfigSection(path, MaxWorkTreeConfigBytes, "core", func(s ConfigSetting, raw string) {
			s.Value = configValue(raw)
			got = append(got, s)
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("scanConfigSection(%q) = %+v, ConfigSettings reads %+v", text, got, want)
		}
	}
}
