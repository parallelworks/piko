package code

import (
	"slices"
	"strings"
	"testing"
	"time"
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

// runShellCommand must not pass macOS malloc debug vars to the child, or the
// child's malloc diagnostics get captured into the tool output.
func TestRunShellCommandScrubsMallocEnv(t *testing.T) {
	t.Setenv("MallocStackLogging", "1")

	out, err := runShellCommand(t.Context(), t.TempDir(), "bash",
		`printf '%s' "${MallocStackLogging-unset}"`, 10*time.Second, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "unset" {
		t.Errorf("child saw MallocStackLogging; got %q, want %q", out, "unset")
	}
}
