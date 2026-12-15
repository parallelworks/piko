package env

import (
	"slices"
	"testing"
)

func TestMerge(t *testing.T) {
	base := []string{"Z=one=two", "PATH=old", "A=", "PATH=other"}
	before := slices.Clone(base)
	got := Merge(base, func(name string) bool { return name == "PATH" }, map[string]string{"PATH": "new", "HOME": "/tmp"})
	want := []string{"Z=one=two", "A=", "HOME=/tmp", "PATH=new"}
	if !slices.Equal(got, want) {
		t.Fatalf("Merge() = %q, want %q", got, want)
	}
	if !slices.Equal(base, before) {
		t.Fatalf("Merge changed base to %q", base)
	}
}
