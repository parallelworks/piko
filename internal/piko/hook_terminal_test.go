package piko

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// workspaceWithATerminalHook is a workspace whose prompt hook records the terminal it runs with, which recorded reads.
func workspaceWithATerminalHook(t *testing.T) (ws string, recorded func() string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("command hooks need bash")
	}
	file := filepath.Join(t.TempDir(), "terminal")
	ws = workspaceWithBashHooks(t, map[string][]string{"UserPromptSubmit": {`printf %s "$TERM_PROGRAM" > '` + file + `'`}})
	return ws, func() string {
		t.Helper()
		terminal, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("the hook didn't run: %v", err)
		}
		return string(terminal)
	}
}

// A session's hooks run with the terminal its client runs in, so one can act on the user's own tab, not with the terminal the daemon started from.
func TestHooksRunWithTheClientsTerminal(t *testing.T) {
	rig := newClientTestRig(t)
	ws, recorded := workspaceWithATerminalHook(t)
	t.Setenv("TERM_PROGRAM", "ghostty")
	client := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m"}, ws, false)
	t.Cleanup(client.Close)
	// The client has read its terminal. From here the process stands in for a daemon started from another one.
	t.Setenv("TERM_PROGRAM", "Apple_Terminal")

	drainTurn(t, client.RunTurnStreaming(t.Context(), "hello", nil))
	if got := recorded(); got != "ghostty" {
		t.Errorf("the hook ran with the terminal %q, want the client's, ghostty", got)
	}
}

// A client that opens a session while another client's open is still loading it brings its own terminal, as one that opens it later does.
func TestHooksRunWithTheTerminalOfAClientThatWaitedForTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := newGoalRigWithHandler(t, sseHandler(func(string) (int, string) { return http.StatusOK, sseText("ok") }))
		ws, recorded := workspaceWithATerminalHook(t)
		id := NewSessionId()
		if err := SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: ws, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, ""); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TERM_PROGRAM", "Apple_Terminal")
		load := make(chan struct{})
		finishLoad := sync.OnceFunc(func() { close(load) })
		t.Cleanup(finishLoad)
		rig.server.newClient = func() (*parallelworks.Client, error) {
			<-load
			return rig.sdk, nil
		}
		opened := make(chan error, 2)
		for _, terminal := range []string{"iTerm.app", "ghostty"} {
			conn := newDaemonConn(rig.dial)
			conn.terminalEnv = map[string]string{"TERM_PROGRAM": terminal}
			go func() {
				_, err := conn.attach(t.Context(), id, ws, false)
				opened <- err
			}()
			// The first holds the load, and the second waits for it.
			synctest.Wait()
		}
		if rig.server.get(id) != nil || !rig.server.isCreating(id) {
			t.Fatal("the session isn't loading, so neither client waits for the other")
		}
		finishLoad()
		for range 2 {
			if err := <-opened; err != nil {
				t.Fatal(err)
			}
		}

		ls := rig.server.get(id)
		if _, err := ls.submit(turnPrompt{text: "hello", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitTurnsSettled(t, ls)
		if got := recorded(); got != "ghostty" {
			t.Errorf("the hook ran with the terminal %q, want that of the client that opened the session last, ghostty", got)
		}
	})
}
