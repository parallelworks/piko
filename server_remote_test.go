package piko

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func newTestRemoteBridge(t *testing.T, daemon *httptest.Server) *httptest.Server {
	t.Helper()
	return newTestBridge(t, daemon, false)
}

func newTestBridge(t *testing.T, daemon *httptest.Server, viaAgent bool) *httptest.Server {
	t.Helper()
	target, err := url.Parse(daemon.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Header.Set(serverapi.UserHeader, "owner")
		r.Out.Header.Del(serverapi.ViaAgentHeader)
		if viaAgent {
			r.Out.Header.Set(serverapi.ViaAgentHeader, "1")
		}
	}}
	bridge := httptest.NewServer(proxy)
	t.Cleanup(bridge.Close)
	return bridge
}

func unixClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
}

func postSessions(t *testing.T, client *http.Client, body serverapi.CreateSessionRequest, remote bool) (int, string) {
	t.Helper()
	payload, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://daemon/v1/sessions", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if remote {
		req.Header.Set(serverapi.UserHeader, "owner")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

func TestSharedSocketAnswersToTheOwnersSettings(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	mainPath, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- s.serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-served:
		case <-time.After(15 * time.Second):
			t.Error("serve never returned after shutdown")
		}
	})
	testwait.Within(t, 5*time.Second, "the daemon serves", func() bool { return socketAccepting(t.Context(), mainPath) })

	if info, err := os.Stat(mainPath); err != nil {
		t.Fatalf("daemon socket not bound: %v", err)
	} else if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("daemon socket mode %v is not owner-only", perm)
	}
	if sockets, err := filepath.Glob(filepath.Join(filepath.Dir(mainPath), "*.sock")); err != nil || len(sockets) != 1 || sockets[0] != mainPath {
		t.Fatalf("expected one shared socket, got %v (%v)", sockets, err)
	}
	client := unixClient(mainPath)
	t.Cleanup(client.CloseIdleConnections)

	req := serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m", PermissionMode: "bypass-permissions"}
	if status, body := postSessions(t, client, req, true); status != http.StatusForbidden || !strings.Contains(body, `"code":"`+string(problems.RemoteStartOff.Code)+`"`) {
		t.Fatalf("remote create with remoteStart off: status %d, body %s; want 403", status, body)
	}
	if status, body := postSessions(t, client, req, false); status != http.StatusOK || !strings.Contains(body, `"permissionMode":"bypass-permissions"`) {
		t.Fatalf("local bypass create: status %d, body %s; want 200 in bypass mode", status, body)
	}

	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	noSaveErr(t, settings.SaveCodeRemoteNewSessions(true))
	if status, body := postSessions(t, client, req, true); status != http.StatusForbidden || !strings.Contains(body, `"code":"`+string(problems.AboveRemoteCeiling.Code)+`"`) {
		t.Fatalf("remote bypass create under the default ceiling: status %d, body %s; want 403", status, body)
	}
	plain := serverapi.CreateSessionRequest{Workspace: req.Workspace, Model: "o:p/m"}
	if status, body := postSessions(t, client, plain, true); status != http.StatusOK || !strings.Contains(body, `"remoteControl":true`) {
		t.Fatalf("remote create with remoteStart on: status %d, body %s; want 200 with remote control on", status, body)
	}

	noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode("bypass-permissions"))
	if status, body := postSessions(t, client, req, true); status != http.StatusOK || !strings.Contains(body, `"permissionMode":"bypass-permissions"`) {
		t.Fatalf("remote bypass create under a bypass ceiling: status %d, body %s; want 200 in bypass mode", status, body)
	}
}

// Only a session its owner opened with /rc is listed to, or reachable by, a
// remote origin; the choice survives eviction and is written to the header.
func TestRemoteBridgeHidesAndRefusesClosedSessions(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	ws := t.TempDir()
	closedId, openId := NewSessionId(), NewSessionId()
	for id, open := range map[string]bool{closedId: false, openId: true} {
		if _, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m", RemoteControl: new(open)}, false, false); err != nil {
			t.Fatal(err)
		}
		if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, ""); err != nil {
			t.Fatal(err)
		}
	}

	if got := listIds(t, remote.URL); len(got) != 1 || got[0] != openId {
		t.Fatalf("remote listing = %v, want only the opened session %s", got, openId)
	}
	if got := listIds(t, local.URL); len(got) != 2 {
		t.Fatalf("local listing = %v, want both sessions", got)
	}

	if status, body := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+closedId, nil); status != http.StatusForbidden || !strings.Contains(string(body), `"code":"`+string(problems.RemoteControlOff.Code)+`"`) {
		t.Fatalf("remote read of a closed session: status %d, body %s; want 403", status, body)
	}
	if status, body := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+openId, nil); status != http.StatusOK {
		t.Fatalf("remote read of an opened session: status %d, body %s", status, body)
	}
	if status, _ := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+NewSessionId(), nil); status != http.StatusNotFound {
		t.Fatalf("remote read of an unknown session: status %d, want 404", status)
	}

	command := func(base, id, args string) (int, []byte) {
		payload, _ := json.Marshal(serverapi.CommandRequest{Name: "rc", Args: args})
		return do(t, http.MethodPost, base+"/v1/sessions/"+id+"/commands", bytes.NewReader(payload))
	}
	for _, args := range []string{"", "off", "on", " \t "} {
		if status, body := command(remote.URL, openId, args); status != http.StatusForbidden || !strings.Contains(string(body), `"code":"`+string(problems.StandingGrant.Code)+`"`) {
			t.Fatalf("/rc %q from a remote origin: status %d, body %s; want 403", args, status, body)
		}
	}
	if status, body := command(local.URL, openId, "off"); status != http.StatusOK {
		t.Fatalf("/rc off locally: status %d, body %s", status, body)
	}
	if status, _ := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+openId, nil); status != http.StatusForbidden {
		t.Fatalf("after /rc off, remote read: status %d, want 403", status)
	}
	if status, body := command(local.URL, closedId, ""); status != http.StatusOK || !strings.Contains(string(body), "Remote control is on") {
		t.Fatalf("/rc locally: status %d, body %s", status, body)
	}
	if header, _, _, err := LoadSession(closedId); err != nil || !header.RemoteControl {
		t.Fatalf("header after /rc: %+v, %v; want remote_control recorded", header, err)
	}

	// Eviction keeps the choice in the unload record and the header.
	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	if s.get(closedId) != nil || s.get(openId) != nil {
		t.Fatal("the sessions should have been evicted")
	}
	if status, _ := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+closedId, nil); status != http.StatusOK {
		t.Fatalf("evicted opened session through the bridge: status %d, want 200", status)
	}
	if status, _ := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+openId, nil); status != http.StatusForbidden {
		t.Fatalf("evicted closed session through the bridge: status %d, want 403", status)
	}
	if got := listIds(t, remote.URL); len(got) != 1 || got[0] != closedId {
		t.Fatalf("remote listing after eviction = %v, want only %s", got, closedId)
	}
}

// The /rc link resolves through the remote listing, so it can't wait for a
// first message; once no window has the session open, it would only read as
// "Untitled" until the idle sweep deletes it.
func TestRemoteListingShowsAnOpenedSessionBeforeItsFirstMessageWhileOpen(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	ws := t.TempDir()
	closedId, openId := NewSessionId(), NewSessionId()
	unwatch := map[string]func(){}
	for id, open := range map[string]bool{closedId: false, openId: true} {
		ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m", RemoteControl: new(open)}, false, false)
		if err != nil {
			t.Fatal(err)
		}
		_, _, unwatch[id] = ls.watch(0, false)
		t.Cleanup(unwatch[id])
	}

	if got := listIds(t, remote.URL); len(got) != 1 || got[0] != openId {
		t.Fatalf("remote listing = %v, want only the opened session %s", got, openId)
	}
	if got := listIds(t, local.URL); len(got) != 0 {
		t.Fatalf("local listing = %v, want no untouched sessions", got)
	}

	unwatch[openId]()
	if got := listIds(t, remote.URL); len(got) != 0 {
		t.Fatalf("remote listing after the window left = %v, want no untouched sessions", got)
	}
}

func listIds(t *testing.T, base string) []string {
	t.Helper()
	var ids []string
	for _, row := range getJSON[[]serverapi.Session](t, base+"/v1/sessions") {
		ids = append(ids, row.Id)
	}
	return ids
}

// A bridge that dials the socket itself is told where the daemon listens and which protocol to hold it to.
func TestEnsureDaemonSocketNamesTheSocketItChecked(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	mainPath, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	if err := appdirs.EnsureParent(mainPath); err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", mainPath)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(serverapi.Status{ProtocolVersion: serverapi.ProtocolVersion})
	})}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })

	got, err := ensureDaemonSocket(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := (serverapi.DaemonSocket{Socket: mainPath, ProtocolVersion: serverapi.ProtocolVersion}); got != want {
		t.Fatalf("ensureDaemonSocket = %+v, want %+v", got, want)
	}
}

// What decides whether a machine may stop asks a running daemon, and never starts one to ask.
func TestDaemonBusyAsksARunningDaemonOnly(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	mainPath, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	if err := appdirs.EnsureParent(mainPath); err != nil {
		t.Fatal(err)
	}
	busy := func(t *testing.T) string {
		t.Helper()
		var out bytes.Buffer
		cmd := newDaemonBusyCmd()
		cmd.SetOut(&out)
		cmd.SetArgs(nil)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out.String())
	}

	if got := busy(t); got != `{"busy":false}` {
		t.Fatalf("with no daemon: %s", got)
	}
	if _, err := os.Stat(mainPath); err == nil {
		t.Fatal("asking started a daemon")
	}

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", mainPath)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(serverapi.Status{ProtocolVersion: serverapi.ProtocolVersion, Busy: true})
	})}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	if got := busy(t); got != `{"busy":true}` {
		t.Fatalf("with a busy daemon: %s", got)
	}
}

func TestRunTrustedBridgeStatusLines(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	mainPath, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	if err := appdirs.EnsureParent(mainPath); err != nil {
		t.Fatal(err)
	}

	firstLine := func(out string) string {
		line, _, _ := strings.Cut(out, "\n")
		return line
	}

	t.Run("no daemon", func(t *testing.T) {
		var out bytes.Buffer
		err := runTrustedBridge(t.Context(), strings.NewReader(""), &out)
		if err == nil || !strings.HasPrefix(firstLine(out.String()), "ERR "+remoteProxyErrNoDaemon+" ") {
			t.Fatalf("out=%q err=%v", out.String(), err)
		}
	})

	for _, tc := range []struct {
		name    string
		version int
		close   bool
		invalid bool
	}{
		{name: "current protocol", version: serverapi.ProtocolVersion},
		{name: "older protocol", version: serverapi.ProtocolVersion - 1},
		{name: "newer protocol", version: serverapi.ProtocolVersion + 1},
		{name: "closed connection", version: serverapi.ProtocolVersion, close: true},
		{name: "invalid status", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", mainPath)
			if err != nil {
				t.Fatal(err)
			}
			var connections, forwarded atomic.Int32
			server := &http.Server{
				ReadHeaderTimeout: time.Second,
				ConnState: func(_ net.Conn, state http.ConnState) {
					if state == http.StateNew {
						connections.Add(1)
					}
				},
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/status" {
						if tc.close {
							w.Header().Set("Connection", "close")
						}
						if tc.invalid {
							fmt.Fprint(w, "unavailable")
							return
						}
						_ = json.NewEncoder(w).Encode(serverapi.Status{ProtocolVersion: tc.version})
						return
					}
					forwarded.Add(1)
					fmt.Fprint(w, r.Header.Get(serverapi.UserHeader))
				}),
			}
			served := make(chan error, 1)
			go func() { served <- server.Serve(ln) }()
			t.Cleanup(func() {
				server.Close()
				if err := <-served; !errors.Is(err, http.ErrServerClosed) {
					t.Errorf("serve: %v", err)
				}
			})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://daemon/echo", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set(serverapi.UserHeader, "owner")
			req.Close = true
			var in, out bytes.Buffer
			if err := req.Write(&in); err != nil {
				t.Fatal(err)
			}
			err = runTrustedBridge(t.Context(), &in, &out)
			if tc.version != serverapi.ProtocolVersion || tc.close || tc.invalid {
				if err == nil || !strings.HasPrefix(firstLine(out.String()), "ERR "+remoteProxyErrDaemonOutdate+" ") || forwarded.Load() != 0 || in.Len() == 0 {
					t.Fatalf("incompatible daemon: out=%q err=%v forwarded=%d unread=%d", out.String(), err, forwarded.Load(), in.Len())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			r := bufio.NewReader(&out)
			if status, _ := r.ReadString('\n'); status != remoteProxyOK+"\n" {
				t.Fatalf("status line %q", status)
			}
			resp, err := http.ReadResponse(r, req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusOK || string(body) != "owner" {
				t.Fatalf("forwarded response: status=%d body=%q err=%v", resp.StatusCode, body, err)
			}
			if connections.Load() != 1 || forwarded.Load() != 1 {
				t.Fatalf("connections=%d forwarded=%d; want one connection for probe and forwarding", connections.Load(), forwarded.Load())
			}
		})
	}
}

func TestRemoteStartDoesNotRequireNewSessionsDefault(t *testing.T) {
	s, srv := newTestServer(t)
	remote := newTestRemoteBridge(t, srv)
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	status, body := postJSON(t, remote.URL+"/v1/sessions", serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"})
	if status != http.StatusOK {
		t.Fatalf("create: %d %s", status, body)
	}
	var detail serverapi.SessionDetail
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	if status, body := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+detail.Id, nil); status != http.StatusOK {
		t.Fatalf("remote session inaccessible after creation: %d %s", status, body)
	}
	local, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if local.agent.RemoteControl() {
		t.Fatal("allowing remote starts must not open locally created sessions")
	}
}

func TestRemoteStartDependsOnConnection(t *testing.T) {
	s, srv := newTestServer(t)
	agent, direct := newTestBridge(t, srv, true), newTestRemoteBridge(t, srv)
	ws := t.TempDir()
	create := serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m"}
	closed, err := s.createSession(NewSessionId(), create, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := do(t, http.MethodGet, agent.URL+"/v1/sessions/"+closed.currentId(), nil); status != http.StatusForbidden || !strings.Contains(string(body), string(problems.RemoteControlOff.Code)) {
		t.Fatalf("closed session through an agent: %d %s; want remote_control_off", status, body)
	}
	if status, body := postJSON(t, direct.URL+"/v1/sessions", create); status != http.StatusForbidden || !strings.Contains(string(body), string(problems.RemoteStartOff.Code)) {
		t.Fatalf("direct create: %d %s; want remote_start_off", status, body)
	}
	if status, body := postJSON(t, agent.URL+"/v1/sessions", create); status != http.StatusOK || !bytes.Contains(body, []byte(`"remoteControl":true`)) {
		t.Fatalf("create through an agent: %d %s; want 200 with remote control on", status, body)
	}
	create.PermissionMode = "bypass-permissions"
	if status, body := postJSON(t, agent.URL+"/v1/sessions", create); status != http.StatusForbidden || !strings.Contains(string(body), string(problems.AboveRemoteCeiling.Code)) {
		t.Fatalf("bypass through an agent: %d %s; want above_remote_ceiling", status, body)
	}
	image := serverapi.StagedImageRequest{Mime: "image/png", Data: encodedPNG(t, 2, 2)}
	if status, body := postJSON(t, agent.URL+"/v1/images", image); status != http.StatusOK {
		t.Fatalf("stage through an agent: %d %s; want 200", status, body)
	}
	for _, path := range []string{
		"/v1/directories?" + url.Values{"path": {ws}}.Encode(),
		"/v1/palette?" + url.Values{"workspace": {ws}, "model": {"o:p/m"}}.Encode(),
		"/v1/inference/models",
	} {
		if status, body := do(t, http.MethodGet, direct.URL+path, nil); status != http.StatusForbidden {
			t.Errorf("direct GET %s: %d %s; want 403", path, status, body)
		}
		if status, body := do(t, http.MethodGet, agent.URL+path, nil); status != http.StatusOK {
			t.Errorf("agent GET %s: %d %s; want 200", path, status, body)
		}
	}
}

func TestRemoteStartStatusIsPerConnection(t *testing.T) {
	_, srv := newTestServer(t)
	agent, direct := newTestBridge(t, srv, true), newTestRemoteBridge(t, srv)
	for _, c := range []struct {
		name string
		url  string
		want bool
	}{{"agent", agent.URL, true}, {"direct", direct.URL, false}, {"local", srv.URL, false}} {
		if got := getJSON[serverapi.Status](t, c.url+"/v1/status").RemoteStart; got != c.want {
			t.Errorf("%s status reports remoteStart %v, want %v", c.name, got, c.want)
		}
	}
	if getJSON[serverapi.RemotePolicy](t, agent.URL+"/v1/remote-policy").Start {
		t.Fatal("agent login changed the host's policy")
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, agent.URL+"/v1/sessions", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if listed, ok := serverapi.DecodeStatusHeader(resp.Header.Get(serverapi.StatusHeader)); !ok || !listed.RemoteStart {
		t.Fatalf("session listing through an agent: %+v (sent %v); want remoteStart", listed, ok)
	}
}

func TestSelfConnectIgnoresViaAgentHeader(t *testing.T) {
	s, _ := newTestServer(t)
	tunnel := httptest.NewServer(forceRemote(s.handler()))
	t.Cleanup(tunnel.Close)
	forged := newTestBridge(t, tunnel, true)
	create := serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}
	if status, body := postJSON(t, forged.URL+"/v1/sessions", create); status != http.StatusForbidden || !strings.Contains(string(body), string(problems.RemoteStartOff.Code)) {
		t.Fatalf("create with forged marker: %d %s; want remote_start_off", status, body)
	}
	if getJSON[serverapi.Status](t, forged.URL+"/v1/status").RemoteStart {
		t.Fatal("self-connect reported remote start enabled with a forged marker")
	}
}

func TestViaAgentRespectsManagedPolicy(t *testing.T) {
	_, srv := newTestServer(t)
	agent := newTestBridge(t, srv, true)
	useSystemCode(t, `{"managed":true,"remoteControl":{"start":false}}`)
	if getJSON[serverapi.Status](t, agent.URL+"/v1/status").RemoteStart {
		t.Fatal("an agent login overrode the administrator's policy")
	}
	create := serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}
	if status, body := postJSON(t, agent.URL+"/v1/sessions", create); status != http.StatusForbidden || !strings.Contains(string(body), string(problems.RemoteStartOff.Code)) {
		t.Fatalf("managed refusal through an agent: %d %s; want remote_start_off", status, body)
	}
	useSystemCode(t, managedMachine)
	if !getJSON[serverapi.Status](t, agent.URL+"/v1/status").RemoteStart {
		t.Fatal("the administrator enabled remote start but the agent cannot start")
	}
}

func TestRemoteWatchStopsAfterRevocation(t *testing.T) {
	for _, clear := range []bool{false, true} {
		t.Run(fmt.Sprintf("clear=%v", clear), func(t *testing.T) {
			s, local := newTestServer(t)
			remote := newTestRemoteBridge(t, local)
			ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m", RemoteControl: new(true)}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			connect := func(base string) *websocket.Conn {
				t.Helper()
				conn, resp, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(base, "http")+"/v1/sessions/"+ls.currentId()+"/events", nil)
				if resp != nil {
					resp.Body.Close()
				}
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.Close() })
				if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
				return conn
			}
			remoteConn, localConn := connect(remote.URL), connect(local.URL)
			ls.emit(serverapi.StreamEvent{Type: "notice", Content: "ready"})
			readUntil := func(conn *websocket.Conn, content string) {
				t.Helper()
				for {
					var ev serverapi.StreamEvent
					if err := conn.ReadJSON(&ev); err != nil {
						t.Fatal(err)
					}
					if ev.Content == content {
						return
					}
				}
			}
			readUntil(remoteConn, "ready")
			readUntil(localConn, "ready")
			if clear {
				if _, _, err := s.clearSession(t.Context(), ls.currentId(), false, ""); err != nil {
					t.Fatal(err)
				}
				ls.emit(serverapi.StreamEvent{Type: "notice", Content: "cleared"})
				readUntil(remoteConn, "cleared")
				readUntil(localConn, "cleared")
			}
			ls.agent.SetRemoteControl(false)
			ls.emit(serverapi.StreamEvent{Type: "notice", Content: "private"})
			for {
				var ev serverapi.StreamEvent
				if err := remoteConn.ReadJSON(&ev); err != nil {
					if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
						t.Fatal("remote watcher was not disconnected")
					}
					break
				}
				if ev.Content == "private" {
					t.Fatal("remote watcher received private data after /rc off")
				}
			}
			readUntil(localConn, "private")
		})
	}
}

// A remote origin may open and close directories for the session, at create, with /add-dir and with /permissions remove dir, but not save or unsave one.
func TestRemoteOriginAddsSessionDirectoriesOnly(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	ws, created, saved, added := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	writeJSON(t, settings.ProjectSettingsPath(ws, "settings.local.json"), map[string]any{"permissions": map[string]any{"additionalDirectories": []string{saved}}})
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	localSettings, err := os.ReadFile(settings.ProjectSettingsPath(ws, "settings.local.json"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m", AllowedTools: []string{"Bash"}}, false, true); err == nil {
		t.Fatal("a remote create pre-approved commands")
	}
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m", AddDirs: []string{created}, RemoteControl: new(true)}, false, true)
	if err != nil {
		t.Fatalf("a remote create with addDirs: %v", err)
	}

	command := func(name, args string) (int, string) {
		payload, _ := json.Marshal(serverapi.CommandRequest{Name: name, Args: args})
		status, body := do(t, http.MethodPost, remote.URL+"/v1/sessions/"+ls.id+"/commands", bytes.NewReader(payload))
		return status, string(body)
	}
	standing := func(status int, body string) bool {
		return status == http.StatusForbidden && strings.Contains(body, `"code":"`+string(problems.StandingGrant.Code)+`"`)
	}
	if status, body := command("add-dir", "--remember "+added); !standing(status, body) {
		t.Fatalf("/add-dir --remember from a remote origin: status %d, body %s; want 403", status, body)
	}
	if status, body := command("add-dir", added); status != http.StatusOK || !strings.Contains(body, "for this session") || strings.Contains(body, "/permissions") {
		t.Fatalf("/add-dir from a remote origin: status %d, body %s; want it added, with no pointer to the terminal's /permissions", status, body)
	}
	if status, body := command("add-dir", ""); status != http.StatusOK || strings.Contains(body, "--remember") || !strings.Contains(body, "Usage: /add-dir <path>") {
		t.Errorf("bare /add-dir from a remote origin: status %d, body %s; want a usage without --remember", status, body)
	}
	want := []serverapi.AddedDirectory{{Path: canonicalizePath(created)}, {Path: canonicalizePath(saved), Scopes: []string{"local"}}, {Path: canonicalizePath(added)}}
	if got := ls.stateSnapshot().AddDirs; !slices.EqualFunc(got, want, func(a, b serverapi.AddedDirectory) bool { return a.Path == b.Path && slices.Equal(a.Scopes, b.Scopes) }) {
		t.Errorf("state addDirs = %+v, want %+v", got, want)
	}
	if status, body := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+ls.id, nil); status != http.StatusOK || !strings.Contains(string(body), `"addDirs":[{"path":"`+want[0].Path) {
		t.Errorf("session detail: status %d, body %s; want addDirs", status, body)
	}

	if status, body := command("permissions", "remove dir "+saved); !standing(status, body) {
		t.Fatalf("removing a saved directory from a remote origin: status %d, body %s; want 403", status, body)
	}
	if data, _ := os.ReadFile(settings.ProjectSettingsPath(ws, "settings.local.json")); string(data) != string(localSettings) {
		t.Errorf("a remote origin changed the local settings:\n%s", data)
	}
	if status, body := command("permissions", "remove dir "+added); status != http.StatusOK || !strings.Contains(body, `"output":"Removed directory `) {
		t.Fatalf("removing a session directory from a remote origin: status %d, body %s", status, body)
	}
	want = want[:2]
	if got := ls.agent.AddedDirs(); !slices.Equal(got, []string{want[0].Path, want[1].Path}) {
		t.Errorf("after the remote removal the session opens %q", got)
	}

	if err := AppendMessageAs(ls.id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, ""); err != nil {
		t.Fatal(err)
	}
	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	if s.get(ls.id) != nil {
		t.Fatal("the session should have been evicted")
	}
	readopted, err := s.createSession(ls.id, serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m"}, true, true)
	if err != nil {
		t.Fatalf("re-adopting the evicted session: %v", err)
	}
	if got := readopted.agent.AddedDirs(); !slices.Equal(got, []string{want[0].Path, want[1].Path}) {
		t.Errorf("after eviction the session opens %q", got)
	}
}
