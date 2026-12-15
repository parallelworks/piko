package piko

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/parallelworks/foundation/problem/humaproblem"
	"github.com/parallelworks/piko/serverapi"
)

func TestRewindAndBranchOnOlderDaemon(t *testing.T) {
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var response string
		switch r.URL.Path {
		case "/v1/status":
			response = `{"protocolVersion":2}`
		case "/v1/sessions/s/rewind":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read rewind request: %v", err)
				return
			}
			if strings.Contains(string(body), `"client"`) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			response = `{"prompt":"edit this","mode":"conversation"}`
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if _, err := io.WriteString(w, response); err != nil {
			t.Errorf("write %s response: %v", r.URL.Path, err)
		}
	}))
	dial := srv.Client().Transport.(*http.Transport).DialContext
	conn := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
		return dial(ctx, "tcp", "daemon")
	})
	t.Cleanup(conn.http.CloseIdleConnections)
	got, err := conn.rewind(t.Context(), "s", "one", serverapi.RewindConversation, "window")
	if err != nil || got.Prompt != "edit this" {
		t.Fatalf("rewind = %+v, %v", got, err)
	}
	runner := &ClientRunner{ctx: t.Context(), conn: conn}
	if _, err := runner.BranchSession(); err == nil || !strings.Contains(err.Error(), "update the daemon") {
		t.Fatalf("expected /branch to require a newer daemon, got %v", err)
	}
}

func TestEnableExistingOnOlderDaemon(t *testing.T) {
	srv := httptest.NewTestServer(t, http.NotFoundHandler())
	dial := srv.Client().Transport.(*http.Transport).DialContext
	conn := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
		return dial(ctx, "tcp", "daemon")
	})
	t.Cleanup(conn.http.CloseIdleConnections)
	if _, err := conn.enableExistingRemoteControl(t.Context()); err == nil || !strings.Contains(err.Error(), "restart the daemon") {
		t.Fatalf("missing route should suggest a daemon restart, got %v", err)
	}
}

func TestDecodeDaemonError(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "masked handler error keeps the reason",
			body: `{"title":"Internal Server Error","status":500,"detail":"unexpected error occurred","errors":[{"message":"API error 401 Unauthorized: Unauthorized"}]}`,
			want: "unexpected error occurred: API error 401 Unauthorized: Unauthorized",
		},
		{
			name: "detail alone when no reasons are attached",
			body: `{"title":"Not Found","status":404,"detail":"session not found"}`,
			want: "session not found",
		},
		{
			name: "duplicate reason is not repeated",
			body: `{"detail":"session not found","errors":[{"message":"session not found"}]}`,
			want: "session not found",
		},
		{
			name: "problem field details are joined",
			body: `{"type":"/problems/validation","status":422,"detail":"validation failed","code":"validation","errors":[{"code":"required","detail":"name is required","pointer":"#/name"}]}`,
			want: "validation failed: name is required",
		},
		{
			name: "non-json body reaches the caller verbatim",
			body: "socket closed\n",
			want: "socket closed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{Status: "500 Internal Server Error", Body: io.NopCloser(strings.NewReader(tt.body))}
			if got := decodeDaemonError(resp); got != tt.want {
				t.Errorf("decodeDaemonError() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCreateSessionAcrossDaemonUpgrade(t *testing.T) {
	humaproblem.Install(humaproblem.Options{Debug: true})
	tests := []struct {
		name          string
		currentDaemon bool
		backends      []string
		backend       string
		model         string
		account       string
		wantError     string
	}{
		{name: "saved native model on older daemon", backend: "native"},
		{name: "explicit native model on older daemon", backend: "native", model: "o:p/m"},
		{name: "default account on older daemon", backend: "native", account: "default"},
		{name: "default account without backend on older daemon", account: "default"},
		{name: "Claude backend on older daemon", backend: "claude-code", model: "claude-code/default", wantError: "restart the piko daemon before starting a Claude Code session"},
		{name: "Claude model on older daemon", model: "claude-code/default", wantError: "restart the piko daemon before starting a Claude Code session"},
		{name: "named account on older daemon", backend: "claude-code", model: "claude-code/default", account: "work", wantError: "restart the piko daemon before selecting a Claude account"},
		{name: "native backend on current daemon", currentDaemon: true, backend: "native", model: "o:p/m"},
		{name: "default account on current daemon", currentDaemon: true, backend: "claude-code", model: "claude-code/default", account: "default"},
		{name: "named account on current daemon", currentDaemon: true, backend: "claude-code", model: "claude-code/default", account: "work"},
		{name: "native backend on daemon listing backends", currentDaemon: true, backends: []string{"native", "claude-code"}, backend: "native", model: "o:p/m"},
		{name: "Claude model on daemon listing backends", currentDaemon: true, backends: []string{"native", "claude-code"}, model: "claude-code/default"},
		{name: "named account on daemon listing backends", currentDaemon: true, backends: []string{"native", "claude-code"}, backend: "claude-code", model: "claude-code/default", account: "work"},
		{name: "native backend on daemon listing native alone", currentDaemon: true, backends: []string{"native"}, backend: "native", model: "o:p/m"},
		{name: "Claude model on daemon listing native alone", currentDaemon: true, backends: []string{"native"}, model: "claude-code/default", wantError: "restart the piko daemon before starting a Claude Code session"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, api := humatest.New(t)
			huma.Get(api, "/v1/status", func(context.Context, *struct{}) (*struct{ Body serverapi.Status }, error) {
				return &struct{ Body serverapi.Status }{Body: serverapi.Status{
					ProtocolVersion: serverapi.ProtocolVersion,
					ClaudeAccounts:  tt.currentDaemon,
					Backends:        tt.backends,
				}}, nil
			})
			var sent *serverapi.CreateSessionRequest
			huma.Post(api, "/v1/sessions", func(_ context.Context, in *struct {
				Body serverapi.CreateSessionRequest
			}) (*struct{ Body serverapi.SessionDetail }, error) {
				sent = &in.Body
				return &struct{ Body serverapi.SessionDetail }{Body: serverapi.SessionDetail{
					Session: serverapi.Session{Id: "20261030-120000-abcd", Workspace: in.Body.Workspace, Model: in.Body.Model},
				}}, nil
			})
			if !tt.currentDaemon {
				// v7.130.0 rejects these fields but speaks the same protocol version.
				schema := api.OpenAPI().Components.Schemas.Map()["CreateSessionRequest"]
				delete(schema.Properties, "backend")
				delete(schema.Properties, "claudeAccount")
				schema.PrecomputeMessages()
			}
			srv := httptest.NewServer(handler)
			t.Cleanup(srv.Close)
			conn := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
			})
			t.Cleanup(conn.http.CloseIdleConnections)
			req := serverapi.CreateSessionRequest{Workspace: t.TempDir(), Backend: tt.backend, Model: tt.model, ClaudeAccount: tt.account}
			detail, err := conn.createSession(t.Context(), req)
			if tt.wantError != "" {
				if err == nil || err.Error() != tt.wantError || sent != nil {
					t.Fatalf("createSession() = %+v, %v, posted request = %+v; want %q without posting", detail, err, sent, tt.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := req
			if !tt.currentDaemon {
				want.Backend = ""
				want.ClaudeAccount = ""
			}
			if sent == nil || sent.Workspace != want.Workspace || sent.Model != want.Model || sent.Backend != want.Backend || sent.ClaudeAccount != want.ClaudeAccount {
				t.Fatalf("posted request = %+v, want %+v", sent, want)
			}
			if detail.Id == "" || detail.Workspace != req.Workspace {
				t.Fatalf("session response = %+v", detail)
			}
		})
	}
}
