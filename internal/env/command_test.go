package env

import (
	"slices"
	"testing"
)

func TestWithoutMallocDebug(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"MallocStackLogging=1",
		"HOME=/root",
		"MallocScribble=1",
		"MallocNanoZone=0",
		"MALLOC_CHECK_=1", // glibc: all-caps, must be kept
	}
	got := withoutMallocDebug(in)

	want := []string{"PATH=/usr/bin", "HOME=/root", "MALLOC_CHECK_=1"}
	if !slices.Equal(got, want) {
		t.Errorf("withoutMallocDebug() = %v, want %v", got, want)
	}
}
