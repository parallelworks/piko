package piko

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestSessionTerminalEnvIsTakenOnlyFromLocalOrigins(t *testing.T) {
	s, _ := newTestServer(t)
	ws := t.TempDir()
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{
		Workspace: ws, Model: "o:p/m",
		TerminalEnv: map[string]string{"TERM_PROGRAM": "iTerm.app"},
	}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	hookTerm := func() string {
		for _, kv := range ls.agent.terminalEnv.Apply(nil) {
			if v, ok := strings.CutPrefix(kv, "TERM_PROGRAM="); ok {
				return v
			}
		}
		return ""
	}
	if got := hookTerm(); got != "iTerm.app" {
		t.Fatalf("after a local create, TERM_PROGRAM = %q, want iTerm.app", got)
	}

	if _, err := s.adopt(id, serverapi.CreateSessionRequest{TerminalEnv: map[string]string{"TERM_PROGRAM": "remote"}}, true); err != nil {
		t.Fatal(err)
	}
	if got := hookTerm(); got != "iTerm.app" {
		t.Fatalf("a remote origin changed TERM_PROGRAM to %q", got)
	}

	if _, err := s.adopt(id, serverapi.CreateSessionRequest{TerminalEnv: map[string]string{"TERM_PROGRAM": "ghostty"}}, false); err != nil {
		t.Fatal(err)
	}
	if got := hookTerm(); got != "ghostty" {
		t.Fatalf("after a local attach, TERM_PROGRAM = %q, want ghostty", got)
	}
}

func TestRemoteCreateIgnoresTerminalEnv(t *testing.T) {
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{
		Workspace: t.TempDir(), Model: "o:p/m",
		TerminalEnv: map[string]string{"TERM_PROGRAM": "remote"},
	}, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := ls.agent.terminalEnv.Apply(nil); len(got) != 0 {
		t.Fatalf("remote create recorded %v", got)
	}
}

// A daemon from before terminalEnv refuses unknown body fields, and an updated
// pw keeps talking to it while it hosts live sessions.
func TestTerminalReportIsSentOnlyToDaemonsThatTakeIt(t *testing.T) {
	for _, accepts := range []bool{false, true} {
		var sent map[string]json.RawMessage
		mux := http.NewServeMux()
		mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(serverapi.Status{ProtocolVersion: serverapi.ProtocolVersion, TerminalEnv: accepts})
		})
		mux.HandleFunc("POST /v1/sessions/{id}/messages", func(w http.ResponseWriter, r *http.Request) {
			data, _ := io.ReadAll(r.Body)
			sent = nil
			_ = json.Unmarshal(data, &sent)
			_ = json.NewEncoder(w).Encode(serverapi.MessageResponse{TurnId: "t"})
		})
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		conn := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		})
		conn.terminalEnv = map[string]string{"TERM_PROGRAM": "ghostty"}
		for range 2 {
			if _, err := conn.sendMessage(t.Context(), NewSessionId(), serverapi.MessageRequest{Text: "hi"}); err != nil {
				t.Fatal(err)
			}
			if _, got := sent["terminalEnv"]; got != accepts {
				t.Fatalf("daemon accepting terminalEnv = %v, but the request carried it = %v", accepts, got)
			}
		}
	}
}

func TestEmptyTerminalReportClearsTheRecordedOne(t *testing.T) {
	s, srv := newTestServer(t)
	conn := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	})
	ws := t.TempDir()
	conn.terminalEnv = map[string]string{"TMUX_PANE": "%7"}
	detail, err := conn.createSession(t.Context(), serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m"})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.get(detail.Id).agent.terminalEnv.Get(); got["TMUX_PANE"] != "%7" {
		t.Fatalf("after create, recorded %v", got)
	}

	other := newDaemonConn(conn.dial)
	other.terminalEnv = map[string]string{}
	if _, err := other.attach(t.Context(), detail.Id, ws, false); err != nil {
		t.Fatal(err)
	}
	if got := s.get(detail.Id).agent.terminalEnv.Get(); len(got) != 0 {
		t.Fatalf("a terminal with no terminal variables attached, yet %v is still recorded", got)
	}
}

func TestIdleEvictionKeepsTheSessionsTerminal(t *testing.T) {
	s, _ := newTestServer(t)
	id := NewSessionId()
	if _, err := s.createSession(id, serverapi.CreateSessionRequest{
		Workspace: t.TempDir(), Model: "o:p/m",
		TerminalEnv: map[string]string{"TERM_PROGRAM": "iTerm.app"},
	}, false, false); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, ""); err != nil {
		t.Fatal(err)
	}
	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	if s.get(id) != nil {
		t.Fatal("the session should have been evicted")
	}
	ls, err := s.ensureLive(id, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := ls.agent.terminalEnv.Get()["TERM_PROGRAM"]; got != "iTerm.app" {
		t.Fatalf("re-adopted TERM_PROGRAM = %q, want iTerm.app", got)
	}
}
