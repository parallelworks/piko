package code

import (
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/host/hosttest"
	"github.com/stretchr/testify/require"
)

func TestAttachConnectsToTheResourceWithoutItsSession(t *testing.T) {
	platform := &hosttest.Platform{URL: "https://platform.test"}
	platform.Resolve("pwt_attach")
	resources := &hosttest.Resources{}
	h := hosttest.DevelopmentBuild
	h.Platform, h.Resources = platform, resources
	hosttest.Set(t, h)

	cmd := newAttachCmd()
	cmd.SetArgs([]string{"my-cluster/20260819-101500-ab12cd34"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	require.EqualError(t, cmd.ExecuteContext(t.Context()), "the test has no resource my-cluster to connect to")
	require.Equal(t, []string{"my-cluster"}, resources.SSHAsked())
}
