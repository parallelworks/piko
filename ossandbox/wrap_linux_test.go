//go:build linux

package ossandbox

import (
	"errors"
	"testing"
)

func TestAvailableNeedsANetworkOfItsOwn(t *testing.T) {
	// Settle the real probe first, so the fixture below is what it returns.
	_, _ = bubblewrap(t.Context())
	host, err := bwrapProbe.host, bwrapProbe.err
	t.Cleanup(func() { bwrapProbe.host, bwrapProbe.err = host, err })

	bwrapProbe.host, bwrapProbe.err = bwrapHost{path: "/usr/bin/bwrap"}, nil
	if m, err := Available(t.Context()); m != "" || !errors.Is(err, errNoNetworkNamespace) {
		t.Errorf("without network namespaces: Available() = %q, %v; want no sandbox", m, err)
	}
	bwrapProbe.host.network = true
	if m, err := Available(t.Context()); m != MethodBwrap || err != nil {
		t.Errorf("with network namespaces: Available() = %q, %v; want %q", m, err, MethodBwrap)
	}
}
