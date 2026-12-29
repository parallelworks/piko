package testhome

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
)

// Git runs git in dir and returns what it prints, without its warnings. The test fails if git does.
func Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v %s%s", args, err, out, &stderr)
	}
	return strings.TrimSpace(string(out))
}

// InitGit makes a repository with one empty commit in dir, which exists, and skips the test where git can't.
func InitGit(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git unavailable: %v %s", err, out)
		}
	}
}

// CommitEmpty makes an empty commit in dir and returns its hash.
func CommitEmpty(t *testing.T, dir, message string) string {
	t.Helper()
	Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", message)
	return Git(t, dir, "rev-parse", "HEAD")
}

// CommitSigned commits what the index holds, on top of HEAD, with a signature no program made, which git runs gpg.program to check.
func CommitSigned(t *testing.T, dir string) {
	t.Helper()
	commit := filepath.Join(t.TempDir(), "commit")
	WriteFile(t, commit, "tree "+Git(t, dir, "write-tree")+"\nparent "+Git(t, dir, "rev-parse", "HEAD")+"\nauthor t <t@t> 0 +0000\ncommitter t <t@t> 0 +0000\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n x\n -----END PGP SIGNATURE-----\n\nsigned\n")
	Git(t, dir, "update-ref", "HEAD", Git(t, dir, "hash-object", "-t", "commit", "-w", commit))
}

// RequireGitSafeBare skips unless git reads safe.bareRepository, which came in 2.38.
func RequireGitSafeBare(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs bash")
	}
	out, err := exec.CommandContext(t.Context(), "git", "--version").Output()
	if err != nil {
		t.Skip("needs git")
	}
	m := regexp.MustCompile(`(\d+)\.(\d+)`).FindStringSubmatch(string(out))
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major < 2 || major == 2 && minor < 38 {
		t.Skipf("git %s.%s predates safe.bareRepository", m[1], m[2])
	}
}

// RepoAt makes a repository with no commits at dir, making dir too, with config set from pairs of key and value.
func RepoAt(t *testing.T, dir string, pairs ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	Git(t, dir, "init", "-q")
	for i := 0; i+1 < len(pairs); i += 2 {
		Git(t, dir, "config", pairs[i], pairs[i+1])
	}
}

// WriteHook writes a git hook that does nothing to dir. Without an executable bit in mode, git ignores it.
func WriteHook(t *testing.T, dir, name string, mode os.FileMode) {
	t.Helper()
	WriteFile(t, filepath.Join(dir, name), "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
		t.Fatal(err)
	}
}

// ProgrammedRepo is a repository with the user's own setup: an fsmonitor, a pre-commit hook in .git/hooks, and husky's hooks in the working tree.
func ProgrammedRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and hooks by their executable bit")
	}
	ws := fspath.Canonicalize(t.TempDir())
	RepoAt(t, ws, "core.fsmonitor", ".git/hooks/fsmonitor-watchman", "core.hooksPath", ".husky")
	WriteHook(t, filepath.Join(ws, ".git", "hooks"), "pre-commit", 0o755)
	WriteHook(t, filepath.Join(ws, ".husky"), "pre-commit", 0o755)
	return ws
}
