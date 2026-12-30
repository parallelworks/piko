package piko

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

// sessionHookLog has the rig's workspace log its session hooks and prompts, returning a read of the log as "event source-or-reason".
func sessionHookLog(t *testing.T, rig *clientTestRig) func() []string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("hook e2e tests need bash")
	}
	ws, err := filepath.EvalSymlinks(rig.ws)
	require.NoError(t, err)
	rig.ws = ws
	log := filepath.Join(t.TempDir(), "hooks.jsonl")
	group := []any{map[string]any{"hooks": []any{map[string]any{"command": "{ cat; echo; } >> " + log}}}}
	settingsJSON, err := json.Marshal(map[string]any{"hooks": map[string]any{"SessionStart": group, "SessionEnd": group, "UserPromptSubmit": group}})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(ws, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws, ".agents", "settings.json"), settingsJSON, 0o644))
	require.NoError(t, hooks.SaveTrustedFingerprint(ws, hooks.ProjectFingerprint(config.Now(ws).HookLayers())))
	return func() []string {
		data, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return nil
		}
		require.NoError(t, err)
		var fired []string
		for line := range strings.Lines(string(data)) {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var in struct {
				Event  string `json:"hook_event_name"`
				Source string `json:"source"`
				Reason string `json:"reason"`
			}
			require.NoError(t, json.Unmarshal([]byte(line), &in), line)
			fired = append(fired, strings.TrimSpace(in.Event+" "+in.Source+in.Reason))
		}
		return fired
	}
}

func openBlankSession(t *testing.T, rig *clientTestRig, runner *ClientRunner) *liveSession {
	t.Helper()
	blank, err := runner.NewBlankSession(rig.ws)
	require.NoError(t, err)
	resumed, err := runner.ResumeSession(t.Context(), blank.Id, false)
	require.NoError(t, err)
	resumed.StartFeed()
	ls := rig.server.get(blank.Id)
	require.NotNil(t, ls)
	skipModelMetadata(ls.agent)
	return ls
}

func runHeldTurn(t *testing.T, runner *ClientRunner) {
	t.Helper()
	_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "hello", nil))
	require.NotNil(t, done, "the turn never finished")
}

// /archive leaves the window on a blank session: the archived one ends, and the blank one starts only once something runs in it.
func TestArchivingStartsTheBlankSessionAtItsFirstTurn(t *testing.T) {
	rig := newClientTestRig(t)
	noSaveErr(t, settings.SaveCodeModel("o:p/m"))
	fired := sessionHookLog(t, rig)
	old := rig.newSession(t)
	runner := rig.runner(t, old)
	require.Equal(t, []string{"SessionStart startup"}, fired())

	openBlankSession(t, rig, runner)
	require.NoError(t, runner.ArchiveSession(old))
	require.Equal(t, []string{"SessionStart startup", "SessionEnd archive"}, fired())

	runHeldTurn(t, runner)
	runHeldTurn(t, runner)
	require.Equal(t, []string{"SessionStart startup", "SessionEnd archive", "SessionStart startup", "UserPromptSubmit", "UserPromptSubmit"}, fired())
}

func TestABlankSessionNothingRanInFiresNoSessionHooks(t *testing.T) {
	for name, leave := range map[string]func(*testing.T, *clientTestRig, *ClientRunner, *liveSession){
		"deleted": func(t *testing.T, rig *clientTestRig, _ *ClientRunner, ls *liveSession) {
			rig.server.drop(ls.id, reasonDelete)
		},
		"cleared": func(t *testing.T, _ *clientTestRig, runner *ClientRunner, ls *liveSession) {
			_, err := runner.HandleSlashCommand(t.Context(), "clear", "")
			require.NoError(t, err)
			ls.agent.hooks.Shutdown(5 * time.Second)
		},
		"evicted and opened again": func(t *testing.T, rig *clientTestRig, runner *ClientRunner, ls *liveSession) {
			readoptBlankSession(t, rig, runner, ls)
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newClientTestRig(t)
			noSaveErr(t, settings.SaveCodeModel("o:p/m"))
			fired := sessionHookLog(t, rig)
			runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
			t.Cleanup(runner.Close)
			leave(t, rig, runner, openBlankSession(t, rig, runner))
			require.Empty(t, fired())
		})
	}
}

// readoptBlankSession unloads a blank session as an idle sweep does, then hosts it again.
func readoptBlankSession(t *testing.T, rig *clientTestRig, runner *ClientRunner, ls *liveSession) *liveSession {
	t.Helper()
	// The sweep deletes a session nobody touched, and keeps a named one.
	require.NoError(t, runner.RenameSavedSession(ls.id, "later"))
	runner.Close()
	testwait.For(t, "the window to let go of the session", func() bool { return !ls.watched() })
	rig.server.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	require.Nil(t, rig.server.get(ls.id), "the session should have been evicted")
	again, err := rig.server.ensureLive(ls.id, "", false)
	require.NoError(t, err)
	skipModelMetadata(again.agent)
	return again
}

func TestAnEvictedBlankSessionStillStartsAtItsFirstTurn(t *testing.T) {
	rig := newClientTestRig(t)
	noSaveErr(t, settings.SaveCodeModel("o:p/m"))
	fired := sessionHookLog(t, rig)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
	t.Cleanup(runner.Close)
	again := readoptBlankSession(t, rig, runner, openBlankSession(t, rig, runner))

	runHeldTurn(t, rig.runner(t, again.id))
	require.Equal(t, []string{"SessionStart startup", "UserPromptSubmit"}, fired())
}

func TestASuccessorKeepsABlankSessionsStartHooksHeld(t *testing.T) {
	rig := newClientTestRig(t)
	noSaveErr(t, settings.SaveCodeModel("o:p/m"))
	fired := sessionHookLog(t, rig)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
	t.Cleanup(runner.Close)
	ls := openBlankSession(t, rig, runner)
	record := handedOver(ls.unloadRecord())

	successor := newAppServer(t.Context(), rig.sdk, "test")
	srv := startTestServer(t, successor)
	id := NewSessionId()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: rig.ws, CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	forwarded := http.Header{daemonForwardedHeader: {"1"}}
	require.Equal(t, http.StatusNoContent, postHandoff(t, srv.URL+"/v1/sessions/"+url.PathEscape(id)+"/handoff", record, forwarded))
	require.Equal(t, http.StatusNoContent, postHandoff(t, srv.URL+"/v1/sessions/"+url.PathEscape(id)+"/adopt", nil, forwarded))
	require.True(t, successor.get(id).agent.startHooksHeld.Load())
	require.Empty(t, fired())
}

const heldStartConfig = `{"SessionStart":[{"matcher":"startup","hooks":[{"command":"SCRIPT"}]}]}`

// promptsHolding is the user messages of the agent's conversation that hold text.
func promptsHolding(agent *Agent, text string) []string {
	var found []string
	for _, m := range agent.snapshotMessages() {
		if content := chatcontent.Text(m.Content); m.Role == "user" && strings.Contains(content, text) {
			found = append(found, content)
		}
	}
	return found
}

func TestHeldStartHooksInjectContextIntoTheFirstTurn(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			env, input := promptLifecycleEnv(t, backend, `echo "project uses tabs, not spaces"`, heldStartConfig)
			env.agent.startHooksHeld.Store(true)
			_, err := env.agent.RunTurn(t.Context(), "first prompt")
			require.NoError(t, err)
			if backend == "claude" {
				wire, err := os.ReadFile(input)
				require.NoError(t, err)
				require.Contains(t, string(wire), "tabs, not spaces")
			}
			_, err = env.agent.RunTurn(t.Context(), "second prompt")
			require.NoError(t, err)
			held := promptsHolding(env.agent, "tabs, not spaces")
			require.Len(t, held, 1)
			require.Contains(t, held[0], "first prompt")
		})
	}
}

// Esc on the first turn leaves the hook running, and the next turn waits for that run instead of starting another.
func TestInterruptingTheFirstTurnKeepsItsStartHooks(t *testing.T) {
	env, _ := promptLifecycleEnv(t, "native", `cd "$PW_PROJECT_DIR"; echo run >> runs; while [ ! -f release ]; do sleep 0.02; done; echo "project uses tabs, not spaces"`,
		`{"SessionStart":[{"matcher":"startup","hooks":[{"command":"SCRIPT"}]}],"UserPromptSubmit":[{"hooks":[{"command":"cat >> prompts","async":true}]}]}`)
	env.agent.startHooksHeld.Store(true)
	setHookStatusDelay(t, 10*time.Millisecond)
	statuses := make(chan string, 16)
	env.agent.SetUISend(func(m any) bool {
		if status, ok := m.(hookStatusMsg); ok {
			statuses <- status.Text
		}
		return true
	})
	nextStatus := func() string {
		t.Helper()
		select {
		case status := <-statuses:
			return status
		case <-time.After(10 * time.Second):
			t.Fatal("the status line never changed")
			return ""
		}
	}
	runs := func() string {
		data, _ := os.ReadFile(filepath.Join(env.ws, "runs"))
		return string(data)
	}
	interrupted, interrupt := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = env.agent.RunTurn(interrupted, "first prompt")
	}()
	testwait.For(t, "the start hook to run", func() bool { return runs() != "" })
	require.Equal(t, "Running SessionStart hooks", nextStatus())
	interrupt()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the interrupted turn waited for its start hook")
	}
	require.Empty(t, nextStatus(), "the status line still names the hook nothing waits for")
	require.True(t, env.agent.promptDropped)

	require.NoError(t, os.WriteFile(filepath.Join(env.ws, "release"), nil, 0o600))
	_, err := env.agent.RunTurn(t.Context(), "second prompt")
	require.NoError(t, err)
	held := promptsHolding(env.agent, "tabs, not spaces")
	require.Len(t, held, 1)
	require.Contains(t, held[0], "second prompt")
	require.Equal(t, "run\n", runs())
	env.agent.hooks.Shutdown(5 * time.Second)
	prompts, err := os.ReadFile(filepath.Join(env.ws, "prompts"))
	require.NoError(t, err)
	require.Contains(t, string(prompts), "second prompt")
	require.NotContains(t, string(prompts), "first prompt")
}

func TestATurnInterruptedBeforeItsStartHooksLeavesThemHeld(t *testing.T) {
	env, _ := promptLifecycleEnv(t, "native", `touch "$PW_PROJECT_DIR/started"`, heldStartConfig)
	env.agent.startHooksHeld.Store(true)
	interrupted, interrupt := context.WithCancel(t.Context())
	interrupt()
	_, _ = env.agent.RunTurn(interrupted, "first prompt")
	require.True(t, env.agent.startHooksHeld.Load())
	require.NoFileExists(t, filepath.Join(env.ws, "started"))

	_, err := env.agent.RunTurn(t.Context(), "second prompt")
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(env.ws, "started"))
}

// A session with no start hooks configured must not leave its first turn waiting for some.
func TestHeldStartHooksWithNoneConfiguredDoNotDelayTheFirstTurn(t *testing.T) {
	env, _ := promptLifecycleEnv(t, "native", `exit 0`, `{}`)
	env.agent.startHooksHeld.Store(true)
	_, err := env.agent.RunTurn(t.Context(), "first prompt")
	require.NoError(t, err)
	require.False(t, env.agent.startHooksHeld.Load())
}

// An older daemon refuses a field it doesn't know, so it is asked for a plain session.
func TestABlankSessionOnAnOlderDaemonIsAPlainOne(t *testing.T) {
	for name, supported := range map[string]bool{"older": false, "current": true} {
		t.Run(name, func(t *testing.T) {
			var created map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/v1/status" {
					_ = json.NewEncoder(w).Encode(serverapi.Status{ProtocolVersion: serverapi.ProtocolVersion, HoldStartHooks: supported})
					return
				}
				_ = json.NewDecoder(r.Body).Decode(&created)
				_ = json.NewEncoder(w).Encode(serverapi.SessionDetail{Id: "blank"})
			}))
			t.Cleanup(srv.Close)
			dial := func(ctx context.Context) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
			}
			runner := &ClientRunner{ctx: t.Context(), conn: newDaemonConn(dial)}
			blank, err := runner.NewBlankSession("/w")
			require.NoError(t, err)
			require.Equal(t, "blank", blank.Id)
			_, sent := created["holdStartHooks"]
			require.Equal(t, supported, sent)
		})
	}
}
