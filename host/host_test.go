package host_test

import (
	"testing"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/host/hosttest"
	"github.com/stretchr/testify/require"
)

func TestCurrentNeedsSet(t *testing.T) {
	require.PanicsWithValue(t, "piko has no host: the program running it must call host.Set before running any of piko", func() { host.Current() })

	host.Set(hosttest.DevelopmentBuild)
	t.Cleanup(func() { host.Set(nil) })
	require.Equal(t, host.Host(hosttest.DevelopmentBuild), host.Current())
}
