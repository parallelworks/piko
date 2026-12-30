package localsession

import (
	"os"
	"testing"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/host/hosttest"
)

func TestMain(m *testing.M) {
	host.Set(hosttest.DevelopmentBuild)
	os.Exit(m.Run())
}
