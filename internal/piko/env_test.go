package piko

import (
	"strings"
	"testing"
	"time"
)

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
