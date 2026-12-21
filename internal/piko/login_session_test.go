package piko

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

func stubLoginSessionEnded(t *testing.T, ended bool) {
	t.Helper()
	was := loginSessionEnded
	loginSessionEnded = func() bool { return ended }
	t.Cleanup(func() { loginSessionEnded = was })
}

func TestDaemonHealthReportsAnEndedLoginSession(t *testing.T) {
	stubLoginSessionEnded(t, false)
	path := t.TempDir() + "/exe"
	require.NoError(t, os.WriteFile(path, []byte("one"), 0o755))
	info, err := os.Stat(path)
	require.NoError(t, err)
	s := &appServer{execPath: path, execInfo: info}
	require.Empty(t, s.daemonHealth())

	stubLoginSessionEnded(t, true)
	require.Equal(t, serverapi.HealthLoginSessionEnded, s.daemonHealth())

	require.NoError(t, os.Remove(path))
	require.Equal(t, serverapi.HealthExecutableDeleted, s.daemonHealth(), "a deleted executable is replaced whatever the daemon is doing")
}

func TestClientsReplaceADaemonWhoseLoginSessionEnded(t *testing.T) {
	cases := []struct {
		name         string
		clientEnded  bool
		busy         bool
		replace      bool
		noticeSaying string
	}{
		{name: "idle", replace: true, noticeSaying: "Restarting the piko daemon (pid 42)"},
		{name: "busy", busy: true, noticeSaying: "daemon stop"},
		{name: "client without a login session either", clientEnded: true, noticeSaying: "in a new terminal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubLoginSessionEnded(t, tc.clientEnded)
			replace, notice := daemonReplacementNeeded(&serverapi.Status{Pid: 42, Health: serverapi.HealthLoginSessionEnded, Busy: tc.busy, Sessions: 2})
			require.Equal(t, tc.replace, replace)
			require.Contains(t, notice, tc.noticeSaying)
		})
	}
}

func TestSessionWarnsOnceThatItsLoginSessionEnded(t *testing.T) {
	for _, ended := range []bool{true, false} {
		t.Run(fmt.Sprintf("ended=%t", ended), func(t *testing.T) {
			stubLoginSessionEnded(t, ended)
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"data":[]}`)
					return
				}
				sseHandler(func(string) (int, string) { return http.StatusOK, sseText("done") })(w, r)
			}))
			t.Cleanup(model.Close)
			s, _ := newTestServerFor(t, model.URL)
			ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
			require.NoError(t, err)

			for _, text := range []string{"first", "second"} {
				_, err := ls.submit(turnPrompt{text: text, turnId: newTurnId()})
				require.NoError(t, err)
				testwait.Within(t, 10*time.Second, "the turn to end", func() bool {
					ls.mu.Lock()
					defer ls.mu.Unlock()
					return !ls.turnActive
				})
			}

			var shown []string
			for _, item := range ls.agent.ConversationHistory() {
				if item.Kind == "warning" || item.Kind == "user" {
					shown = append(shown, item.Kind+": "+item.Text)
				}
			}
			want := []string{"user: first", "user: second"}
			if ended {
				want = append([]string{"warning: " + loginSessionEndedWarning()}, want...)
			}
			require.Equal(t, want, shown)
		})
	}
}
