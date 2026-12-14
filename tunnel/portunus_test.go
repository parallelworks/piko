package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/giraffesyo/portunus"
	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowUplink sends at most rate bytes a second, as a machine's connection to the platform does.
type slowUplink struct {
	net.Conn
	rate int
	mu   sync.Mutex
	next time.Time
}

func (u *slowUplink) Write(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	written := 0
	for len(p) > 0 {
		n := min(len(p), 1<<10)
		if now := time.Now(); u.next.Before(now) {
			u.next = now
		}
		u.next = u.next.Add(time.Duration(n) * time.Second / time.Duration(u.rate))
		time.Sleep(time.Until(u.next)) //nolint:forbidigo // The delay is the test: a machine's uplink of rate bytes a second.
		m, err := u.Conn.Write(p[:n])
		written += m
		if err != nil {
			return written, err
		}
		p = p[n:]
	}
	return written, nil
}

// scalePortunusKeepalive pings every interval and takes three of silence for a dead peer. A peer is
// heard a whole frame at a time, so frames shrink to the smallest portunus allows, as a 64KB frame
// crosses a slow link well inside the minute it is allowed.
func scalePortunusKeepalive(t *testing.T, interval time.Duration) {
	t.Helper()
	previous := portunusConfig
	portunusConfig = func() *portunus.Config {
		cfg := previous()
		cfg.KeepaliveInterval, cfg.KeepaliveTimeout = interval, 3*interval
		cfg.MaxFrameSize = 16 << 10
		return cfg
	}
	t.Cleanup(func() { portunusConfig = previous })
}

// A daemon that is stopping says goodbye over its tunnel, so cancelling the context the tunnel was
// opened with must not end Accept before the session closes, as yamux's does not.
func TestAPortunusTunnelOutlivesItsContextUntilClosed(t *testing.T) {
	platformConn, machineConn := tcpPair(t)
	platform, err := PortunusClient(t.Context(), platformConn)
	require.NoError(t, err)
	defer platform.Close()
	ctx, cancel := context.WithCancel(t.Context())
	machine, _, err := openPortunusTunnel(ctx, machineConn)
	require.NoError(t, err)

	accepted := make(chan error, 1)
	go func() {
		_, err := machine.Accept()
		accepted <- err
	}()
	cancel()
	select {
	case err := <-accepted:
		t.Fatalf("Accept returned with the session open: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	machine.Close()
	require.Error(t, <-accepted)
}

// A reply that takes several keepalive timeouts to cross a machine's slow uplink arrives whole, and
// the tunnel stays up: what arrives keeps it alive. yamux, which times a ping's round trip, takes
// the same link for dead as soon as an answer to a ping waits behind the reply longer than its
// timeout.
func TestAPortunusTunnelBusyOnASlowUplinkStaysUp(t *testing.T) {
	const keepalive = 150 * time.Millisecond
	scalePortunusKeepalive(t, keepalive)
	const rate, reply = 64 << 10, 128 << 10
	platformConn, machineConn := tcpPair(t)
	machine, machineControl, err := openPortunusTunnel(t.Context(), &slowUplink{Conn: machineConn, rate: rate})
	require.NoError(t, err)
	defer machine.Close()
	platform, err := PortunusClient(t.Context(), platformConn)
	require.NoError(t, err)
	defer platform.Close()

	control, err := platform.Accept()
	require.NoError(t, err, "the daemon opens the control stream")
	var opened struct{ Type string }
	require.NoError(t, json.NewDecoder(control).Decode(&opened))
	assert.Equal(t, MessageTypeTunnelControl, opened.Type)
	assert.NotNil(t, machineControl)

	go func() {
		stream, err := machine.Accept()
		if err != nil {
			return
		}
		defer stream.Close()
		if _, err := bufio.NewReader(stream).ReadString('\n'); err != nil {
			return
		}
		_, _ = stream.Write(make([]byte, reply))
	}()
	stream, err := platform.Open()
	require.NoError(t, err)
	_, err = io.WriteString(stream, "GET\n")
	require.NoError(t, err)
	start := time.Now()
	n, err := io.Copy(io.Discard, stream)
	require.NoError(t, err)
	assert.EqualValues(t, reply, n)
	assert.Greater(t, time.Since(start), 2*3*keepalive, "the reply outlasts the keepalive timeout twice over")
	assert.False(t, platform.IsClosed())
	assert.False(t, machine.IsClosed())
}

// agentdListener hands an http.Server each of a tunnel's streams past its CONNECT line, as the piko daemon does.
type agentdListener struct{ Session }

func (l agentdListener) Accept() (net.Conn, error) {
	for {
		stream, err := l.Session.Accept()
		if err != nil {
			return nil, err
		}
		var conn net.Conn
		handleAgentdStream(stream, func(c net.Conn) { conn = c })
		if conn != nil {
			return conn, nil
		}
	}
}

func (agentdListener) Addr() net.Addr { return &net.UnixAddr{Name: "tunnel", Net: "unix"} }

// The piko daemon upgrades a session's live feed to a websocket once its handler has read the
// session. The upgrade hijacks the stream by setting a read deadline already passed, which must wake
// the server's background read parked on it.
func TestAWebsocketUpgradesOverATunnelStream(t *testing.T) {
	for _, mux := range []struct {
		name string
		open func(t *testing.T) (platform, machine Session)
	}{
		{"portunus", func(t *testing.T) (Session, Session) {
			platformConn, machineConn := tcpPair(t)
			machine, _, err := openPortunusTunnel(t.Context(), machineConn)
			require.NoError(t, err)
			platform, err := PortunusClient(t.Context(), platformConn)
			require.NoError(t, err)
			return platform, machine
		}},
		{"yamux", func(t *testing.T) (Session, Session) {
			platformConn, machineConn := tcpPair(t)
			platform, err := yamux.Client(platformConn, TunnelYamuxConfig())
			require.NoError(t, err)
			machine, err := yamux.Server(machineConn, TunnelYamuxConfig())
			require.NoError(t, err)
			return platform, machine
		}},
	} {
		t.Run(mux.name, func(t *testing.T) {
			platform, machine := mux.open(t)
			t.Cleanup(func() {
				_ = platform.Close()
				_ = machine.Close()
			})
			upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
			server := &http.Server{
				ReadHeaderTimeout: 5 * time.Second,
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					time.Sleep(100 * time.Millisecond) //nolint:forbidigo // The delay is the test: the server's background read parks before the upgrade, as it does while the daemon reads a session.
					conn, err := upgrader.Upgrade(w, r, nil)
					if err != nil {
						return
					}
					_ = conn.WriteMessage(websocket.TextMessage, []byte("live"))
					_ = conn.Close()
				}),
			}
			go func() { _ = server.Serve(agentdListener{machine}) }()
			t.Cleanup(func() { _ = server.Close() })

			dialer := websocket.Dialer{
				NetDialContext: func(context.Context, string, string) (net.Conn, error) {
					stream, err := platform.Open()
					if err != nil {
						return nil, err
					}
					if _, err := io.WriteString(stream, ConnectPWCodeHeader+"alice\n"); err != nil {
						return nil, err
					}
					reader := bufio.NewReader(stream)
					status, err := reader.ReadString('\n')
					if err != nil {
						return nil, err
					}
					if status != StreamStatusOK+"\n" {
						return nil, fmt.Errorf("stream status %q", status)
					}
					return PrefetchedConn{Reader: reader, Conn: stream}, nil
				},
				HandshakeTimeout: 3 * time.Second,
			}
			conn, resp, err := dialer.DialContext(t.Context(), "ws://machine/v1/sessions/s/events", nil)
			require.NoError(t, err, "the upgrade waited out the handshake timeout")
			_ = resp.Body.Close()
			defer conn.Close()
			_, message, err := conn.ReadMessage()
			require.NoError(t, err)
			assert.Equal(t, "live", string(message))
		})
	}
}

func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	type accepted struct {
		conn net.Conn
		err  error
	}
	ch := make(chan accepted, 1)
	go func() {
		c, err := ln.Accept()
		ch <- accepted{c, err}
	}()

	client, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	srv := <-ch
	if srv.err != nil {
		t.Fatalf("accept: %v", srv.err)
	}
	return client, srv.conn
}
