package claudecode

import (
	"os"
	"testing"

	"github.com/parallelworks/core/internal/testrace"
)

func TestMain(m *testing.M) {
	testrace.NoExitSleep()
	os.Exit(m.Run())
}
