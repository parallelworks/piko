package code

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanRepoURL(t *testing.T) {
	cases := []struct {
		name string
		url  string
		want string
	}{
		{"ssh", "git@github.com:parallelworks/core.git", "parallelworks/core"},
		{"ssh no git suffix", "git@github.com:parallelworks/core", "parallelworks/core"},
		{"https", "https://github.com/parallelworks/core.git", "parallelworks/core"},
		{"https plain", "https://github.com/parallelworks/core", "parallelworks/core"},
		{"ssh proto", "ssh://git@gitlab.com/org/repo.git", "org/repo"},
		{"local path", "/Users/me/src/core.git", "core"},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cleanRepoURL(tc.url); got != tc.want {
				t.Errorf("cleanRepoURL(%q) = %q, want %q", tc.url, got, tc.want)
			}
		})
	}
}

// TestGitRepoBannerInRepo runs against the real worktree (this repo), which is
// guaranteed to be a git repo during CI. It asserts the banner shows the repo
// name and the current branch.
func TestGitRepoBannerInRepo(t *testing.T) {
	// This test file lives in the worktree; the repo root is two levels up.
	workspace, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}

	line := gitRepoBanner(t.Context(), workspace)
	if line == "" {
		t.Fatal("expected a non-empty banner line inside a git repo")
	}
	// The current branch is checked out, so the rev-parse must resolve it.
	if branch := gitBranch(t.Context(), workspace); branch != "" && !strings.Contains(line, branch) {
		t.Errorf("banner line should mention the branch %q:\n%s", branch, line)
	}
	// The repo name derived from the remote should appear.
	if repo := gitRemoteRepo(t.Context(), workspace); repo != "" && !strings.Contains(line, repo) {
		t.Errorf("banner line should mention the repo %q:\n%s", repo, line)
	}
}

func TestPlatformBanner(t *testing.T) {
	if got := platformBanner(""); got != "" {
		t.Errorf("platformBanner(\"\") = %q, want empty", got)
	}
	line := platformBanner("dev.canary.example.com")
	if !strings.Contains(line, "dev.canary.example.com") {
		t.Errorf("banner line should name the host:\n%s", line)
	}
}
