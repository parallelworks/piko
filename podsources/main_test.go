package podsources

import (
	"os"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/cmd/cli/cmd/code/host/hosttest"
)

func TestMain(m *testing.M) {
	host.Set(hosttest.DevelopmentBuild)
	os.Exit(m.Run())
}
