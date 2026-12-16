package piko

import (
	"io"
	"slices"
	"testing"

	"github.com/parallelworks/piko/internal/registrybroker"
	"github.com/parallelworks/piko/internal/sandboxbroker"
)

func TestSandboxBrokerFlagsBelongToChildAfterCommand(t *testing.T) {
	for _, prefix := range [][]string{nil, {"--"}} {
		cmd := newSandboxCmd()
		args := []string{"child", "--github-read", "--registry-access"}
		if err := cmd.ParseFlags(slices.Concat(prefix, args)); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(cmd.Flags().Args(), args) || cmd.Flags().Changed("github-read") || cmd.Flags().Changed("registry-access") {
			t.Fatal("sandbox consumed its child's access flags")
		}
	}
}

func TestSandboxBrokerPrintRefused(t *testing.T) {
	cmd := newSandboxCmdWithBroker(func(registrybroker.Policy) sandboxbroker.Handler { t.Fatal("created broker for --print"); return nil })
	cmd.SetArgs([]string{"--print", "--registry-access", "--", "true"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.ExecuteContext(t.Context()); err == nil {
		t.Fatal("--print must not start or advertise a broker")
	}
}
