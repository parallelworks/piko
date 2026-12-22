package shellscan

import (
	"maps"
	"slices"
	"testing"
)

// wrapperSyntaxes has the options of every wrapper gitWrappers names, and of no other, but xargs's, which permissions.XargsFills reads.
func TestWrapperSyntaxesCoverGitWrappers(t *testing.T) {
	want := slices.DeleteFunc(slices.Sorted(maps.Keys(gitWrappers)), func(name string) bool { return name == "xargs" })
	if got := slices.Sorted(maps.Keys(wrapperSyntaxes)); !slices.Equal(got, want) {
		t.Errorf("wrapperSyntaxes has options for %q, want %q", got, want)
	}
}
