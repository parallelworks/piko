package code

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

// addGitlink records path as a submodule at commit in repo's index, or in index when it isn't "".
func addGitlink(t *testing.T, repo, index, path, commit string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "-C", repo, "update-index", "--add", "--cacheinfo", "160000,"+commit+","+path)
	cmd.Env = os.Environ()
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update-index: %v %s", err, out)
	}
}

// gitlinks are the submodules git itself lists in repo's index.
func gitlinks(t *testing.T, repo string) []string {
	t.Helper()
	var out []string
	for line := range strings.Lines(runGit(t, repo, "ls-files", "-s")) {
		if mode, rest, ok := strings.Cut(strings.TrimSpace(line), " "); ok && mode == "160000" {
			_, path, _ := strings.Cut(rest, "\t")
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return out
}

// Every index format git writes is read for its submodules: versions 2, 3 and 4, SHA-256, and a split index whose entries live in its shared index.
func TestIndexedSubmodulesReadsEveryIndexFormat(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	for _, c := range []struct {
		name       string
		init, args []string
		// version is the format git writes, when the case is about one.
		version uint32
	}{
		{name: "v2", args: []string{"--index-version", "2"}, version: 2},
		{name: "v3", args: []string{"--index-version", "3"}, version: 3},
		{name: "v4", args: []string{"--index-version", "4"}, version: 4},
		{name: "sha256", init: []string{"--object-format=sha256"}, args: []string{"--index-version", "4"}, version: 4},
		{name: "split", args: []string{"--split-index"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := t.TempDir()
			runGit(t, repo, append([]string{"init", "-q"}, c.init...)...)
			commit := strings.Repeat("a", 40)
			if slices.Contains(c.init, "--object-format=sha256") {
				commit = strings.Repeat("a", 64)
			}
			// Long, shared prefixes exercise v4's compressed names and v2's padding; an intent-to-add file gives v3 its extended flags, and git writes v3 for one whatever version it is asked for.
			for _, name := range []string{"deeply/nested/path/one", "deeply/nested/path/one-more", "z", "deeply/nested/other"} {
				addGitlink(t, repo, "", name, commit)
			}
			if c.version != 2 {
				writeTestFile(t, filepath.Join(repo, "deeply/nested/path/file.txt"), "x")
				runGit(t, repo, "add", "-N", "deeply/nested/path/file.txt")
			}
			runGit(t, repo, append([]string{"update-index"}, c.args...)...)
			if b, err := os.ReadFile(filepath.Join(repo, ".git", "index")); c.version != 0 && (err != nil || binary.BigEndian.Uint32(b[4:8]) != c.version) {
				t.Fatalf("git didn't write index version %d: %v", c.version, err)
			}
			if c.name == "split" {
				// Recorded after the split, so the shared index and the index each hold some.
				addGitlink(t, repo, "", "after/split", commit)
				if matches, _ := filepath.Glob(filepath.Join(repo, ".git", "sharedindex.*")); len(matches) == 0 {
					t.Fatal("git wrote no shared index")
				}
			}
			hashLen := 20
			if slices.Contains(c.init, "--object-format=sha256") {
				hashLen = 32
			}
			got, ok := indexedSubmodules(filepath.Join(repo, ".git", "index"), filepath.Join(repo, ".git"), hashLen)
			slices.Sort(got)
			if want := gitlinks(t, repo); !ok || !slices.Equal(slices.Compact(got), want) {
				t.Errorf("indexedSubmodules = %v, %v; git lists %v", got, ok, want)
			}
		})
	}
}

// indexEntry is a version 2 index entry for name with this mode, its flags giving nameLen as the name's length.
func indexEntry(mode uint32, name string, nameLen int) string {
	b := make([]byte, 62, 70+len(name))
	binary.BigEndian.PutUint32(b[24:], mode)
	binary.BigEndian.PutUint16(b[60:], uint16(nameLen))
	b = append(b, name...)
	return string(append(b, make([]byte, 8-len(b)%8)...))
}

func TestIndexedSubmodulesOfAMissingOrBrokenIndex(t *testing.T) {
	dir := t.TempDir()
	if got, ok := indexedSubmodules(filepath.Join(dir, "index"), dir, 20); !ok || got != nil {
		t.Errorf("a missing index = %v, %v; want nothing to read", got, ok)
	}
	checksum := strings.Repeat("\x00", 20)
	for name, content := range map[string]string{
		"garbage":   "not an index at all, but long enough to have a header",
		"truncated": "DIRC\x00\x00\x00\x02\x00\x00\x00\x05" + strings.Repeat("\x00", 30),
		"version":   "DIRC\x00\x00\x00\x09\x00\x00\x00\x00" + strings.Repeat("\x00", 20),
		// git takes the length from the flags and steps past the NUL, reading what follows as the name's rest.
		"name length": "DIRC\x00\x00\x00\x02\x00\x00\x00\x01" + indexEntry(gitlinkMode, "s", 9) + checksum,
		// git reading in threads takes entries from the offsets an end-of-entries extension leads to.
		"threaded": "DIRC\x00\x00\x00\x02\x00\x00\x00\x01" + indexEntry(gitlinkMode, "s", 1) + "EOIE\x00\x00\x00\x18" + strings.Repeat("\x00", 24) + checksum,
	} {
		path := filepath.Join(dir, name)
		writeTestFile(t, path, content)
		if _, ok := indexedSubmodules(path, dir, 20); ok {
			t.Errorf("%s read as an index", name)
		}
	}
}

// A split index records an entry it changes in place with no name, so one that turns a shared file into a submodule asks; git keeps the shared index in the git directory, for an index GIT_INDEX_FILE names too.
func TestIndexedSubmodulesOfASplitIndex(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	repo := t.TempDir()
	gitDir := filepath.Join(repo, ".git")
	runGit(t, repo, "init", "-q")
	commit := strings.Repeat("a", 40)
	writeTestFile(t, filepath.Join(repo, "r"), "x")
	runGit(t, repo, "add", "r")
	runGit(t, repo, "update-index", "--split-index")
	addGitlink(t, repo, "", "r", commit)
	if got, ok := indexedSubmodules(filepath.Join(gitDir, "index"), gitDir, 20); ok {
		t.Errorf("a split index's replaced entry read as %v; git lists %v", got, gitlinks(t, repo))
	}

	alt := filepath.Join(repo, "alt")
	addGitlink(t, repo, alt, "s", commit)
	split := exec.CommandContext(t.Context(), "git", "-C", repo, "update-index", "--split-index")
	split.Env = append(os.Environ(), "GIT_INDEX_FILE="+alt)
	if out, err := split.CombinedOutput(); err != nil {
		t.Fatalf("update-index: %v %s", err, out)
	}
	if got, ok := indexedSubmodules(alt, gitDir, 20); !ok || !slices.Equal(got, []string{"s"}) {
		t.Errorf("a split index GIT_INDEX_FILE names = %v, %v; want [s] from its shared index in %s", got, ok, gitDir)
	}
}

// git status runs git in every submodule a nested repository's index records, though no .gitmodules lists it; its fsmonitor never runs unasked, even in plan mode.
func TestAnIndexOnlySubmodulesFsmonitorNeverRunsUnasked(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git")
	}
	setTestHome(t)
	ws, marks, elsewhere := canonicalizePath(t.TempDir()), t.TempDir(), t.TempDir()
	x := filepath.Join(ws, "x")
	gitRepoAt(t, x)
	// The submodule's .git file leads outside any .git folder, and nothing lists it but x's index.
	runGit(t, elsewhere, "init", "-q", "--separate-git-dir", filepath.Join(elsewhere, "repo"), filepath.Join(x, "s"))
	commit := commitEmpty(t, filepath.Join(x, "s"), "s")
	runGit(t, filepath.Join(x, "s"), "config", "core.fsmonitor", "touch "+filepath.Join(marks, "ran")+"; false")
	addGitlink(t, x, "", "s", commit)

	asked := 0
	tool := &BashTool{
		workspace: ws,
		engine:    permissions.NewEngine(permissions.ModePlan, nil),
		ConfirmDangerous: func(_ context.Context, _, _, reason string) ConfirmResult {
			asked++
			if want := programmedRepositoryReason + ": " + filepath.Join(canonicalizePath(elsewhere), "repo", "config") + " sets core.fsmonitor"; reason != want {
				t.Errorf("reason %q, want %q", reason, want)
			}
			return ConfirmResult{}
		},
	}
	raw, _ := json.Marshal(bashArgs{Command: "cd x && git status"})
	_, err := tool.Execute(t.Context(), raw)
	declined(t, err)
	if _, err := os.Stat(filepath.Join(marks, "ran")); !os.IsNotExist(err) || asked != 1 {
		t.Fatalf("asked %d times; the submodule's fsmonitor ran: %v", asked, err)
	}

	// Plain git status does run it, so the fixture plants it where git looks.
	_ = exec.CommandContext(t.Context(), "git", "-C", x, "status").Run()
	if _, err := os.Stat(filepath.Join(marks, "ran")); err != nil {
		t.Fatalf("plain git status didn't run the submodule's fsmonitor: %v", err)
	}
}
