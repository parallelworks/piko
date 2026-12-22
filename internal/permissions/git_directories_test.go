package permissions

import (
	"slices"
	"testing"
)

func TestGitDirectoriesFollowsGlobalOptionsLikeGit(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{args: []string{"status"}},
		{args: []string{"-C", "/a", "status"}, want: []string{"/a"}},
		{args: []string{"-C", "/a", "-C", "b", "log"}, want: []string{"/a", "/a/b"}},
		{args: []string{"-C", "sub", "--git-dir=../g", "log"}, want: []string{"/w/sub", "/w/g"}},
		{args: []string{"--work-tree", "/t", "diff"}, want: []string{"/t"}},
		{args: []string{"-c", "core.pager=cat", "--no-pager", "-C", "/a", "log"}, want: []string{"/a"}},
		// These take their value from the next word too.
		{args: []string{"--attr-source", "HEAD", "-C", "/a", "status"}, want: []string{"/a"}},
		{args: []string{"--config-env", "core.pager=P", "-C", "/a", "log"}, want: []string{"/a"}},
		{args: []string{"--shallow-file", "s", "-C", "/a", "log"}, want: []string{"/a"}},
		{args: []string{"--namespace", "n", "-C", "/a", "log"}, want: []string{"/a"}},
		{args: []string{"commit", "-C", "HEAD"}},
		{args: []string{"--", "-C", "/a"}},
		{args: []string{"-C"}},
	} {
		if got := GitDirectories(tc.args, "/w"); !slices.Equal(got, tc.want) {
			t.Errorf("GitDirectories(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}
