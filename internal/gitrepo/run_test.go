package gitrepo

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testhome"
)

// Output runs no program a repository names, each of which the same git runs without owngit's options.
func TestOutputRunsNoProgramARepositoryNames(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git and sh")
	}
	testhome.Set(t)
	script := func(t *testing.T, path, content string) {
		testhome.WriteFile(t, path, "#!/bin/sh\n"+content+"\n")
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	repository := func(t *testing.T, dir string) {
		testhome.InitGit(t, dir)
		testhome.WriteFile(t, filepath.Join(dir, "f"), "a\n")
		testhome.Git(t, dir, "add", "f")
	}
	for _, tc := range []struct {
		name string
		// plant makes dir a folder that names mark, a shell command, as a program for git to run.
		plant   func(t *testing.T, dir, mark string)
		read    []string
		refused bool
	}{
		{name: "an fsmonitor", read: []string{"status", "--porcelain"}, plant: func(t *testing.T, dir, mark string) {
			repository(t, dir)
			testhome.Git(t, dir, "config", "core.fsmonitor", mark+"; false")
		}},
		{name: "a hook in the hooks folder", read: []string{"status", "--porcelain"}, plant: func(t *testing.T, dir, mark string) {
			repository(t, dir)
			script(t, filepath.Join(dir, ".git", "hooks", "post-index-change"), mark)
		}},
		{name: "a hook set in config", read: []string{"status", "--porcelain"}, plant: func(t *testing.T, dir, mark string) {
			repository(t, dir)
			testhome.Git(t, dir, "config", "hook.probe.command", mark)
			testhome.Git(t, dir, "config", "hook.probe.event", "post-index-change")
			if err := exec.CommandContext(t.Context(), "git", "-C", dir, "hook", "list", "post-index-change").Run(); err != nil {
				t.Skip("this git runs no hook set in config")
			}
		}},
		{name: "a program that checks signatures", read: []string{"log", "-1"}, plant: func(t *testing.T, dir, mark string) {
			repository(t, dir)
			testhome.CommitSigned(t, dir)
			gpg := filepath.Join(t.TempDir(), "gpg")
			script(t, gpg, mark+"; exit 1")
			testhome.Git(t, dir, "config", "gpg.program", gpg)
			testhome.Git(t, dir, "config", "log.showSignature", "true")
		}},
		{name: "a folder shaped like a bare repository", read: []string{"status", "--porcelain"}, refused: true, plant: func(t *testing.T, dir, mark string) {
			testhome.RequireGitSafeBare(t)
			testhome.WriteFile(t, filepath.Join(dir, "HEAD"), "ref: refs/heads/main\n")
			testhome.WriteFile(t, filepath.Join(dir, "objects", ".keep"), "")
			testhome.WriteFile(t, filepath.Join(dir, "refs", "heads", ".keep"), "")
			// Git reads the work tree only from a config that names its format version.
			testhome.WriteFile(t, filepath.Join(dir, "config"), "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tworktree = "+dir+"\n\tfsmonitor = \""+mark+"; false\"\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, marked := t.TempDir(), filepath.Join(t.TempDir(), "marked")
			tc.plant(t, dir, "touch "+marked)
			ran := func() bool {
				_, err := os.Stat(marked)
				return err == nil
			}
			// git status writes the index, and runs the hook for that, once a file's times differ from the index's.
			retime := func(sec int64) {
				if err := os.Chtimes(filepath.Join(dir, "f"), time.Unix(sec, 0), time.Unix(sec, 0)); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}

			retime(1e9)
			if _, err := Output(t.Context(), dir, tc.read...); (err != nil) != tc.refused {
				t.Errorf("git %v = %v, want it refused: %v", tc.read, err, tc.refused)
			}
			if ran() {
				t.Errorf("git %v ran what the repository names", tc.read)
			}

			retime(2e9)
			plain := exec.CommandContext(t.Context(), "git", tc.read...)
			plain.Dir = dir
			if out, err := plain.CombinedOutput(); !ran() {
				if tc.refused && strings.Contains(string(out), "safe.bareRepository") {
					t.Skip("git refuses such a folder here without the options too")
				}
				t.Errorf("without the options, git %v ran nothing, so the test shows nothing: %v %s", tc.read, err, out)
			}
		})
	}
}
