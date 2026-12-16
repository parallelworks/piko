package sandboxbroker

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/parallelworks/piko/ossandbox"
)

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
			listen := func(context.Context, string) (net.Listener, error) {
				t.Error("attempted to listen with a non-isolated policy")
				return nil, errors.New("unexpected listener")
			}
			_, close, err := Start(t.Context(), tc.method, &tc.p, nil, listen, 0)
			if err == nil {
				_ = close()
				t.Fatal("unexpected broker")
			}
			if err.Error() != "registry access requires an isolated macOS Seatbelt policy" {
				t.Fatalf("wrong policy error: %v", err)
			}
		})
	}
}
