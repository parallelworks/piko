package claudecode

import (
	"context"
	"os"
	"testing"

	"github.com/parallelworks/core/internal/testrace"
)

func TestMain(m *testing.M) {
	testrace.NoExitSleep()
	os.Exit(m.Run())
}

func allowClaude(context.Context) error { return nil }
