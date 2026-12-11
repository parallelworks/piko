package claudecode

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testrace"
)

func TestMain(m *testing.M) {
	testrace.NoExitSleep()
	// privateDir writes pw's state, which no test writes the developer's own of.
	state, err := os.MkdirTemp("", "pw-claudecode-test-state-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = os.Setenv("XDG_STATE_HOME", state) //nolint:forbidigo // TestMain has no t; set once before any test runs, and t.Setenv restores to it
	code := m.Run()
	_ = os.RemoveAll(state)
	os.Exit(code)
}

func allowClaude(context.Context) error { return nil }
