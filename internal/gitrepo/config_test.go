package gitrepo

import (
	"fmt"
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
