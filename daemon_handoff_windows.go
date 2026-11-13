package code

import (
	"context"
	"errors"
	"net"
)

// Windows cannot pass a listening socket to a child, so an updated daemon
// there is replaced once it is idle.

const handoffSupported = false

type takeover struct {
	listener net.Listener
	socket   string
	aliases  []net.Listener
}

func inheritTakeover() (*takeover, error) { return nil, nil }

func (*takeover) signalReady() {}

func startSuccessor(context.Context, string, net.Listener, []net.Listener) (<-chan error, error) {
	return nil, errors.New("handing the daemon over is not supported on Windows")
}
