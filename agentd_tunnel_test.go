package code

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
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/core/internal/auth"
	"github.com/parallelworks/core/internal/auth/authtest"
	"github.com/parallelworks/core/internal/client"
	"github.com/parallelworks/core/internal/httpheaders"
	sshwslib "github.com/parallelworks/core/internal/sshws"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/zalando/go-keyring"
)

func TestLoadMachineIdIsStableAndRepairsAGarbledFile(t *testing.T) {
	setTestHome(t)
	first, err := loadMachineId()
	if err != nil {
		t.Fatal(err)
	}
	if !sshwslib.AgentdMachineIDPattern.MatchString(first) {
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
	if repaired == first || !sshwslib.AgentdMachineIDPattern.MatchString(repaired) {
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
	if want, _, _ := s.tunnel.wanted(); want {
		t.Fatal("nothing is shared on a fresh machine")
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
	if want, _, _ := s.tunnel.wanted(); want {
		t.Fatal("a daemon handing over leaves the tunnel to its successor")
	}
	s.handoff.Store(nil)

	noSaveErr(t, settings.SaveCodeRemoteSelfConnect(false))
	want, detail, _ := s.tunnel.wanted()
	if want || detail == "" {
		t.Fatalf("self-connect off must keep the tunnel down and say why: want %v, detail %q", want, detail)
	}
}

func TestForceRemoteMarksTunnelRequests(t *testing.T) {
	var got string
	h := forceRemote(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Get(httpheaders.UserHeader)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/status", nil))
	if got == "" {
		t.Fatal("a tunnel request without X-PW-User must still be remote")
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/status", nil)
	req.Header.Set(httpheaders.UserHeader, "alice")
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
	platform := authtest.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != sshwslib.AgentdTunnelPath || r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ack, _ := json.Marshal(sshwslib.TunnelAckMessage{Success: true})
		if err := conn.WriteMessage(websocket.BinaryMessage, append([]byte{sshwslib.MessageTypeTunnelAck}, ack...)); err != nil {
			return
		}
		sess, err := yamux.Client(sshwslib.NewWsNetConn(conn), sshwslib.TunnelYamuxConfig())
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
	prevInsecure := client.InsecureTLS
	client.InsecureTLS = true
	t.Cleanup(func() { client.InsecureTLS = prevInsecure })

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
		if _, err := io.WriteString(stream, sshwslib.ConnectPWCodeHeader+"alice\n"+raw); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(stream)
		status, err := reader.ReadString('\n')
		if err != nil || status != sshwslib.StreamStatusOK+"\n" {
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

			type tunnel struct {
				sess    *yamux.Session
				control net.Conn
			}
			tunnels := make(chan tunnel, 1)
			upgrader := websocket.Upgrader{}
			platform := authtest.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				ack, _ := json.Marshal(sshwslib.TunnelAckMessage{Success: true, Capabilities: []string{sshwslib.TunnelCapabilityGoodbye}})
				if err := conn.WriteMessage(websocket.BinaryMessage, append([]byte{sshwslib.MessageTypeTunnelAck}, ack...)); err != nil {
					return
				}
				sess, err := yamux.Client(sshwslib.NewWsNetConn(conn), sshwslib.TunnelYamuxConfig())
				if err != nil {
					return
				}
				control, err := sess.Open()
				if err != nil {
					return
				}
				tunnels <- tunnel{sess, control}
				t.Cleanup(func() { sess.Close() })
			}))
			prevLink := resolveAgentdLink
			resolveAgentdLink = func() (agentdLink, error) {
				return staticLink(strings.TrimPrefix(platform.URL, "https://"), "test-token"), nil
			}
			t.Cleanup(func() { resolveAgentdLink = prevLink })
			prevInsecure := client.InsecureTLS
			client.InsecureTLS = true
			t.Cleanup(func() { client.InsecureTLS = prevInsecure })

			runTunnel(t, s)
			var dialed tunnel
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
			if err != nil || sshwslib.ControlMessageType(said) != sshwslib.MessageTypeTunnelGoodbye {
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
	platform := authtest.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
	prevInsecure := client.InsecureTLS
	client.InsecureTLS = true
	t.Cleanup(func() { client.InsecureTLS = prevInsecure })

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

// runTunnel runs the tunnel until the test ends, joined before the earlier
// cleanups restore the globals it reads.
func staticLink(host, token string) agentdLink {
	return agentdLink{host: host, key: host + "\x00" + token, token: sshwslib.StaticToken(token)}
}

// A `pw auth login` access token lasts an hour, so a tunnel that redials after
// it expires must dial with a renewed token, not the one it started with.
func TestAgentdTunnelRedialsWithARenewedSignIn(t *testing.T) {
	s, _ := newTestServer(t)
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	keyring.MockInit()
	t.Setenv("PW_API_KEY", "")
	t.Setenv("PW_CONTEXT", "")

	dials := make(chan string, 4)
	upgrader := websocket.Upgrader{}
	platform := authtest.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case authtest.OpenIDConfigurationPath:
			authtest.ServeOpenIDConfiguration(w, r)
		case "/api/oidc/token":
			if r.PostFormValue("grant_type") != "refresh_token" || r.PostFormValue("refresh_token") != "pwor_first" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"pwoa_renewed","refresh_token":"pwor_second","expires_in":3600,"token_type":"Bearer"}`)
		case sshwslib.AgentdTunnelPath:
			dials <- r.Header.Get("Authorization")
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			// The access token expires while this connection is up; closing it makes the daemon redial.
			expireSignIn(t)
			ack, _ := json.Marshal(sshwslib.TunnelAckMessage{Success: true})
			_ = conn.WriteMessage(websocket.BinaryMessage, append([]byte{sshwslib.MessageTypeTunnelAck}, ack...))
			_ = conn.Close()
		default:
			http.NotFound(w, r)
		}
	}))
	prevHTTP := auth.HTTPClientOverride
	auth.HTTPClientOverride = platform.Client()
	t.Cleanup(func() { auth.HTTPClientOverride = prevHTTP })
	prevInsecure := client.InsecureTLS
	client.InsecureTLS = true
	t.Cleanup(func() { client.InsecureTLS = prevInsecure })

	host := strings.TrimPrefix(platform.URL, "https://")
	if err := auth.CreateOrUpdateCredentialsFile(&auth.CredentialFileFormat{
		CurrentIdentity: "ada",
		Identities: map[string]auth.Identity{"ada": {
			Server: host, Name: "ada", CanonicalName: "user:ada@" + host, Organization: "acme", Token: "pwoa_first",
			OAuth: &auth.OAuthSession{ClientId: auth.OAuthClientId, ExpiresAt: time.Now().Add(time.Hour), RefreshToken: "pwor_first"},
		}},
	}); err != nil {
		t.Fatal(err)
	}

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
	keyring.MockInit()
	t.Setenv("PW_API_KEY", "")
	t.Setenv("PW_CONTEXT", "")
	prevDelay := agentdRetryDelay
	// Longer than the test can run, so a second dial can only be one that skipped the delay; no stopwatch to outrun.
	agentdRetryDelay = time.Hour
	t.Cleanup(func() { agentdRetryDelay = prevDelay })

	var dials atomic.Int32
	platform := authtest.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == authtest.OpenIDConfigurationPath {
			authtest.ServeOpenIDConfiguration(w, r)
			return
		}
		if r.URL.Path == "/api/oidc/token" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"pwoa_renewed","refresh_token":"pwor_second","expires_in":3600}`)
			return
		}
		dials.Add(1)
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	prevHTTP := auth.HTTPClientOverride
	auth.HTTPClientOverride = platform.Client()
	t.Cleanup(func() { auth.HTTPClientOverride = prevHTTP })
	prevInsecure := client.InsecureTLS
	client.InsecureTLS = true
	t.Cleanup(func() { client.InsecureTLS = prevInsecure })

	host := strings.TrimPrefix(platform.URL, "https://")
	saveSignIn := func(signInId, token string, expiresAt time.Time) {
		t.Helper()
		if err := auth.CreateOrUpdateCredentialsFile(&auth.CredentialFileFormat{
			CurrentIdentity: "ada",
			Identities: map[string]auth.Identity{"ada": {
				Server: host, Name: "ada", CanonicalName: "user:ada@" + host, Organization: "acme", Token: token,
				OAuth: &auth.OAuthSession{ClientId: auth.OAuthClientId, SignInId: signInId, ExpiresAt: expiresAt, RefreshToken: "pwor_first"},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	saveSignIn("first", "pwoa_first", time.Now().Add(time.Hour))

	runTunnel(t, s)
	testwait.For(t, "the refusal to surface", func() bool {
		st := s.tunnel.snapshot()
		return st.State == serverapi.RemoteTunnelOff && st.Detail != ""
	})

	saveSignIn("first", "pwoa_first", time.Now().Add(-time.Minute))
	if token, err := (auth.SignIn{ContextName: "ada"}).Token(t.Context()); err != nil || token != "pwoa_renewed" {
		t.Fatalf("renewal gave %q (%v)", token, err)
	}
	s.tunnel.nudge(false)
	testwait.Never(t, 200*time.Millisecond, "a renewed token to skip the retry delay", func() bool { return dials.Load() > 1 })

	saveSignIn("second", "pwoa_again", time.Now().Add(time.Hour))
	s.tunnel.nudge(false)
	testwait.For(t, "the new sign-in to dial without waiting out the refused one's delay", func() bool { return dials.Load() == 2 })
}

func expireSignIn(t *testing.T) {
	credentials, err := auth.GetCredentialsFromFilesystem()
	if err != nil {
		t.Error(err)
		return
	}
	identity := credentials.Identities["ada"]
	if identity.OAuth == nil || identity.Token != "pwoa_first" {
		return
	}
	identity.OAuth.ExpiresAt = time.Now().Add(-time.Minute)
	credentials.Identities["ada"] = identity
	if err := auth.CreateOrUpdateCredentialsFile(credentials); err != nil {
		t.Error(err)
	}
}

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
