// Package sandboxbroker manages a command-scoped Unix socket for a sandbox.
package sandboxbroker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/parallelworks/piko/ossandbox"
	"golang.org/x/net/netutil"
)

const sandboxBrokerSocket = "PW_SANDBOX_BROKER_SOCKET"

type Handler interface {
	http.Handler
	CloseIdleConnections()
}

// Start grants p a private socket and returns a context and a cleanup function for the command.
func Start(parent context.Context, method ossandbox.Method, p *ossandbox.Policy, h Handler, listenOwnerOnly func(context.Context, string) (net.Listener, error), maxUnixSocketPath int) (context.Context, func() error, error) {
	if method != ossandbox.MethodSeatbelt || p.StateDir == "" || p.Network || p.Localhost || len(p.Sockets) != 0 {
		return nil, nil, errors.New("registry access requires an isolated macOS Seatbelt policy")
	}
	dir, err := makeBrokerDir(parent, p)
	if err != nil {
		return nil, nil, err
	}
	path := filepath.Join(dir, "s")
	if len(path) > maxUnixSocketPath {
		return nil, nil, errors.Join(errors.New("private broker socket path is too long"), os.Remove(dir))
	}
	ln, err := listenOwnerOnly(parent, path)
	if err != nil {
		return nil, nil, errors.Join(err, os.Remove(dir))
	}
	p.Locked = append(p.Locked, dir) // Seatbelt also protects each ancestor against rename.
	p.Sockets = []string{path}
	if p.Env == nil {
		p.Env = map[string]string{}
	}
	p.Env[sandboxBrokerSocket] = path

	ctx, cancel := context.WithCancel(parent)
	var active sync.RWMutex
	srv := &http.Server{
		BaseContext: func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			active.RLock()
			defer active.RUnlock()
			if ctx.Err() == nil {
				h.ServeHTTP(w, r)
			}
		}),
		ReadTimeout: 5 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8192,
		DisableGeneralOptionsHandler: true,
	}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	done := make(chan error, 1)
	go func() {
		err := srv.Serve(netutil.LimitListener(ln, 16))
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		cancel() // A failed listener also stops the command and cancels its upstream reads.
		stop()
		_ = srv.Close()
		active.Lock()
		h.CloseIdleConnections()
		active.Unlock()
		done <- errors.Join(err, os.Remove(dir)) // Serve closed the Unix listener and unlinked its socket.
	}()
	return ctx, func() error {
		cancel()
		if err := <-done; err != nil {
			return fmt.Errorf("sandbox broker: %w", err)
		}
		return nil
	}, nil
}
