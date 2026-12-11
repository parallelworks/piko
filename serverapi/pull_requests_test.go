package serverapi

import "testing"

func TestParsePullRequestURL(t *testing.T) {
	for _, tt := range []struct {
		url   string
		want  PullRequestRef
		label string
		noun  string
	}{
		{
			url:   "https://github.com/example/repo/pull/23375",
			want:  PullRequestRef{Forge: ForgeGitHub, Host: "github.com", Repo: "example/repo", Number: "23375"},
			label: "example/repo#23375",
			noun:  "pull request",
		},
		{
			url:   "https://gitlab.com/example/repo/-/merge_requests/12",
			want:  PullRequestRef{Forge: ForgeGitLab, Host: "gitlab.com", Repo: "example/repo", Number: "12"},
			label: "example/repo!12",
			noun:  "merge request",
		},
		{
			url:   "https://gitlab.example.com/hpc/solvers/mesh.tools/-/merge_requests/7",
			want:  PullRequestRef{Forge: ForgeGitLab, Host: "gitlab.example.com", Repo: "hpc/solvers/mesh.tools", Number: "7"},
			label: "hpc/solvers/mesh.tools!7",
			noun:  "merge request",
		},
		{
			url:   "http://gitlab.internal:8929/hpc/mesh/-/merge_requests/7",
			want:  PullRequestRef{Forge: ForgeGitLab, Host: "gitlab.internal", Port: "8929", Repo: "hpc/mesh", Number: "7"},
			label: "hpc/mesh!7",
			noun:  "merge request",
		},
	} {
		got, ok := ParsePullRequestURL(tt.url)
		if !ok || got != tt.want {
			t.Errorf("ParsePullRequestURL(%q) = %+v, %v; want %+v", tt.url, got, ok, tt.want)
		}
		if got.Label() != tt.label || got.Noun() != tt.noun {
			t.Errorf("%q reads as %s %q, want %s %q", tt.url, got.Noun(), got.Label(), tt.noun, tt.label)
		}
	}
}

func TestParsePullRequestURLAdmitsOnlyAPlainOne(t *testing.T) {
	for _, url := range []string{
		"",
		"--repo=attacker/repo",
		"https://github.com/example/repo",
		"https://example.com/example/repo/pull/1",
		"http://github.com/example/repo/pull/1",
		"https://github.com/example/repo/pull/1/files",
		"x https://github.com/example/repo/pull/1",
		"https://github.com/evil\x1b]0;x\x07/r/pull/1",
		"https://gitlab.com/core/-/merge_requests/1",
		"https://gitlab.com/example/repo/-/merge_requests/new",
		"https://gitlab.com/example/repo/-/merge_requests/1/diffs",
		"https://gitlab.com/example/repo/-/merge_requests/1?tab=notes",
		"https://gitlab.com/example/repo/-/issues/1",
		"https://-gitlab.com/example/repo/-/merge_requests/1",
		"https://user:token@gitlab.com/example/repo/-/merge_requests/1",
		"https://gitlab.com/example/repo\x1b[2J/-/merge_requests/1",
		"ssh://gitlab.com/example/repo/-/merge_requests/1",
	} {
		if got, ok := ParsePullRequestURL(url); ok {
			t.Errorf("ParsePullRequestURL(%q) = %+v, want none", url, got)
		}
	}
}
