package piko

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
	"github.com/parallelworks/piko/host/hosttest"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/parallelworks/piko/tunnel"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestLoadMachineIdIsStableAndRepairsAGarbledFile(t *testing.T) {
	setTestHome(t)
	first, err := loadMachineId()
	if err != nil {
		t.Fatal(err)
	}
	if !tunnel.AgentdMachineIDPattern.MatchString(first) {
		t.Fatalf("machine id %q does not match the wire pattern", first)
	}
	again, err := loadMachineId()
	if err != nil || again != first {
		t.Fatalf("machine id changed across loads: %q then %q (%v)", first, again, err)
	}
	path, err := machineIdPath()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("machine id file mode %o, want 600", perm)
	}

	if err := os.WriteFile(path, []byte("not-an-id\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repaired, err := loadMachineId()
	if err != nil {
		t.Fatal(err)
	}
	if repaired == first || !tunnel.AgentdMachineIDPattern.MatchString(repaired) {
		t.Fatalf("a garbled file should be replaced by a fresh valid id, got %q", repaired)
	}
}

func TestStatusReportsMachineId(t *testing.T) {
	s, srv := newTestServer(t)
	status := getJSON[serverapi.Status](t, srv.URL+"/v1/status")
	if status.MachineId == "" || status.MachineId != s.machineId() {
		t.Fatalf("status machineId %q, want %q", status.MachineId, s.machineId())
	}
}

func TestAgentdTunnelWantedOnlyWhileSomethingIsShared(t *testing.T) {
	s, _ := newTestServer(t)
	if want, status, err := s.tunnel.wanted(); want || status.State != serverapi.RemoteTunnelOff || err != nil {
		t.Fatalf("nothing shared: want %v, status %+v, error %v", want, status, err)
	}

	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	if want, _, _ := s.tunnel.wanted(); !want {
		t.Fatal("allowing remote session start needs the tunnel")
	}
	noSaveErr(t, settings.SaveCodeRemoteStart(false))

	id := NewSessionId()
	if _, err := s.createSession(id, serverapi.CreateSessionRequest{
		Workspace: t.TempDir(), Model: "o:p/m", RemoteControl: new(true),
	}, false, false); err != nil {
		t.Fatal(err)
	}
	if want, _, _ := s.tunnel.wanted(); !want {
		t.Fatal("a live session with remote control on needs the tunnel")
	}

	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, ""); err != nil {
		t.Fatal(err)
	}
	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	if s.get(id) != nil {
		t.Fatal("the session should have been evicted")
	}
	if want, _, _ := s.tunnel.wanted(); !want {
		t.Fatal("an evicted session with remote control on is still shared")
	}
	s.handoff.Store(&daemonHandoff{})
	if want, status, err := s.tunnel.wanted(); want || status.State != serverapi.RemoteTunnelOff || err != nil {
		t.Fatalf("handoff: want %v, status %+v, error %v", want, status, err)
	}
	s.handoff.Store(nil)

	noSaveErr(t, settings.SaveCodeRemoteSelfConnect(false))
	want, status, err := s.tunnel.wanted()
	if want || status.State != serverapi.RemoteTunnelDisabled || status.Detail == "" || err != nil {
		t.Fatalf("self-connect off: want %v, status %+v, error %v", want, status, err)
	}
}

func TestAgentdTunnelDisabledDoesNotResolveOrDial(t *testing.T) {
	for _, tc := range []struct {
		name        string
		remoteStart bool
		remoteRC    bool
	}{
		{name: "nothing shared"},
		{name: "remote start", remoteStart: true},
		{name: "session remote control", remoteRC: true},
		{name: "both", remoteStart: true, remoteRC: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestServer(t)
			noSaveErr(t, settings.SaveCodeRemoteStart(tc.remoteStart))
			noSaveErr(t, settings.SaveCodeRemoteSelfConnect(false))
			ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{
				Workspace: t.TempDir(), Model: "o:p/m", RemoteControl: new(tc.remoteRC),
			}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			ls.maybeEmitState()
			events, _, unwatch := ls.watch(0, false)
			defer unwatch()

			var resolutions, dials atomic.Int32
			platform := newTLSPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "no", http.StatusUnauthorized)
			}))
			prevLink := resolveAgentdLink
			resolveAgentdLink = func() (agentdLink, error) {
				resolutions.Add(1)
				return staticLink(strings.TrimPrefix(platform.URL, "https://"), "revoked"), nil
			}
			t.Cleanup(func() { resolveAgentdLink = prevLink })
			hosttest.UsePlatform(t, &hosttest.Platform{InsecureTLS: true, Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
				dials.Add(1)
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			}})

			runTunnel(t, s)
			state := awaitState(t, events)
			if state.RemoteTunnel == nil || state.RemoteTunnel.State != serverapi.RemoteTunnelDisabled || state.RemoteTunnel.Detail == "" {
				t.Fatalf("watcher state = %+v, want disabled with a reason", state.RemoteTunnel)
			}
			if resolutions.Load() != 0 || dials.Load() != 0 {
				t.Fatalf("disabled tunnel resolved %d credentials and dialed %d times", resolutions.Load(), dials.Load())
			}

			noSaveErr(t, settings.SaveCodeRemoteSelfConnect(true))
			s.tunnel.nudge(true)
			testwait.For(t, "re-enabling self-connect to restore the normal off state", func() bool {
				st := s.tunnel.snapshot()
				return st.State == serverapi.RemoteTunnelOff && (st.Detail != "") == (tc.remoteStart || tc.remoteRC)
			})
			for state.RemoteTunnel.State != serverapi.RemoteTunnelOff {
				state = awaitState(t, events)
			}
			if tc.remoteStart || tc.remoteRC {
				if resolutions.Load() == 0 || dials.Load() == 0 {
					t.Fatal("re-enabling self-connect did not try the platform credential")
				}
			} else if resolutions.Load() != 0 || dials.Load() != 0 {
				t.Fatal("a machine with nothing shared resolved a credential or dialed")
			}

			noSaveErr(t, settings.SaveCodeRemoteSelfConnect(false))
			s.tunnel.nudge(true)
			state = awaitState(t, events)
			if state.RemoteTunnel.State != serverapi.RemoteTunnelDisabled {
				t.Fatalf("turning self-connect off again pushed %+v", state.RemoteTunnel)
			}
			resolved, dialed := resolutions.Load(), dials.Load()
			s.tunnel.nudge(true)
			testwait.Never(t, 50*time.Millisecond, "a disabled tunnel to resolve or dial", func() bool {
				return resolutions.Load() != resolved || dials.Load() != dialed
			})

			noSaveErr(t, settings.SaveCodeRemoteSelfConnect(true))
			s.tunnel.nudge(false)
			testwait.For(t, "a settings-file change to leave disabled without the previous refusal's retry delay", func() bool {
				st := s.tunnel.snapshot()
				return st.State == serverapi.RemoteTunnelOff && (st.Detail != "") == (tc.remoteStart || tc.remoteRC)
			})
			if tc.remoteStart || tc.remoteRC {
				if resolutions.Load() <= resolved || dials.Load() <= dialed {
					t.Fatal("re-enabling self-connect retained the disabled credential's retry delay")
				}
			}
		})
	}
}

func TestAgentdTunnelReenabledWithoutCredentialsReportsOff(t *testing.T) {
	s, _ := newTestServer(t)
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	noSaveErr(t, settings.SaveCodeRemoteSelfConnect(false))
	var resolutions atomic.Int32
	prevLink := resolveAgentdLink
	resolveAgentdLink = func() (agentdLink, error) {
		resolutions.Add(1)
		return agentdLink{}, os.ErrNotExist
	}
	t.Cleanup(func() { resolveAgentdLink = prevLink })
	runTunnel(t, s)
	testwait.For(t, "self-connect to report disabled", func() bool {
		return s.tunnel.snapshot().State == serverapi.RemoteTunnelDisabled
	})
	if resolutions.Load() != 0 {
		t.Fatal("disabled tunnel resolved credentials")
	}
	noSaveErr(t, settings.SaveCodeRemoteSelfConnect(true))
	s.tunnel.nudge(true)
	testwait.For(t, "the missing credential to report off rather than disabled", func() bool {
		st := s.tunnel.snapshot()
		return st.State == serverapi.RemoteTunnelOff && st.Detail == "not signed in to the platform"
	})
	if resolutions.Load() == 0 {
		t.Fatal("re-enabling self-connect did not resolve credentials")
	}
}

func TestForceRemoteMarksTunnelRequests(t *testing.T) {
	var got string
	h := forceRemote(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Get(serverapi.UserHeader)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/status", nil))
	if got == "" {
		t.Fatal("a tunnel request without X-PW-User must still be remote")
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/status", nil)
	req.Header.Set(serverapi.UserHeader, "alice")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got != "alice" {
		t.Fatalf("the platform's stamp must be kept, got %q", got)
	}
}

// The daemon dials a platform, answers a pwcode stream with its own API, and
// treats what arrives there as remote.
func TestAgentdTunnelServesTheDaemonAPIAsRemote(t *testing.T) {
	s, _ := newTestServer(t)
	noSaveErr(t, settings.SaveCodeRemoteStart(true))

	sessions := make(chan *yamux.Session, 1)
	upgrader := websocket.Upgrader{}
	platform := newTLSPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != tunnel.AgentdTunnelPath || r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ack, _ := json.Marshal(tunnel.TunnelAckMessage{Success: true})
		if err := conn.WriteMessage(websocket.BinaryMessage, append([]byte{tunnel.MessageTypeTunnelAck}, ack...)); err != nil {
			return
		}
		sess, err := yamux.Client(tunnel.NewWsNetConn(conn), tunnel.TunnelYamuxConfig())
		if err != nil {
			return
		}
		if _, err := sess.Open(); err != nil {
			return
		}
		sessions <- sess
		t.Cleanup(func() { sess.Close() })
	}))

	prevLink := resolveAgentdLink
	resolveAgentdLink = func() (agentdLink, error) {
		return staticLink(strings.TrimPrefix(platform.URL, "https://"), "test-token"), nil
	}
	t.Cleanup(func() { resolveAgentdLink = prevLink })
	// A platform reached only through a proxy needs the tunnel to dial as the host does.
	var dialedThroughHost atomic.Bool
	hosttest.UsePlatform(t, &hosttest.Platform{InsecureTLS: true, Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialedThroughHost.Store(true)
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}})

	tunnelServer := &http.Server{Handler: forceRemote(s.handler()), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = tunnelServer.Serve(s.tunnel.streams) }()
	t.Cleanup(func() { _ = tunnelServer.Close() })
	runTunnel(t, s)

	var sess *yamux.Session
	select {
	case sess = <-sessions:
	case <-time.After(10 * time.Second):
		t.Fatalf("the daemon never dialed the platform; tunnel %+v", s.tunnel.snapshot())
	}
	if !dialedThroughHost.Load() {
		t.Fatal("the tunnel dialed the platform around the host's dialer")
	}
	testwait.For(t, "the tunnel to report connected", func() bool {
		return s.tunnel.snapshot().State == serverapi.RemoteTunnelConnected
	})

	request := func(raw string) *http.Response {
		t.Helper()
		stream, err := sess.Open()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stream.Close() })
		if _, err := io.WriteString(stream, tunnel.ConnectPWCodeHeader+"alice\n"+raw); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(stream)
		status, err := reader.ReadString('\n')
		if err != nil || status != tunnel.StreamStatusOK+"\n" {
			t.Fatalf("status line %q (%v)", status, err)
		}
		resp, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := request("GET /v1/status HTTP/1.1\r\nHost: daemon\r\n\r\n")
	defer resp.Body.Close()
	var status serverapi.Status
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	if status.MachineId != s.machineId() {
		t.Errorf("status over the tunnel: machineId %q, want %q", status.MachineId, s.machineId())
	}

	refused := request("PATCH /v1/remote-policy HTTP/1.1\r\nHost: daemon\r\nContent-Type: application/json\r\nContent-Length: 15\r\n\r\n{\"start\":false}")
	defer refused.Body.Close()
	if refused.StatusCode < 400 {
		t.Fatalf("a tunnel request changed the remote policy: %d", refused.StatusCode)
	}
	if !loadRemotePolicy().remoteStart {
		t.Fatal("remote start was turned off through the tunnel")
	}
}

var _ net.Listener = (*streamListener)(nil)

// Turning remote drive off says goodbye, so the web forgets this computer at once; a
// daemon handing over to its update doesn't, since the update dials this machine itself.
func TestAgentdTunnelSaysGoodbyeUnlessHandingOver(t *testing.T) {
	for _, tc := range []struct {
		name        string
		handingOver bool
	}{
		{"turned off", false},
		{"handing over", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestServer(t)
			noSaveErr(t, settings.SaveCodeRemoteStart(true))

			type dialedTunnel struct {
				sess    *yamux.Session
				control net.Conn
			}
			tunnels := make(chan dialedTunnel, 1)
			upgrader := websocket.Upgrader{}
			platform := newTLSPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				ack, _ := json.Marshal(tunnel.TunnelAckMessage{Success: true, Capabilities: []string{tunnel.TunnelCapabilityGoodbye}})
				if err := conn.WriteMessage(websocket.BinaryMessage, append([]byte{tunnel.MessageTypeTunnelAck}, ack...)); err != nil {
					return
				}
				sess, err := yamux.Client(tunnel.NewWsNetConn(conn), tunnel.TunnelYamuxConfig())
				if err != nil {
					return
				}
				control, err := sess.Open()
				if err != nil {
					return
				}
				tunnels <- dialedTunnel{sess, control}
				t.Cleanup(func() { sess.Close() })
			}))
			prevLink := resolveAgentdLink
			resolveAgentdLink = func() (agentdLink, error) {
				return staticLink(strings.TrimPrefix(platform.URL, "https://"), "test-token"), nil
			}
			t.Cleanup(func() { resolveAgentdLink = prevLink })
			hosttest.UsePlatform(t, &hosttest.Platform{InsecureTLS: true})

			runTunnel(t, s)
			var dialed dialedTunnel
			select {
			case dialed = <-tunnels:
			case <-time.After(10 * time.Second):
				t.Fatalf("the daemon never dialed the platform; tunnel %+v", s.tunnel.snapshot())
			}
			testwait.For(t, "the tunnel to report connected", func() bool {
				return s.tunnel.snapshot().State == serverapi.RemoteTunnelConnected
			})

			if tc.handingOver {
				s.handoff.Store(&daemonHandoff{})
				t.Cleanup(func() { s.handoff.Store(nil) })
			} else {
				noSaveErr(t, settings.SaveCodeRemoteStart(false))
			}
			s.tunnel.nudge(false)

			var said json.RawMessage
			err := json.NewDecoder(dialed.control).Decode(&said)
			if tc.handingOver {
				if err == nil {
					t.Fatalf("a daemon handing over said %s", said)
				}
				return
			}
			if err != nil || tunnel.ControlMessageType(said) != tunnel.MessageTypeTunnelGoodbye {
				t.Fatalf("turning remote drive off said %s (%v), want a goodbye", said, err)
			}
			dialed.sess.Close()
		})
	}
}

// A refused credential is not final: a token check can fail on a platform blip,
// so the next evaluation dials again without the owner acting, and a new
// credential is dialed without waiting out the delay.
func TestAgentdTunnelRetriesARefusal(t *testing.T) {
	s, _ := newTestServer(t)
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	prevDelay := agentdRetryDelay
	agentdRetryDelay = 2 * time.Second
	t.Cleanup(func() { agentdRetryDelay = prevDelay })

	var dials atomic.Int32
	platform := newTLSPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dials.Add(1)
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	prevLink := resolveAgentdLink
	var token atomic.Pointer[string]
	token.Store(new("revoked"))
	resolveAgentdLink = func() (agentdLink, error) {
		return staticLink(strings.TrimPrefix(platform.URL, "https://"), *token.Load()), nil
	}
	t.Cleanup(func() { resolveAgentdLink = prevLink })
	hosttest.UsePlatform(t, &hosttest.Platform{InsecureTLS: true})

	runTunnel(t, s)
	testwait.For(t, "the refusal to surface", func() bool {
		st := s.tunnel.snapshot()
		return st.State == serverapi.RemoteTunnelOff && st.Detail != ""
	})
	s.tunnel.nudge(false)
	testwait.Never(t, 100*time.Millisecond, "a redial before the retry delay", func() bool { return dials.Load() > 1 })
	testwait.For(t, "the evaluation after the delay to redial", func() bool {
		s.tunnel.nudge(false)
		return dials.Load() == 2
	})
	testwait.For(t, "a second refusal in a row to double the delay", func() bool {
		return strings.HasSuffix(s.tunnel.snapshot().Detail, "retrying in 4s")
	})

	refused := time.Now()
	token.Store(new("fresh"))
	s.tunnel.nudge(false)
	testwait.For(t, "a new credential to dial", func() bool { return dials.Load() == 3 })
	if waited := time.Since(refused); waited >= agentdRetryDelay/2 {
		t.Fatalf("a new credential waited %s, as if it were the one refused", waited)
	}
}

func staticLink(host, token string) agentdLink {
	return agentdLink{host: host, key: host + "\x00" + token, token: tunnel.StaticToken(token)}
}

// newTLSPlatform starts handler as a platform over TLS until the test ends.
func newTLSPlatform(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

// useRenewedSignIn signs this process in to platform with signIn, whose access token is read as each dial goes out.
func useRenewedSignIn(t *testing.T, platform *httptest.Server, signIn *hosttest.SignIn) {
	t.Helper()
	t.Setenv("PW_API_KEY", "")
	t.Setenv("PW_CONTEXT", "")
	path, err := parallelworks.DefaultCredentialConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	token, _ := signIn.Token(t.Context())
	credentials := parallelworks.CredentialConfig{CurrentIdentity: "ada", Identities: map[string]parallelworks.Identity{"ada": {
		Server: strings.TrimPrefix(platform.URL, "https://"), Name: "ada", Token: token,
	}}}
	if err := credentials.SaveTo(path); err != nil {
		t.Fatal(err)
	}
	hosttest.UsePlatform(t, &hosttest.Platform{Renewed: signIn, InsecureTLS: true})
}

// A `pw auth login` access token lasts an hour, so a tunnel that redials after
// it expires must dial with a renewed token, not the one it started with.
func TestAgentdTunnelRedialsWithARenewedSignIn(t *testing.T) {
	s, _ := newTestServer(t)
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	signIn := hosttest.NewSignIn("ada-login", "pwoa_first")

	dials := make(chan string, 4)
	upgrader := websocket.Upgrader{}
	platform := newTLSPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != tunnel.AgentdTunnelPath {
			http.NotFound(w, r)
			return
		}
		dials <- r.Header.Get("Authorization")
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		// The access token is renewed while this connection is up; closing it makes the daemon redial.
		signIn.Set("ada-login", "pwoa_renewed")
		ack, _ := json.Marshal(tunnel.TunnelAckMessage{Success: true})
		_ = conn.WriteMessage(websocket.BinaryMessage, append([]byte{tunnel.MessageTypeTunnelAck}, ack...))
		_ = conn.Close()
	}))
	useRenewedSignIn(t, platform, signIn)

	runTunnel(t, s)
	for i, want := range []string{"Bearer pwoa_first", "Bearer pwoa_renewed"} {
		select {
		case got := <-dials:
			if got != want {
				t.Fatalf("dial %d sent %q, want %q", i+1, got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("dial %d never came; tunnel %+v", i+1, s.tunnel.snapshot())
		}
	}
}

// A refused `pw auth login` credential waits out the retry delay through a
// renewal, which is the same sign-in, but signing in again dials at once.
func TestAgentdTunnelRedialsAtOnceAfterSigningInAgain(t *testing.T) {
	s, _ := newTestServer(t)
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	prevDelay := agentdRetryDelay
	// Longer than the test can run, so a second dial can only be one that skipped the delay; no stopwatch to outrun.
	agentdRetryDelay = time.Hour
	t.Cleanup(func() { agentdRetryDelay = prevDelay })

	var dials atomic.Int32
	platform := newTLSPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dials.Add(1)
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	signIn := hosttest.NewSignIn("first", "pwoa_first")
	useRenewedSignIn(t, platform, signIn)

	runTunnel(t, s)
	testwait.For(t, "the refusal to surface", func() bool {
		st := s.tunnel.snapshot()
		return st.State == serverapi.RemoteTunnelOff && st.Detail != ""
	})

	signIn.Set("first", "pwoa_renewed")
	s.tunnel.nudge(false)
	testwait.Never(t, 200*time.Millisecond, "a renewed token to skip the retry delay", func() bool { return dials.Load() > 1 })

	signIn.Set("second", "pwoa_again")
	s.tunnel.nudge(false)
	testwait.For(t, "the new sign-in to dial without waiting out the refused one's delay", func() bool { return dials.Load() == 2 })
}

// runTunnel runs the tunnel until the test ends, joined before the earlier
// cleanups restore the globals it reads.
func runTunnel(t *testing.T, s *appServer) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.tunnel.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func TestAgentdBackoffDoublesPerRefusalUpToTheCap(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute}
	for i, w := range want {
		if got := agentdBackoff(i + 1); got != w {
			t.Errorf("refusal %d: backoff %s, want %s", i+1, got, w)
		}
	}
}
