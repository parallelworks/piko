package gitrepo

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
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
	// In a config git rejects partway, piko reads past the line git stops at, and reads each line on its own too, so it finds at least what git or a line-by-line reading would.
	for text, want := range map[string]string{
		"[core]\n\tjunk!\n\tfsmonitor = y\n":   "y",
		"[core]\n\vfsmonitor = z\n":            "z",
		"[core]\n\tw = \"x\n\tfsmonitor = v\n": "v",
	} {
		if got := parseConfig(text); !slices.Contains(got, ConfigEntry{"core.fsmonitor", want}) {
			t.Errorf("parseConfig(%q) = %v, want core.fsmonitor %q among them", text, got, want)
		}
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
		if got, unread := ConfiguredWorkTrees(c.gitDir, c.common, nil); !slices.Equal(got, c.want) || unread != "" {
			t.Errorf("ConfiguredWorkTrees(%s, %q) = %q, %q; want %q, all read", c.gitDir, c.common, got, unread, c.want)
		}
	}
	// A config longer than ConfigEntries reads, and a comment longer than piko keeps of a value, are read past.
	write("long/.git/config", "[x]\n"+strings.Repeat("\ty = "+strings.Repeat("z", 60)+"\n", MaxConfigBytes/66+1)+"#"+strings.Repeat(" ", maxConfigLineBytes)+"\\\n"+strings.Repeat("y", 100)+"\n[core]\n\tworktree = "+at("tree")+"\n")
	if got, unread := ConfiguredWorkTrees(at("long/.git"), "", nil); !slices.Equal(got, []string{at("tree")}) || unread != "" {
		t.Errorf("ConfiguredWorkTrees with a config longer than MaxConfigBytes = %q, %q; want %q, all read", got, unread, at("tree"))
	}
	// Past maxWalkedWorkTrees values with a .., one longer than maxWalkedWorkTreeBytes, a value in [core] longer than piko keeps, or a config longer than MaxWorkTreeConfigBytes, it can't list them all, and says which config holds more.
	var many strings.Builder
	many.WriteString("[core]\n")
	for i := range maxWalkedWorkTrees + 1 {
		fmt.Fprintf(&many, "\tworktree = ../../s/../t%d\n", i)
	}
	write("many/.git/config", many.String())
	write("longvalue/.git/config", "[core]\n\tworktree = "+strings.Repeat("a/../", maxWalkedWorkTreeBytes/5)+"tree\n")
	write("longline/.git/config", "[core]\n\tworktree = "+at("tree")+strings.Repeat("a", maxConfigLineBytes)+"\n")
	write("huge/.git/config", "")
	if err := os.Truncate(at("huge/.git/config"), MaxWorkTreeConfigBytes+1); err != nil {
		t.Fatal(err)
	}
	// ConfigScans reads each file once, and no more than its Limit in all: the GIT_COMMON_DIR config two repositories share counts once, and a config past what is left isn't read.
	common, err := os.Stat(at("common/config"))
	if err != nil {
		t.Fatal(err)
	}
	scans := &ConfigScans{Limit: common.Size() + 1}
	for _, gitDir := range []string{at("abs/.git"), at("rel/.git")} {
		if got, unread := ConfiguredWorkTrees(gitDir, at("common"), scans); !slices.Equal(got, []string{at("tree")}) || unread != "" {
			t.Errorf("ConfiguredWorkTrees(%s, common) with a shared total = %q, %q; want %q, all read", gitDir, got, unread, at("tree"))
		}
	}
	if _, unread := ConfiguredWorkTrees(at("main/.git"), "", scans); unread != "reading "+at("main/.git/config")+" takes piko past the config it reads for one command" {
		t.Errorf("ConfiguredWorkTrees past the total: unread %q", unread)
	}
	for name, want := range map[string]string{
		"many":      at("many/.git/config") + " sets core.worktree more times than piko reads",
		"longvalue": at("longvalue/.git/config") + " sets a core.worktree longer than piko reads",
		"longline":  at("longline/.git/config") + " is longer than piko reads",
		"huge":      at("huge/.git/config") + " is longer than piko reads",
	} {
		if got, unread := ConfiguredWorkTrees(at(name+"/.git"), "", nil); unread != want {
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
		if err := scanConfigSection(path, MaxWorkTreeConfigBytes, "core", func(s ConfigSetting) {
			got = append(got, s)
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("scanConfigSection(%q) = %+v, ConfigSettings reads %+v", text, got, want)
		}
	}
}

// gitConfigCore is what git reads of a config file alone: its core.worktree and core.fsmonitor settings, in order, each as key, newline and value, and false when git rejects the file.
func gitConfigCore(t *testing.T, file string) ([]string, bool) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "config", "-z", "--file", file, "--get-regexp", `^core\.(worktree|fsmonitor)$`)
	// The C locale keeps git's messages in English, which the "bad config" match below reads.
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "LC_ALL=C")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit) && exit.ExitCode() == 1 && stderr.Len() == 0:
		return nil, true
	case errors.As(err, &exit) && strings.Contains(stderr.String(), "bad config"):
		return nil, false
	default:
		t.Fatalf("git config --file %s: %v %s", file, err, stderr.String())
	}
	var settings []string
	for kv := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		// git prints a key set with no = alone, which piko reads as set to "".
		if !strings.Contains(kv, "\n") {
			kv += "\n"
		}
		settings = append(settings, kv)
	}
	return settings, true
}

// pikoConfigCore is gitConfigCore as piko reads the text, and whether it finds a line git rejects.
func pikoConfigCore(text string) ([]string, bool) {
	all, bad := configSettings(text)
	var settings []string
	for _, s := range all {
		if s.Section == "core" && !s.HasSubsection && (s.Name == "worktree" || s.Name == "fsmonitor") {
			settings = append(settings, "core."+s.Name+"\n"+s.Value)
		}
	}
	return settings, bad
}

// A repository's config is read as git 2.56 reads it, which git reports for each: a comment ends with its line, a backslash before the newline included, a backslash continues only a value, a value ends at a NUL, and CRLF ends a line.
func TestConfigReadsLikeGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	root := fspath.Canonicalize(t.TempDir())
	tree := filepath.Join(root, "tree")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	half := len(tree) / 2
	for name, body := range map[string]string{
		"c1":        "[core]\n# note \\\n[core]\n\tworktree = TREE\n",
		"c2":        "[core]\n\tworktree = TREE\x00/nowhere\n",
		"c3":        "# note \\\n[core]\n\tfsmonitor = touch ran-c3; false\n",
		"c4":        "[core]\n\tbare = false ; note \\\n\tfsmonitor = touch ran-c4; false\n",
		"c5":        "[x]\n# note \\\n[core]\n\tworktree = TREE\n",
		"c6":        "[x]\n# note \\\n[core]\n\tfsmonitor = touch ran-c6; false\n",
		"c7":        "[core]\n\tbare = false ; note \\\n\tworktree = TREE\n",
		"hash":      "[core]\n\tbare = false # note \\\n\tworktree = TREE\n",
		"quoted":    "[x]\n\ty = \"a ; b\" ; note \\\n[core]\n\tworktree = TREE\n",
		"continued": "[core]\n\tworktree = " + tree[:half] + "\\\n" + tree[half:] + "\n",
		"inquotes":  "[core]\n\tworktree = \"" + tree[:half] + "\\\n" + tree[half:] + "\"\n",
		"crlf":      "[core]\r\n\tbare = false ; note \\\r\n\tworktree = TREE\r\n",
		"header":    "[x] # note \\\n[core] worktree = TREE\n",
	} {
		repo := filepath.Join(root, name)
		runGitIn(t, root, "init", "-q", name)
		config := filepath.Join(repo, ".git", "config")
		f, err := os.OpenFile(config, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(strings.ReplaceAll(body, "TREE", tree)); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		text, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		gitReads, ok := gitConfigCore(t, config)
		if pikoReads, bad := pikoConfigCore(string(text)); !ok || bad || !slices.Equal(pikoReads, gitReads) {
			t.Errorf("%s: piko reads %q, rejecting a line %v; git reads %q, accepting it %v", name, pikoReads, bad, gitReads, ok)
		}
		dirs, unread := ConfiguredWorkTrees(filepath.Join(repo, ".git"), "", nil)
		if top := fspath.Canonicalize(runGitIn(t, repo, "rev-parse", "--show-toplevel")); top != repo && !slices.Contains(dirs, top) || unread != "" {
			t.Errorf("%s: git takes %s for the working tree; piko lists %q, unread %q", name, top, dirs, unread)
		}
		for _, setting := range gitReads {
			if key, value, _ := strings.Cut(setting, "\n"); key == "core.fsmonitor" {
				entries, _ := ConfigEntries(config)
				if !slices.Contains(entries, ConfigEntry{Key: key, Value: value}) {
					t.Errorf("%s: git reads core.fsmonitor %q; ConfigEntries reads %v", name, value, entries)
				}
			}
		}
	}
}

// Configs made of pieces that test where a line ends, read by piko and by git, set the same core.worktree and core.fsmonitor, and git rejects exactly the ones piko finds a bad line in.
func TestConfigReadsLikeGitForGeneratedConfigs(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	// lines git takes, mostly, and rare ones it rejects.
	lines := []string{
		"[core]", "[Core]", `[core "x"]`, "[core.x]", "[x]", "[core] worktree = a", "\tworktree = b", `worktree="c d" ; e`, "WorkTree = f # g",
		`worktree = h\`, `worktree = "i\"j"`, `worktree = "k`, `l"`, "#", ";", " ", "", "# note \\", "; note \\", "bare = false ; note \\",
		"bare = false # x \\", `y = "a;b" \`, "fsmonitor = m", `fsmonitor = "n;o"`, "worktree = p\x00q", "worktree = r\\ts", "worktree",
		"worktree =", "worktree = u \\", " v", "worktree = w\r", "\r", "x = \\", "worktree = y", "fsmonitor", "worktree\t= z", "\xef\xbb\xbf",
	}
	rare := []string{"[core", "[ core]", "[]", `\`, "\x00", "1x = y", "-x = y", "\vworktree = b", "\xef\xbb", "worktree = t\\x"}
	endings := []string{"\n", "\r\n", "\\\n", "\\\r\n", ""}
	path := filepath.Join(t.TempDir(), "config")
	rng := rand.New(rand.NewPCG(3, 4))
	for range 400 {
		var b strings.Builder
		if rng.IntN(5) > 0 {
			b.WriteString("[core]\n")
		}
		for range 1 + rng.IntN(6) {
			if rng.IntN(8) == 0 {
				b.WriteString(rare[rng.IntN(len(rare))])
			} else {
				b.WriteString(lines[rng.IntN(len(lines))])
			}
			b.WriteString(endings[rng.IntN(len(endings))])
		}
		text := b.String()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		gitReads, ok := gitConfigCore(t, path)
		pikoReads, bad := pikoConfigCore(text)
		if bad == ok || ok && !slices.Equal(pikoReads, gitReads) {
			t.Errorf("%q: piko reads %q, rejecting a line %v; git reads %q, accepting it %v", text, pikoReads, bad, gitReads, ok)
		}
	}
}

func runGitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return strings.TrimSpace(gitOutputIn(t, dir, args...))
}

func gitOutputIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v in %s: %v", args, dir, err)
	}
	return string(out)
}
