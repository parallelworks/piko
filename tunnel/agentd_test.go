package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testMachineID = "0123456789abcdef0123456789abcdef"

func TestHandleAgentdStreamServesPWCode(t *testing.T) {
	platform, daemon := net.Pipe()
	defer platform.Close()
	got := make(chan string, 1)
	go handleAgentdStream(daemon, func(conn net.Conn) {
		defer conn.Close()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		got <- line
	})

	go func() { _, _ = io.WriteString(platform, ConnectPWCodeHeader+"alice\nGET /v1/status HTTP/1.1\n") }()
	status, err := bufio.NewReader(platform).ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, StreamStatusOK+"\n", status)
	select {
	case line := <-got:
		assert.Equal(t, "GET /v1/status HTTP/1.1\n", line, "bytes buffered with the CONNECT line must reach the handler")
	case <-time.After(5 * time.Second):
		t.Fatal("handler never received the stream")
	}
}

func TestHandleAgentdStreamRejectsOtherVerbs(t *testing.T) {
	for _, header := range []string{"CONNECT unix:/var/run/docker.sock", "CONNECT tcp:22", "CONNECT files:alice"} {
		t.Run(header, func(t *testing.T) {
			platform, daemon := net.Pipe()
			defer platform.Close()
			called := false
			done := make(chan struct{})
			go func() {
				defer close(done)
				handleAgentdStream(daemon, func(net.Conn) { called = true })
			}()
			go func() { _, _ = io.WriteString(platform, header+"\n") }()
			status, err := bufio.NewReader(platform).ReadString('\n')
			require.NoError(t, err)
			assert.True(t, strings.HasPrefix(status, "ERR "+StreamErrUnsupported+" "), status)
			<-done
			assert.False(t, called)
		})
	}
}

// fakeAgentdPlatform plays ingress: it checks the registration, acks, opens the
// control stream, then hands the yamux session to the test.
type fakeAgentdPlatform struct {
	host     string
	sessions chan *yamux.Session
	controls chan net.Conn
	queries  chan string
}

func startFakeAgentdPlatform(t *testing.T, status int, capabilities ...string) *fakeAgentdPlatform {
	t.Helper()
	p := &fakeAgentdPlatform{sessions: make(chan *yamux.Session, 4), controls: make(chan net.Conn, 4), queries: make(chan string, 4)}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != AgentdTunnelPath {
			http.NotFound(w, r)
			return
		}
		if status != http.StatusOK {
			http.Error(w, "no", status)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		p.queries <- r.URL.RawQuery
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ackJSON, _ := json.Marshal(TunnelAckMessage{Success: true, Capabilities: capabilities})
		if err := conn.WriteMessage(websocket.BinaryMessage, append([]byte{MessageTypeTunnelAck}, ackJSON...)); err != nil {
			conn.Close()
			return
		}
		sess, err := yamux.Client(NewWsNetConn(conn), TunnelYamuxConfig())
		if err != nil {
			conn.Close()
			return
		}
		control, err := sess.Open()
		if err != nil {
			sess.Close()
			return
		}
		p.sessions <- sess
		p.controls <- control
		t.Cleanup(func() { sess.Close() })
	}))
	t.Cleanup(srv.Close)
	p.host = strings.TrimPrefix(srv.URL, "https://")
	return p
}

func TestServeAgentdServesHTTPAndStopsOnExit(t *testing.T) {
	platform := startFakeAgentdPlatform(t, http.StatusOK)

	var mu sync.Mutex
	var states []AgentdState
	cfg := AgentdServeConfig{
		MachineID:     testMachineID,
		Hostname:      "laptop",
		ClientVersion: "v0.0.1-test",
		HandleStream: func(conn net.Conn) {
			defer conn.Close()
			req, err := http.ReadRequest(bufio.NewReader(conn))
			if err != nil {
				return
			}
			body := "pong " + req.URL.Path
			_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\nConnection: close\r\n\r\n"+body)
		},
		OnState: func(ev AgentdEvent) {
			mu.Lock()
			states = append(states, ev.State)
			mu.Unlock()
		},
	}

	type result struct {
		reason string
		err    error
	}
	done := make(chan result, 1)
	go func() {
		reason, err := ServeAgentd(t.Context(), platform.host, StaticToken("test-token"), cfg, true, false)
		done <- result{reason, err}
	}()

	var sess *yamux.Session
	select {
	case sess = <-platform.sessions:
	case <-time.After(5 * time.Second):
		t.Fatal("daemon never registered")
	}
	query := <-platform.queries
	assert.Contains(t, query, "machineId="+testMachineID)
	assert.Contains(t, query, "hostname=laptop")

	stream, err := sess.Open()
	require.NoError(t, err)
	_, err = io.WriteString(stream, ConnectPWCodeHeader+"alice\nGET /v1/status HTTP/1.1\r\nHost: daemon\r\n\r\n")
	require.NoError(t, err)
	reader := bufio.NewReader(stream)
	status, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, StreamStatusOK+"\n", status)
	resp, err := http.ReadResponse(reader, nil)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "pong /v1/status", string(body))

	control := <-platform.controls
	// The receiver can close the session before yamux acknowledges the delivered write.
	if err := json.NewEncoder(control).Encode(TunnelExitCommand{Type: MessageTypeTunnelExit, Reason: TunnelExitReasonReplaced}); err != nil {
		require.ErrorIs(t, err, yamux.ErrSessionShutdown)
	}

	select {
	case r := <-done:
		require.NoError(t, r.err)
		assert.Equal(t, TunnelExitReasonReplaced, r.reason)
	case <-time.After(5 * time.Second):
		t.Fatal("ServeAgentd did not return on a tunnel exit")
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []AgentdState{AgentdConnecting, AgentdConnected}, states)
}

// A lease the platform let expire is not a takeover: the daemon reconnects, and
// only a replacement stops it.
func TestServeAgentdReconnectsAfterAnExpiredLease(t *testing.T) {
	platform := startFakeAgentdPlatform(t, http.StatusOK)
	reconnecting := make(chan error, 1)
	cfg := AgentdServeConfig{
		MachineID:    testMachineID,
		Hostname:     "laptop",
		HandleStream: func(c net.Conn) { c.Close() },
		OnState: func(ev AgentdEvent) {
			if ev.State == AgentdReconnecting {
				select {
				case reconnecting <- ev.Err:
				default:
				}
			}
		},
	}
	var reason string
	var serveErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		reason, serveErr = ServeAgentd(t.Context(), platform.host, StaticToken("test-token"), cfg, true, false)
	}()
	t.Cleanup(func() { <-done })

	exit := func(reason string) {
		t.Helper()
		select {
		case control := <-platform.controls:
			// The receiver can close the session before yamux acknowledges the delivered write.
			if err := json.NewEncoder(control).Encode(TunnelExitCommand{Type: MessageTypeTunnelExit, Reason: reason}); err != nil {
				require.ErrorIs(t, err, yamux.ErrSessionShutdown)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("daemon never registered before %q", reason)
		}
	}
	exit(TunnelExitReasonDeleted)
	select {
	case err := <-reconnecting:
		require.EqualError(t, err, "the platform closed the tunnel: "+TunnelExitReasonDeleted)
	case <-time.After(5 * time.Second):
		t.Fatal("ServeAgentd did not reconnect after the lease expired")
	}
	exit(TunnelExitReasonReplaced)

	select {
	case <-done:
		require.NoError(t, serveErr)
		assert.Equal(t, TunnelExitReasonReplaced, reason)
	case <-time.After(5 * time.Second):
		t.Fatal("ServeAgentd did not return on a replacement")
	}
}

// Ticks follow the monotonic clock, which stops while the machine sleeps; the wall clock they carry doesn't.
func TestWokeFromSleep(t *testing.T) {
	start := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return start.Add(d) }
	for _, tc := range []struct {
		name  string
		ticks []time.Time
		want  bool
	}{
		{"awake", []time.Time{at(agentdWakeCheck), at(2 * agentdWakeCheck), at(3 * agentdWakeCheck)}, false},
		{"a late tick", []time.Time{at(agentdWakeCheck), at(2*agentdWakeCheck + agentdSleepGap - time.Second)}, false},
		{"asleep", []time.Time{at(agentdWakeCheck), at(2*agentdWakeCheck + agentdSleepGap)}, true},
		{"asleep before the first tick", []time.Time{at(time.Hour)}, true},
		{"clock set back", []time.Time{at(agentdWakeCheck), at(-time.Hour)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ticks, done := make(chan time.Time), make(chan struct{})
			got := make(chan bool, 1)
			go func() { got <- wokeFromSleep(start, ticks, done) }()
			for _, tick := range tc.ticks {
				select {
				case ticks <- tick:
				case <-got:
					t.Fatal("returned before its last tick")
				}
			}
			close(done)
			assert.Equal(t, tc.want, <-got)
		})
	}
}

// The platform drops a sleeping machine's link, and its keepalive would take up to a minute after wake to notice.
func TestServeAgentdRedialsAfterTheMachineSleeps(t *testing.T) {
	ticks := make(chan time.Time)
	prev := agentdWakeTicks
	agentdWakeTicks = func() (<-chan time.Time, func()) { return ticks, func() {} }
	t.Cleanup(func() { agentdWakeTicks = prev })

	platform := startFakeAgentdPlatform(t, http.StatusOK)
	events := make(chan AgentdEvent, 8)
	cfg := AgentdServeConfig{MachineID: testMachineID, HandleStream: func(c net.Conn) { c.Close() }, OnState: func(ev AgentdEvent) { events <- ev }}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_, _ = ServeAgentd(t.Context(), platform.host, StaticToken("test-token"), cfg, true, false)
	}()
	t.Cleanup(func() { <-served })

	next := func() AgentdEvent {
		t.Helper()
		select {
		case ev := <-events:
			return ev
		case <-time.After(5 * time.Second):
			t.Fatal("no tunnel state change")
			return AgentdEvent{}
		}
	}
	require.Equal(t, AgentdConnecting, next().State)
	require.Equal(t, AgentdConnected, next().State)

	ticks <- time.Now().Add(time.Hour)
	ev := next()
	require.Equal(t, AgentdReconnecting, ev.State)
	require.ErrorIs(t, ev.Err, errAgentdSlept)
	require.Equal(t, AgentdConnected, next().State)
}

func TestServeAgentdTerminalErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{
		{http.StatusUnauthorized, ErrAgentdRejected},
		{http.StatusForbidden, ErrAgentdRejected},
		{http.StatusNotFound, ErrAgentdUnsupported},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			platform := startFakeAgentdPlatform(t, tc.status)
			cfg := AgentdServeConfig{MachineID: testMachineID, HandleStream: func(c net.Conn) { c.Close() }}
			_, err := ServeAgentd(t.Context(), platform.host, StaticToken("test-token"), cfg, true, false)
			require.ErrorIs(t, err, tc.want)
		})
	}
}

// A credential check that could not finish is the platform's problem, not the
// credential's: the fast loop keeps redialing instead of handing back a refusal.
func TestServeAgentdRedialsWhenTheCredentialCheckIsUnavailable(t *testing.T) {
	var dials atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dials.Add(1)
		http.Error(w, "auth unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(t.Context())
	cfg := AgentdServeConfig{MachineID: testMachineID, HandleStream: func(c net.Conn) { c.Close() }, OnState: func(ev AgentdEvent) {
		if ev.State == AgentdReconnecting && dials.Load() >= 2 {
			cancel()
		}
	}}
	_, err := ServeAgentd(ctx, strings.TrimPrefix(srv.URL, "https://"), StaticToken("test-token"), cfg, true, false)
	require.NoError(t, err, "a 503 must not end the loop as a refusal")
	require.GreaterOrEqual(t, dials.Load(), int32(2))
}

// A platform that predates the route answers it with its web app, not a 404.
func TestServeAgentdTreatsAWebPageAsAPlatformWithoutTheRoute(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><html></html>")
	}))
	t.Cleanup(srv.Close)
	cfg := AgentdServeConfig{MachineID: testMachineID, HandleStream: func(c net.Conn) { c.Close() }}
	_, err := ServeAgentd(t.Context(), strings.TrimPrefix(srv.URL, "https://"), StaticToken("test-token"), cfg, true, false)
	require.ErrorIs(t, err, ErrAgentdUnsupported)
}

// The exit can land just before the platform closes the session; it must still
// be read as the reason, or a replaced daemon reconnects and displaces its successor.
func TestServeAgentdKeepsAnExitSentJustBeforeTheClose(t *testing.T) {
	for range 20 {
		platform := startFakeAgentdPlatform(t, http.StatusOK)
		connected := make(chan struct{}, 1)
		cfg := AgentdServeConfig{
			MachineID: testMachineID, Hostname: "laptop", HandleStream: func(c net.Conn) { c.Close() },
			OnState: func(ev AgentdEvent) {
				if ev.State == AgentdConnected {
					connected <- struct{}{}
				}
			},
		}
		type result struct {
			reason string
			err    error
		}
		done := make(chan result, 1)
		go func() {
			reason, err := ServeAgentd(t.Context(), platform.host, StaticToken("test-token"), cfg, true, false)
			done <- result{reason, err}
		}()
		sess := <-platform.sessions
		control := <-platform.controls
		<-connected
		// The receiver can close the session before yamux acknowledges the delivered write.
		if err := json.NewEncoder(control).Encode(TunnelExitCommand{Type: MessageTypeTunnelExit, Reason: TunnelExitReasonReplaced}); err != nil {
			require.ErrorIs(t, err, yamux.ErrSessionShutdown)
		}
		sess.Close()
		select {
		case got := <-done:
			require.NoError(t, got.err)
			require.Equal(t, TunnelExitReasonReplaced, got.reason)
		case <-time.After(5 * time.Second):
			t.Fatal("ServeAgentd lost the exit and kept reconnecting")
		}
	}
}

// A computer going away says so, and keeps its tunnel until the platform has read it;
// one handing its tunnel on, or talking to a platform that would not read it, does not.
func TestServeAgentdSaysGoodbyeOnlyWhenGoingAway(t *testing.T) {
	for _, tc := range []struct {
		name      string
		offered   bool
		goingAway bool
	}{
		{"going away", true, true},
		{"handing its tunnel on", true, false},
		{"to a platform that would not read it", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var capabilities []string
			if tc.offered {
				capabilities = []string{TunnelCapabilityGoodbye}
			}
			platform := startFakeAgentdPlatform(t, http.StatusOK, capabilities...)
			connected := make(chan struct{}, 1)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := AgentdServeConfig{
				MachineID: testMachineID, Hostname: "laptop", HandleStream: func(c net.Conn) { c.Close() },
				OnState: func(ev AgentdEvent) {
					if ev.State == AgentdConnected {
						connected <- struct{}{}
					}
				},
				Goodbye: func() bool { return tc.goingAway },
			}
			done := make(chan error, 1)
			go func() {
				_, err := ServeAgentd(ctx, platform.host, StaticToken("test-token"), cfg, true, false)
				done <- err
			}()
			sess := <-platform.sessions
			control := <-platform.controls
			<-connected
			cancel()

			var raw json.RawMessage
			err := json.NewDecoder(control).Decode(&raw)
			if tc.offered && tc.goingAway {
				require.NoError(t, err)
				assert.Equal(t, MessageTypeTunnelGoodbye, ControlMessageType(raw))
				select {
				case err := <-done:
					t.Fatalf("the daemon closed its tunnel before the platform read its goodbye: %v", err)
				case <-time.After(100 * time.Millisecond):
				}
				sess.Close()
			} else {
				require.Error(t, err, "nothing is said before the tunnel closes")
			}
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("ServeAgentd did not return once stopped")
			}
		})
	}
}

// A daemon asked to move that can't dial its new tunnel keeps serving on the one it has, and reports no drop.
func TestServeAgentdStaysWhenAMoveCannotDial(t *testing.T) {
	platform := startFakeAgentdPlatform(t, http.StatusOK)
	var tokens atomic.Int32
	var tried sync.Once
	moveTried := make(chan struct{})
	token := func(context.Context) (string, error) {
		if tokens.Add(1) == 1 {
			return "test-token", nil
		}
		tried.Do(func() { close(moveTried) })
		return "", errors.New("no credential")
	}
	events := make(chan AgentdEvent, 8)
	cfg := AgentdServeConfig{
		MachineID: testMachineID, Hostname: "laptop",
		HandleStream: func(c net.Conn) {
			defer c.Close()
			_, _ = io.WriteString(c, "pong\n")
		},
		OnState: func(ev AgentdEvent) { events <- ev },
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_, _ = ServeAgentd(t.Context(), platform.host, token, cfg, true, false)
	}()
	t.Cleanup(func() { <-served })

	sess := <-platform.sessions
	control := <-platform.controls
	require.NoError(t, json.NewEncoder(control).Encode(TunnelMoveMessage{Type: MessageTypeTunnelMove}))
	select {
	case <-moveTried:
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon never tried to move")
	}

	stream, err := sess.Open()
	require.NoError(t, err)
	_, err = io.WriteString(stream, ConnectPWCodeHeader+"alice\n")
	require.NoError(t, err)
	reader := bufio.NewReader(stream)
	status, err := reader.ReadString('\n')
	require.NoError(t, err, "the daemon keeps serving the tunnel it could not leave")
	require.Equal(t, StreamStatusOK+"\n", status)
	reply, err := reader.ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, "pong\n", reply)
	assert.Equal(t, AgentdConnecting, (<-events).State)
	assert.Equal(t, AgentdConnected, (<-events).State)
	select {
	case ev := <-events:
		t.Fatalf("a move that could not dial is not a drop, but the daemon went %s", ev.State)
	default:
	}
}

// A daemon that moved still answers what the platform sends on the connection it left, until the platform
// lets that one go, which is not a drop.
func TestServeAgentdAnswersOnTheConnectionItMovedFrom(t *testing.T) {
	platform := startFakeAgentdPlatform(t, http.StatusOK)
	events := make(chan AgentdEvent, 8)
	cfg := AgentdServeConfig{
		MachineID: testMachineID, Hostname: "laptop",
		HandleStream: func(c net.Conn) {
			defer c.Close()
			_, _ = io.WriteString(c, "pong\n")
		},
		OnState: func(ev AgentdEvent) { events <- ev },
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_, _ = ServeAgentd(t.Context(), platform.host, StaticToken("test-token"), cfg, true, false)
	}()
	t.Cleanup(func() { <-served })
	ask := func(sess *yamux.Session, msg string) {
		t.Helper()
		stream, err := sess.Open()
		require.NoError(t, err, msg)
		defer stream.Close()
		_, err = io.WriteString(stream, ConnectPWCodeHeader+"alice\n")
		require.NoError(t, err, msg)
		reader := bufio.NewReader(stream)
		status, err := reader.ReadString('\n')
		require.NoError(t, err, msg)
		require.Equal(t, StreamStatusOK+"\n", status, msg)
		reply, err := reader.ReadString('\n')
		require.NoError(t, err, msg)
		assert.Equal(t, "pong\n", reply, msg)
	}

	left := <-platform.sessions
	require.NoError(t, json.NewEncoder(<-platform.controls).Encode(TunnelMoveMessage{Type: MessageTypeTunnelMove}))
	next := <-platform.sessions
	<-platform.controls
	assert.Equal(t, AgentdConnecting, (<-events).State)
	assert.Equal(t, AgentdConnected, (<-events).State)
	select {
	case ev := <-events:
		require.Equal(t, AgentdConnected, ev.State)
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon never served the tunnel it moved to")
	}

	ask(left, "the connection a move left still answers")
	left.Close()
	ask(next, "the daemon serves the tunnel it moved to")
	select {
	case ev := <-events:
		t.Fatalf("the connection a move left ending is not a drop, but the daemon went %s", ev.State)
	default:
	}
}

func TestServeAgentdValidatesMachineID(t *testing.T) {
	_, err := ServeAgentd(t.Context(), "example.invalid", StaticToken("t"), AgentdServeConfig{MachineID: "not-hex", HandleStream: func(net.Conn) {}}, false, false)
	require.Error(t, err)
}
