package gitindex

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			t.Fatalf("git %v: %v %s", args, err, exit.Stderr)
		}
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func updateGitlink(t *testing.T, repo, path, commit string) {
	t.Helper()
	runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+commit+","+path)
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
func TestSubmodulesReadsEveryIndexFormat(t *testing.T) {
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
			gitDir := filepath.Join(repo, ".git")
			index := filepath.Join(gitDir, "index")
			runGit(t, repo, append([]string{"init", "-q"}, c.init...)...)
			hashLen := 20
			if slices.Contains(c.init, "--object-format=sha256") {
				hashLen = 32
			}
			commit := strings.Repeat("a", 2*hashLen)
			// Long, shared prefixes exercise v4's compressed names and v2's padding; an intent-to-add file gives v3 its extended flags, and git writes v3 for one whatever version it is asked for.
			for _, name := range []string{"deeply/nested/path/one", "deeply/nested/path/one-more", "z", "deeply/nested/other"} {
				updateGitlink(t, repo, name, commit)
			}
			if c.version != 2 {
				writeTestFile(t, filepath.Join(repo, "deeply/nested/path/file.txt"), "x")
				runGit(t, repo, "add", "-N", "deeply/nested/path/file.txt")
			}
			runGit(t, repo, append([]string{"update-index"}, c.args...)...)
			if c.version != 0 {
				if b, err := os.ReadFile(index); err != nil || len(b) < 8 || binary.BigEndian.Uint32(b[4:8]) != c.version {
					t.Fatalf("git didn't write index version %d: %v", c.version, err)
				}
			}
			if c.name == "split" {
				// Recorded after the split, so the shared index and the index each hold some.
				updateGitlink(t, repo, "after/split", commit)
			}
			base := runGit(t, repo, "rev-parse", "--shared-index-path")
			var wantShared string
			if base != "" {
				wantShared = strings.TrimPrefix(filepath.Base(base), "sharedindex.")
			} else if c.name == "split" {
				t.Fatal("git wrote no shared index")
			}
			if got, ok := SharedIndex(index, hashLen); !ok || got != wantShared {
				t.Errorf("SharedIndex = %q, %v; want %q, true", got, ok, wantShared)
			}
			got, ok := Submodules(index, gitDir, hashLen)
			slices.Sort(got)
			if want := gitlinks(t, repo); !ok || !slices.Equal(slices.Compact(got), want) {
				t.Errorf("Submodules = %v, %v; git lists %v", got, ok, want)
			}
		})
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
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

func TestSubmodulesOfAMissingOrBrokenIndex(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{filepath.Join(dir, "missing"), dir} {
		if got, ok := Submodules(path, dir, 20); !ok || got != nil {
			t.Errorf("Submodules(%q) = %v, %v; want nothing to read", path, got, ok)
		}
		if got, ok := SharedIndex(path, 20); !ok || got != "" {
			t.Errorf("SharedIndex(%q) = %q, %v; want nothing to read", path, got, ok)
		}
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
		if _, ok := Submodules(path, dir, 20); ok {
			t.Errorf("%s read as an index", name)
		}
	}
}

// A split index records an entry it changes in place with no name, so one that turns a shared file into a submodule asks; git keeps the shared index in the git directory, for an index GIT_INDEX_FILE names too.
func TestSubmodulesOfASplitIndex(t *testing.T) {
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
	updateGitlink(t, repo, "r", commit)
	if got, ok := Submodules(filepath.Join(gitDir, "index"), gitDir, 20); ok {
		t.Errorf("a split index's replaced entry read as %v; git lists %v", got, gitlinks(t, repo))
	}

	alt := filepath.Join(repo, "alt")
	t.Setenv("GIT_INDEX_FILE", alt)
	updateGitlink(t, repo, "s", commit)
	runGit(t, repo, "update-index", "--split-index")
	if got, ok := Submodules(alt, gitDir, 20); !ok || !slices.Equal(got, []string{"s"}) {
		t.Errorf("a split index GIT_INDEX_FILE names = %v, %v; want [s] from its shared index in %s", got, ok, gitDir)
	}
}
