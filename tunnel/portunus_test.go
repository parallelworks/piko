package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/giraffesyo/portunus"
	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
	"github.com/parallelworks/piko/internal/testwait"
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
	machine, _, err := OpenPortunusTunnel(ctx, machineConn)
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

// portunusPair is a platform's and a daemon's end of one portunus tunnel, with the control stream
// already accepted.
func portunusPair(t *testing.T) (platform, machine Session) {
	t.Helper()
	platformConn, machineConn := tcpPair(t)
	machine, _, err := OpenPortunusTunnel(t.Context(), machineConn)
	require.NoError(t, err)
	t.Cleanup(func() { machine.Close() })
	platform, err = PortunusClient(t.Context(), platformConn)
	require.NoError(t, err)
	t.Cleanup(func() { platform.Close() })
	_, err = platform.Accept()
	require.NoError(t, err)
	return platform, machine
}

func liveStreams(s Session) uint64 {
	return s.(*portunusSession).sess.Stats().StreamsLive
}

// A stream the platform opens, which the daemon answers and closes before reading to its end, is let
// go as soon as the platform is done with it too, as yamux lets it go, rather than holding a stream
// slot and its window for streamCloseTimeout.
func TestAnAnsweredPortunusStreamIsLetGoOnceBothSidesAreDone(t *testing.T) {
	platform, machine := portunusPair(t)
	go func() {
		stream, err := machine.Accept()
		if err != nil {
			return
		}
		defer stream.Close()
		if _, err := bufio.NewReader(stream).ReadString('\n'); err != nil {
			return
		}
		_, _ = io.WriteString(stream, "reply\n")
	}()

	stream, err := platform.Open()
	require.NoError(t, err)
	_, err = io.WriteString(stream, "DATA kind\n")
	require.NoError(t, err)
	reply, err := io.ReadAll(stream)
	require.NoError(t, err)
	assert.Equal(t, "reply\n", string(reply))
	require.NoError(t, stream.Close())

	require.Eventually(t, func() bool { return liveStreams(machine) == 1 && liveStreams(platform) == 1 },
		5*time.Second, 10*time.Millisecond, "only the control stream is left")
}

// Closing a stream the peer opened ends only this side's writing: what the peer sends after it still
// arrives whole and in order, and the stream is let go once it has.
func TestAPortunusStreamClosedByItsAcceptorStillReadsItsPeer(t *testing.T) {
	platform, machine := portunusPair(t)
	stream, err := platform.Open()
	require.NoError(t, err)
	_, err = io.WriteString(stream, "first\n")
	require.NoError(t, err)
	accepted, err := machine.Accept()
	require.NoError(t, err)
	require.NoError(t, accepted.Close())

	rest := bytes.Repeat([]byte("0123456789"), 10<<10)
	go func() {
		_, _ = stream.Write(rest)
		_ = stream.Close()
	}()
	var got bytes.Buffer
	_, err = io.Copy(&got, accepted)
	require.NoError(t, err)
	assert.Equal(t, append([]byte("first\n"), rest...), got.Bytes())

	require.Eventually(t, func() bool { return liveStreams(machine) == 1 }, 5*time.Second, 10*time.Millisecond)
}

// A stream each side closes before reading all the other sent is let go once both have finished, as
// yamux lets it go, rather than holding its window until streamCloseTimeout.
func TestAPortunusStreamClosedWithDataUnreadIsLetGoOnceBothSidesAreDone(t *testing.T) {
	platform, machine := portunusPair(t)
	stream, err := platform.Open()
	require.NoError(t, err)
	_, err = stream.Write(append([]byte("req\n"), bytes.Repeat([]byte("b"), 8<<10)...))
	require.NoError(t, err)
	require.NoError(t, stream.Close())

	accepted, err := machine.Accept()
	require.NoError(t, err)
	_, err = io.ReadFull(accepted, make([]byte, 4))
	require.NoError(t, err)
	_, err = accepted.Write(bytes.Repeat([]byte("r"), 64<<10))
	require.NoError(t, err)
	require.NoError(t, accepted.Close())

	require.Eventually(t, func() bool { return liveStreams(machine) == 1 && liveStreams(platform) == 1 },
		5*time.Second, 10*time.Millisecond, "only the control stream is left")
}

// Closing a stream ends a Write waiting for credit its peer will not grant, as yamux's Close does,
// rather than waiting behind it.
func TestClosingAPortunusStreamEndsAWriteWaitingForCredit(t *testing.T) {
	platform, machine := portunusPair(t)
	stream, err := platform.Open()
	require.NoError(t, err)
	written := make(chan error, 1)
	go func() {
		_, err := stream.Write(bytes.Repeat([]byte("a"), 8<<20))
		written <- err
	}()
	accepted, err := machine.Accept()
	require.NoError(t, err)
	defer accepted.Close()
	require.Eventually(t, func() bool { return machine.(*portunusSession).sess.Stats().WindowStalls > 0 },
		5*time.Second, 10*time.Millisecond, "the write never ran out of credit")

	closed := make(chan error, 1)
	go func() { closed <- stream.Close() }()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited behind the write")
	}
	select {
	case err := <-written:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the write still waits for credit")
	}
	// As yamux's Close does, the peer still reads what reached it, then the end.
	received, err := io.ReadAll(accepted)
	require.NoError(t, err)
	assert.NotEmpty(t, received)
	assert.Equal(t, bytes.Repeat([]byte("a"), len(received)), received)
}

// What a peer sends past the read-ahead's bound once the stream is closed here still arrives whole
// when read, and the stream is let go after it.
func TestAPortunusStreamClosedHereReadsPastItsReadAheadBound(t *testing.T) {
	platform, machine := portunusPair(t)
	stream, err := platform.Open()
	require.NoError(t, err)
	_, err = io.WriteString(stream, "first\n")
	require.NoError(t, err)
	accepted, err := machine.Accept()
	require.NoError(t, err)
	require.NoError(t, accepted.Close())
	ahead := accepted.(*halfClosingStream)
	testwait.For(t, "the short first read", func() bool {
		ahead.mu.Lock()
		defer ahead.mu.Unlock()
		return len(ahead.ahead) == len("first\n")
	})

	rest := bytes.Repeat([]byte("0123456789abcdef"), 64<<10)
	go func() {
		_, _ = stream.Write(rest)
		_ = stream.Close()
	}()
	var buffered int
	testwait.For(t, "the read-ahead to stop at its bound", func() bool {
		ahead.mu.Lock()
		defer ahead.mu.Unlock()
		buffered = len(ahead.ahead)
		return !ahead.readingAhead
	})
	require.Equal(t, maxReadAhead, buffered)

	got, err := io.ReadAll(accepted)
	require.NoError(t, err)
	assert.Equal(t, append([]byte("first\n"), rest...), got)
	require.Eventually(t, func() bool { return liveStreams(machine) == 1 }, 5*time.Second, 10*time.Millisecond)
}

// A stream its peer resets is let go once closed here, whether the reset arrives before the close or
// after it, as yamux lets a reset stream go at once.
func TestAPortunusStreamResetByItsPeerIsLetGoOnceClosed(t *testing.T) {
	for _, closedFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "reset, then closed", true: "closed, then reset"}[closedFirst], func(t *testing.T) {
			platform, machine := portunusPair(t)
			stream, err := platform.Open()
			require.NoError(t, err)
			_, err = io.WriteString(stream, "req\n")
			require.NoError(t, err)
			accepted, err := machine.Accept()
			require.NoError(t, err)
			_, err = io.ReadFull(accepted, make([]byte, 4))
			require.NoError(t, err)

			if closedFirst {
				require.NoError(t, accepted.Close())
			}
			stream.(*halfClosingStream).CancelWrite(portunus.CodeCanceled)
			if !closedFirst {
				_, err = accepted.Read(make([]byte, 1))
				require.Error(t, err)
				require.NoError(t, accepted.Close())
			}
			_ = stream.Close()

			require.Eventually(t, func() bool { return liveStreams(machine) == 1 && liveStreams(platform) == 1 },
				5*time.Second, 10*time.Millisecond, "only the control stream is left")
		})
	}
}

// A stream closed here once its caller's read deadline has passed is still let go when its peer
// finishes, as yamux's is: the deadline bounds the caller's reads, not the wait for the peer. What
// arrives meanwhile is kept for a read with a later deadline.
func TestAPortunusStreamClosedPastItsReadDeadlineIsLetGoOnceItsPeerIsDone(t *testing.T) {
	platform, machine := portunusPair(t)
	stream, err := platform.Open()
	require.NoError(t, err)
	_, err = io.WriteString(stream, "req\n")
	require.NoError(t, err)
	accepted, err := machine.Accept()
	require.NoError(t, err)
	require.NoError(t, accepted.SetReadDeadline(time.Now().Add(-time.Second)))
	_, err = accepted.Read(make([]byte, 64))
	require.ErrorIs(t, err, os.ErrDeadlineExceeded)

	require.NoError(t, accepted.Close())
	_, err = io.WriteString(stream, "more\n")
	require.NoError(t, err)
	require.NoError(t, stream.Close())

	require.Eventually(t, func() bool { return liveStreams(machine) == 1 }, 5*time.Second, 10*time.Millisecond,
		"only the control stream is left")
	_, err = accepted.Read(make([]byte, 64))
	require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	require.NoError(t, accepted.SetReadDeadline(time.Time{}))
	rest, err := io.ReadAll(accepted)
	require.NoError(t, err)
	assert.Equal(t, "req\nmore\n", string(rest))
}

// A read deadline set on a stream once it is closed here bounds a read that waits for the peer,
// though the stream is reading ahead toward the peer's end meanwhile.
func TestAPortunusStreamClosedHereHonorsALaterReadDeadline(t *testing.T) {
	platform, machine := portunusPair(t)
	stream, err := platform.Open()
	require.NoError(t, err)
	defer stream.Close()
	_, err = io.WriteString(stream, "req\n")
	require.NoError(t, err)
	accepted, err := machine.Accept()
	require.NoError(t, err)
	_, err = io.ReadFull(accepted, make([]byte, 4))
	require.NoError(t, err)
	require.NoError(t, accepted.Close())
	ahead := accepted.(*halfClosingStream)
	testwait.For(t, "the read-ahead to take the stream's reading over", func() bool {
		ahead.mu.Lock()
		defer ahead.mu.Unlock()
		return ahead.takenOver && ahead.readingAhead
	})

	require.NoError(t, accepted.SetReadDeadline(time.Now().Add(50*time.Millisecond)))
	read := make(chan error, 1)
	go func() {
		_, err := accepted.Read(make([]byte, 1))
		read <- err
	}()
	select {
	case err := <-read:
		require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	case <-time.After(5 * time.Second):
		t.Fatal("the read outlived its deadline")
	}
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
	machine, machineControl, err := OpenPortunusTunnel(t.Context(), &slowUplink{Conn: machineConn, rate: rate})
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
			machine, _, err := OpenPortunusTunnel(t.Context(), machineConn)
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
