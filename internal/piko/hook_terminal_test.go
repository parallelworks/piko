package piko

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/spf13/cobra"
)

// recordTerminals has the user's hooks record the terminal they run with, as a session starts and at each prompt, which recorded lists as "event program pane".
func recordTerminals(t *testing.T) (recorded func() []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("command hooks need bash")
	}
	file := filepath.Join(t.TempDir(), "terminals")
	commands := map[hooks.Event][]string{}
	for _, event := range []hooks.Event{hooks.SessionStart, hooks.UserPromptSubmit} {
		commands[event] = []string{fmt.Sprintf(`echo "%s ${TERM_PROGRAM:-none} ${TMUX_PANE:-none}" >> '%s'`, event, file)}
	}
	saveUserHooks(t, commands)
	return func() []string {
		t.Helper()
		terminals, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("no hook ran: %v", err)
		}
		return strings.Split(strings.TrimSpace(string(terminals)), "\n")
	}
}

// setTerminal has the process run in a pane of a terminal.
func setTerminal(t *testing.T, program, pane string) {
	t.Helper()
	t.Setenv("TERM_PROGRAM", program)
	t.Setenv("TMUX_PANE", pane)
}

// A session's hooks run with the terminal its client runs in, so one can act on the user's own tab, not with the terminal the daemon started from. A client of another machine's daemon names none, since that machine can't reach its terminal.
func TestHooksRunWithTheClientsTerminal(t *testing.T) {
	launch := func(resource string) func(*testing.T, *clientTestRig) *ClientRunner {
		return func(t *testing.T, rig *clientTestRig) *ClientRunner {
			spec := sessionSpec{workspace: rig.ws, resource: resource, create: serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"}}
			runner, _, err := spec.connect(t.Context(), rig.dial, rig.sdk, config.Load(rig.ws))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(runner.Close)
			return runner
		}
	}
	for name, tc := range map[string]struct {
		open func(*testing.T, *clientTestRig) *ClientRunner
		fork bool // whether the client then forks its session with a prompt
		want []string
	}{
		"a launch":                    {open: launch(""), want: []string{"SessionStart ghostty %3", "UserPromptSubmit ghostty %3"}},
		"a launch on another machine": {open: launch("my-cluster"), want: []string{"SessionStart none none", "UserPromptSubmit none none"}},
		"a window whose first prompt starts its session": {open: func(t *testing.T, rig *clientTestRig) *ClientRunner {
			runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"}, rig.ws, false)
			t.Cleanup(runner.Close)
			return runner
		}, want: []string{"SessionStart ghostty %3", "UserPromptSubmit ghostty %3"}},
		// The client that started the session names no terminal.
		"a window on an open session": {open: func(t *testing.T, rig *clientTestRig) *ClientRunner {
			return rig.runner(t, rig.newSession(t))
		}, want: []string{"SessionStart none none", "UserPromptSubmit ghostty %3"}},
		"a window that sends a message after another opened the session": {open: func(t *testing.T, rig *clientTestRig) *ClientRunner {
			id := rig.newSession(t)
			runner := rig.runner(t, id)
			setTerminal(t, "iTerm.app", "%1")
			rig.runner(t, id)
			return runner
		}, want: []string{"SessionStart none none", "UserPromptSubmit ghostty %3"}},
		// The copy's hooks run after those of the session it copies.
		"a fork with a prompt": {open: launch(""), fork: true, want: []string{"SessionStart ghostty %3", "UserPromptSubmit ghostty %3", "SessionStart ghostty %3", "UserPromptSubmit ghostty %3"}},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newClientTestRig(t)
			recorded := recordTerminals(t)
			setTerminal(t, "ghostty", "%3")
			client := tc.open(t, rig)
			// The client has read its terminal. From here the process stands in for a daemon started from another one.
			setTerminal(t, "Apple_Terminal", "%9")

			drainTurn(t, client.RunTurnStreaming(t.Context(), "hello", nil))
			if tc.fork {
				fork, err := client.ForkSession("go on", nil)
				if err != nil {
					t.Fatal(err)
				}
				ls := rig.server.get(fork.Id)
				if ls == nil {
					t.Fatalf("the copy isn't open: %s", fork.Output)
				}
				awaitTurnsSettled(t, ls)
			}
			if got := recorded(); !slices.Equal(got, tc.want) {
				t.Errorf("the hooks ran with the terminals %q, want %q", got, tc.want)
			}
		})
	}
}

// A -p run's hooks get its terminal too, from the daemon it finds on this machine.
func TestHooksRunWithTheTerminalOfAPromptRun(t *testing.T) {
	rig := newClientTestRig(t)
	recorded := recordTerminals(t)
	serveOnDaemonSocket(t, rig.server.handler())
	setTerminal(t, "ghostty", "%3")

	prompt, format, model, workspace := flagPrompt, flagOutputFormat, flagModel, flagWorkspace
	t.Cleanup(func() { flagPrompt, flagOutputFormat, flagModel, flagWorkspace = prompt, format, model, workspace })
	flagPrompt, flagOutputFormat, flagWorkspace = "hello", "json", rig.ws
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	var err error
	captureStdout(t, func() { err = run(cmd, []string{"o:p/m"}) })
	if err != nil {
		t.Fatal(err)
	}
	if got, want := recorded(), []string{"SessionStart ghostty %3", "UserPromptSubmit ghostty %3"}; !slices.Equal(got, want) {
		t.Errorf("the hooks ran with the terminals %q, want %q", got, want)
	}
}

// A client that opens a session while another client's open is still loading it brings its own terminal, as one that opens it later does. A client on another machine doesn't.
func TestHooksRunWithTheTerminalOfAClientThatWaitedForTheSession(t *testing.T) {
	for name, tc := range map[string]struct {
		remote bool
		want   string
	}{
		"on this machine":    {false, "UserPromptSubmit ghostty %3"},
		"on another machine": {true, "UserPromptSubmit iTerm.app %1"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rig := newGoalRigWithHandler(t, sseHandler(func(string) (int, string) { return http.StatusOK, sseText("ok") }))
				recorded := recordTerminals(t)
				id := NewSessionId()
				if err := SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: rig.ws, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
					t.Fatal(err)
				}
				if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, ""); err != nil {
					t.Fatal(err)
				}
				setTerminal(t, "Apple_Terminal", "%9")
				load := make(chan struct{})
				finishLoad := sync.OnceFunc(func() { close(load) })
				t.Cleanup(finishLoad)
				rig.server.newClient = func() (*parallelworks.Client, error) {
					<-load
					return rig.sdk, nil
				}
				opened := make(chan error, 2)
				open := func(program, pane string, remote bool) {
					go func() {
						_, err := rig.server.adopt(id, serverapi.CreateSessionRequest{TerminalEnv: map[string]string{"TERM_PROGRAM": program, "TMUX_PANE": pane}}, remote)
						opened <- err
					}()
					synctest.Wait()
				}
				// The first holds the load, and the second waits for it.
				open("iTerm.app", "%1", false)
				open("ghostty", "%3", tc.remote)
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
				if got := recorded(); got[len(got)-1] != tc.want {
					t.Errorf("the hooks ran with the terminals %q, want the last to be %q", got, tc.want)
				}
			})
		})
	}
}
