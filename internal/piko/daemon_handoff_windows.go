package piko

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

func (*successorRequest) start(context.Context, net.Listener, []net.Listener) (<-chan error, error) {
	return nil, errors.New("handing the daemon over is not supported on Windows")
}

func takeOverDaemon(context.Context) error {
	return errors.New("handing the daemon over is not supported on Windows")
}

// refusedBuild holds nothing here: no build is refused, and an open pw.exe
// could not be replaced.
type refusedBuild struct{}

func (*refusedBuild) refuse(string) {}

func (*refusedBuild) at(string) bool { return false }

func (*refusedBuild) release() {}
