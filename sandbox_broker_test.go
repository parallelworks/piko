package code

import (
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/ossandbox"
	"github.com/parallelworks/core/cmd/cli/cmd/code/registrybroker"
)

type fixtureBroker struct {
	http.HandlerFunc
	closed bool
}

func (b *fixtureBroker) CloseIdleConnections() { b.closed = true }

func TestSandboxBrokerRefusesPolicy(t *testing.T) {
	for name, tc := range map[string]struct {
		method ossandbox.Method
		p      ossandbox.Policy
	}{
		"Linux":          {ossandbox.MethodBwrap, ossandbox.Policy{StateDir: "/state"}},
		"no state":       {ossandbox.MethodSeatbelt, ossandbox.Policy{}},
		"IP networking":  {ossandbox.MethodSeatbelt, ossandbox.Policy{StateDir: "/state", Network: true}},
		"host loopback":  {ossandbox.MethodSeatbelt, ossandbox.Policy{StateDir: "/state", Localhost: true}},
		"another socket": {ossandbox.MethodSeatbelt, ossandbox.Policy{StateDir: "/state", Sockets: []string{"/socket"}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, close, err := startSandboxBroker(t.Context(), tc.method, &tc.p, &fixtureBroker{}); err == nil {
				_ = close()
				t.Fatal("unexpected broker")
			}
		})
	}
}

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
	cmd := newSandboxCmdWithBroker(func(registrybroker.Policy) sandboxBrokerHandler { t.Fatal("created broker for --print"); return nil })
	cmd.SetArgs([]string{"--print", "--registry-access", "--", "true"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.ExecuteContext(t.Context()); err == nil {
		t.Fatal("--print must not start or advertise a broker")
	}
}
