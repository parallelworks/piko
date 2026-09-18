package code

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
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/core/internal/httpheaders"
	"github.com/parallelworks/core/internal/testwait"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// Every identity header is dropped and the daemon's own user stamped, forged or absent alike.
func TestRemoteHandlerReplacesIdentityHeaders(t *testing.T) {
	var seen http.Header
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
	})
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	srv := httptest.NewServer(s.remoteHandler(inner, "daemon-owner"))
	defer srv.Close()

	for name, headers := range map[string]map[string]string{
		"forged":  {httpheaders.UserHeader: "root", httpheaders.SubjectHeader: "user:root", httpheaders.UserTokenHeader: "tok", httpheaders.ImpersonatedByHeader: "x"},
		"omitted": {},
	} {
		t.Run(name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/status", nil)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if got := seen.Get(httpheaders.UserHeader); got != "daemon-owner" {
				t.Fatalf("%s = %q, want the daemon's own user", httpheaders.UserHeader, got)
			}
			for _, h := range []string{httpheaders.SubjectHeader, httpheaders.UserTokenHeader, httpheaders.ImpersonatedByHeader} {
				if seen.Get(h) != "" {
					t.Fatalf("%s must be stripped, got %q", h, seen.Get(h))
				}
			}
		})
	}
}

func unixClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
}

func postSessions(t *testing.T, client *http.Client, body serverapi.CreateSessionRequest) (int, string) {
	t.Helper()
	payload, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://daemon/v1/sessions", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

// The remote socket is remote by construction, with no header from the client
// involved, and it answers to the owner's settings alone: no remote start until
// remoteStart is on, no bypass until remoteMaxPermissionMode allows it.
func TestRemoteSocketAnswersToTheOwnersSettings(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	if _, err := DaemonRemoteSocketPath(); err != nil {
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
	testwait.Within(t, 5*time.Second, "socketAccepting(t.Context())", func() bool { return socketAccepting(t.Context()) })

	mainPath, _ := DaemonSocketPath()
	remotePath, _ := DaemonRemoteSocketPath()
	if info, err := os.Stat(remotePath); err != nil {
		t.Fatalf("remote socket not bound: %v", err)
	} else if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("remote socket mode %v is not owner-only", perm)
	}

	req := serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m", PermissionMode: "bypass-permissions"}
	if status, body := postSessions(t, unixClient(remotePath), req); status != http.StatusForbidden || !strings.Contains(body, "starting sessions from a remote origin is off") {
		t.Fatalf("remote create with remoteStart off: status %d, body %s; want 403", status, body)
	}
	if status, body := postSessions(t, unixClient(mainPath), req); status != http.StatusOK || !strings.Contains(body, `"permissionMode":"bypass-permissions"`) {
		t.Fatalf("local bypass create: status %d, body %s; want 200 in bypass mode", status, body)
	}

	settings.SaveCodeRemoteStart(true)
	settings.SaveCodeRemoteNewSessions(true)
	if status, body := postSessions(t, unixClient(remotePath), req); status != http.StatusForbidden || !strings.Contains(body, "above the remote permission ceiling") {
		t.Fatalf("remote bypass create under the default ceiling: status %d, body %s; want 403", status, body)
	}
	plain := serverapi.CreateSessionRequest{Workspace: req.Workspace, Model: "o:p/m"}
	if status, body := postSessions(t, unixClient(remotePath), plain); status != http.StatusOK || !strings.Contains(body, `"remoteControl":true`) {
		t.Fatalf("remote create with remoteStart on: status %d, body %s; want 200 with remote control on", status, body)
	}

	settings.SaveCodeRemoteMaxPermissionMode("bypass-permissions")
	if status, body := postSessions(t, unixClient(remotePath), req); status != http.StatusOK || !strings.Contains(body, `"permissionMode":"bypass-permissions"`) {
		t.Fatalf("remote bypass create under a bypass ceiling: status %d, body %s; want 200 in bypass mode", status, body)
	}
}

// Only a session its owner opened with /rc is listed to, or reachable by, a
// remote origin; the choice survives eviction and is written to the header.
func TestRemoteListenerHidesAndRefusesClosedSessions(t *testing.T) {
	s, local := newTestServer(t)
	remote := httptest.NewServer(s.remoteHandler(s.handler(), "owner"))
	t.Cleanup(remote.Close)
	ws := t.TempDir()
	closedId, openId := NewSessionId(), NewSessionId()
	for id, open := range map[string]bool{closedId: false, openId: true} {
		if _, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m", RemoteControl: new(open)}, false, false); err != nil {
			t.Fatal(err)
		}
		if err := appendMessage(id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, false); err != nil {
			t.Fatal(err)
		}
	}

	listIds := func(base string) []string {
		t.Helper()
		status, body := do(t, http.MethodGet, base+"/v1/sessions", nil)
		if status != http.StatusOK {
			t.Fatalf("list: status %d, body %s", status, body)
		}
		var rows []serverapi.Session
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.Id)
		}
		return ids
	}
	if got := listIds(remote.URL); len(got) != 1 || got[0] != openId {
		t.Fatalf("remote listing = %v, want only the opened session %s", got, openId)
	}
	if got := listIds(local.URL); len(got) != 2 {
		t.Fatalf("local listing = %v, want both sessions", got)
	}

	if status, body := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+closedId, nil); status != http.StatusForbidden || !strings.Contains(string(body), "remote control is off") {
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
		if status, body := command(remote.URL, openId, args); status != http.StatusForbidden {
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
		t.Fatalf("evicted opened session over the remote listener: status %d, want 200", status)
	}
	if status, _ := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+openId, nil); status != http.StatusForbidden {
		t.Fatalf("evicted closed session over the remote listener: status %d, want 403", status)
	}
	if got := listIds(remote.URL); len(got) != 1 || got[0] != closedId {
		t.Fatalf("remote listing after eviction = %v, want only %s", got, closedId)
	}
}

func TestRunRemoteProxyStatusLines(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	mainPath, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	remotePath, _ := DaemonRemoteSocketPath()

	firstLine := func(out string) string {
		line, _, _ := strings.Cut(out, "\n")
		return line
	}

	t.Run("no daemon", func(t *testing.T) {
		var out bytes.Buffer
		err := runRemoteProxy(t.Context(), strings.NewReader(""), &out)
		if err == nil || !strings.HasPrefix(firstLine(out.String()), "ERR "+remoteProxyErrNoDaemon+" ") {
			t.Fatalf("out=%q err=%v", out.String(), err)
		}
	})

	t.Run("daemon without remote listener", func(t *testing.T) {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", mainPath)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
		var out bytes.Buffer
		err = runRemoteProxy(t.Context(), strings.NewReader(""), &out)
		if err == nil || !strings.HasPrefix(firstLine(out.String()), "ERR "+remoteProxyErrDaemonOutdate+" ") {
			t.Fatalf("out=%q err=%v", out.String(), err)
		}
	})

	t.Run("remote listener answers", func(t *testing.T) {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", remotePath)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = io.Copy(c, c)
		}()
		pr, pw := io.Pipe()
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() { done <- runRemoteProxy(t.Context(), pr, &out) }()
		_, _ = io.WriteString(pw, "ping\n")
		pw.Close()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(&out)
		status, _ := r.ReadString('\n')
		if status != remoteProxyOK+"\n" {
			t.Fatalf("status line %q", status)
		}
		echoed, _ := r.ReadString('\n')
		if echoed != "ping\n" {
			t.Fatalf("echo %q", echoed)
		}
	})
}

func TestRemoteStartDoesNotRequireNewSessionsDefault(t *testing.T) {
	s, _ := newTestServer(t)
	remote := httptest.NewServer(s.remoteHandler(s.handler(), "owner"))
	t.Cleanup(remote.Close)
	settings.SaveCodeRemoteStart(true)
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

func TestRemoteWatchStopsAfterRevocation(t *testing.T) {
	for _, clear := range []bool{false, true} {
		t.Run(fmt.Sprintf("clear=%v", clear), func(t *testing.T) {
			s, local := newTestServer(t)
			remote := httptest.NewServer(s.remoteHandler(s.handler(), "owner"))
			t.Cleanup(remote.Close)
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
				if _, _, err := s.clearSession(t.Context(), ls.currentId(), false); err != nil {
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
