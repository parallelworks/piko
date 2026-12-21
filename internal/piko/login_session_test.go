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

	s.handingOver.Store(true)
	require.Empty(t, s.daemonHealth(), "a client that replaced a daemon handing over would also stop its successor")
	s.handingOver.Store(false)

	require.NoError(t, os.Remove(path))
	require.Equal(t, serverapi.HealthExecutableDeleted, s.daemonHealth(), "a deleted executable is replaced whatever the daemon is doing")
}

func TestClientsLeaveADaemonWhoseLoginSessionEndedForAHandoff(t *testing.T) {
	stubLoginSessionEnded(t, false)
	replace, notice := daemonReplacementNeeded(&serverapi.Status{Pid: 42, Health: serverapi.HealthLoginSessionEnded})
	require.False(t, replace, "stopping it would end the turns it still runs")
	require.Contains(t, notice, "in a new terminal to move its sessions to a new daemon")
}

func TestShellWithoutALoginSessionDoesNotStartTheNewDaemon(t *testing.T) {
	setShortStateDir(t)
	stubLoginSessionEnded(t, true)
	printed := capturePipe(t, &os.Stderr, func() {
		require.NoError(t, moveOffEndedLoginSession(t.Context(), &serverapi.Status{Pid: 42, Health: serverapi.HealthLoginSessionEnded}))
	})
	require.Contains(t, printed, "this shell have both lost their macOS login session")
	require.Contains(t, printed, "in a new terminal")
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
