package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Before a session exists, its composer lists what the first prompt can run,
// loaded as the session will load it.
func TestWorkspacePaletteListsWhatAFirstPromptCanRun(t *testing.T) {
	_, srv := newTestServer(t)
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	ws := t.TempDir()
	writeSkill(t, filepath.Join(home, ".agents", "skills"), "impeccable", "---\ndescription: Polish an interface\n---\nPolish it.")
	writeSkill(t, filepath.Join(ws, ".agents", "skills"), "release", "---\ndescription: Cut a release\n---\nRelease it.")
	writeUserCommand(t, "deploy", "Deploy the app.")
	palette := func(ws string, header http.Header) (int, serverapi.Palette) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/palette?"+url.Values{"workspace": {ws}, "model": {"o:p/m"}}.Encode(), nil)
		require.NoError(t, err)
		req.Header = header
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		var out serverapi.Palette
		if resp.StatusCode == http.StatusOK {
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
		}
		return resp.StatusCode, out
	}
	names := func(p serverapi.Palette) []string {
		var out []string
		for _, c := range p.Commands {
			out = append(out, c.Name)
		}
		return out
	}

	status, untrusted := palette(ws, http.Header{})
	require.Equal(t, http.StatusOK, status)
	assert.Subset(t, names(untrusted), []string{"impeccable", "deploy", "loop"})
	assert.NotContains(t, names(untrusted), "release", "an unapproved workspace's skills load in no session")
	for _, interactive := range []string{"status", "clear", "claude-code"} {
		assert.NotContains(t, names(untrusted), interactive, "a first prompt refuses /%s", interactive)
	}
	assert.Subset(t, untrusted.Prompts, names(untrusted))

	require.NoError(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	_, trusted := palette(ws, http.Header{})
	assert.Contains(t, names(trusted), "release")

	remote := http.Header{"X-Pw-User": {"alice"}}
	status, _ = palette(ws, remote)
	assert.Equal(t, http.StatusForbidden, status, "a machine that refuses remote starts lists nothing to start with")
	require.NoError(t, settings.SaveCodeRemoteStart(true))
	status, _ = palette(ws, remote)
	assert.Equal(t, http.StatusOK, status)

	status, _ = palette("relative/dir", http.Header{})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	status, _ = palette(filepath.Join(ws, "missing"), http.Header{})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
}

// A message to a saved session loads it first, which its SessionStart hooks can hold up; the composer lists commands meanwhile.
func TestPaletteAnswersWhileAMessageLoadsTheSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hook that holds the load needs bash")
	}
	s, srv := newTestServer(t)
	ws, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	marks := t.TempDir()
	loading, release := filepath.Join(marks, "loading"), filepath.Join(marks, "release")
	hold := fmt.Sprintf("touch %s; while [ ! -e %s ]; do sleep 0.01; done", loading, release)
	hooksJSON := fmt.Sprintf(`{"hooks":{"SessionStart":[{"hooks":[{"command":%q}]}]}}`, hold)
	require.NoError(t, os.MkdirAll(filepath.Join(ws, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws, ".agents", "settings.json"), []byte(hooksJSON), 0o644))
	require.NoError(t, hooks.SaveTrustedFingerprint(ws, hooks.ProjectFingerprint(config.Now(ws).HookLayers())))
	writeSkill(t, filepath.Join(ws, ".agents", "skills"), "release", "---\ndescription: Cut a release\n---\nRelease it.")
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	id := NewSessionId()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: ws, RemoteControl: true, CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, ""))

	palette := func() (int, serverapi.Palette) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/sessions/"+id+"/palette", nil)
		require.NoError(t, err)
		req.Header.Set(serverapi.UserHeader, "alice")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		var out serverapi.Palette
		if resp.StatusCode == http.StatusOK {
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
		}
		return resp.StatusCode, out
	}
	status, _ := palette()
	require.Equal(t, http.StatusNotFound, status, "a session nothing is loading is still attached first")

	loaded := make(chan error, 1)
	go func() {
		_, err := s.adopt(id, serverapi.CreateSessionRequest{}, true)
		loaded <- err
	}()
	unhold := sync.OnceFunc(func() { _ = os.WriteFile(release, nil, 0o644) })
	defer unhold()
	require.Eventually(t, func() bool { _, err := os.Stat(loading); return err == nil }, 10*time.Second, 5*time.Millisecond)

	status, during := palette()
	require.Equal(t, http.StatusOK, status)
	require.Nil(t, s.get(id), "the session was still loading")

	unhold()
	require.NoError(t, <-loaded)
	status, after := palette()
	require.Equal(t, http.StatusOK, status)
	after.ToolHeaders = nil // Only a terminal renders these.
	assert.Equal(t, after, during)
	assert.Contains(t, during.Prompts, "release")
	assert.True(t, slices.ContainsFunc(during.Commands, func(c serverapi.SlashCommand) bool { return c.Name == "model" }))
}

func newSettingsTestSession(t *testing.T) *liveSession {
	t.Helper()
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	return ls
}

func startTestTurn(ls *liveSession) {
	ls.mu.Lock()
	ls.turnActive = true
	ls.mu.Unlock()
}

type turnSettings struct{ model, effort, allocation string }

func turnSettingsOf(ls *liveSession) turnSettings {
	return turnSettings{ls.agent.Model(), ls.agent.Effort(), ls.agent.Allocation()}
}

func TestTurnSettingsWaitForTheRunningTurnToEnd(t *testing.T) {
	ls := newSettingsTestSession(t)
	before := turnSettingsOf(ls)
	startTestTurn(ls)

	for _, p := range []serverapi.SessionSettingsPatch{
		{Model: new("o:p/first"), Effort: new("low")},
		{Model: new("o:p/second"), Allocation: new("research")},
		{Effort: new("HIGH")},
	} {
		if err := ls.applySettings(t.Context(), p, false); err != nil {
			t.Fatal(err)
		}
	}
	if got := turnSettingsOf(ls); got != before {
		t.Fatalf("mid-turn settings reached the running turn: %+v, want %+v", got, before)
	}

	ls.finishTurn()
	want := turnSettings{model: "o:p/second", effort: "high", allocation: "research"}
	if got := turnSettingsOf(ls); got != want {
		t.Fatalf("after the turn = %+v, want the last of each %+v", got, want)
	}
}

// A client steps effort on from the state, so a mid-turn change shows there before the turn ends.
func TestStateReportsTheHeldEffort(t *testing.T) {
	ls := newSettingsTestSession(t)
	ls.agent.SetEffort("low")
	startTestTurn(ls)
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Effort: new("high")}, false); err != nil {
		t.Fatal(err)
	}
	if got := ls.agent.Effort(); got != "low" {
		t.Fatalf("running turn's effort = %q, want low until the turn ends", got)
	}
	if got := ls.maybeEmitState().Effort; got != "high" {
		t.Fatalf("state effort mid-turn = %q, want the held high", got)
	}

	ls.finishTurn()
	if got := ls.maybeEmitState().Effort; got != "high" {
		t.Fatalf("state effort after the turn = %q, want high", got)
	}
}

// A client draws how full the context is from the state, against the size compaction runs at.
func TestStateReportsTheContextAndWhenItCompacts(t *testing.T) {
	modelWindow := func(a *Agent) {
		setContextWindow(a, 200_000)
		a.usage.SetContextLimit(200_000, false)
		a.usage.SetLiveContext(90_000, false)
	}
	cases := []struct {
		name  string
		setup func(*Agent)
		want  serverapi.ContextUsage
	}{
		{
			name:  "the window is not known yet",
			setup: func(a *Agent) { a.usage.SetLiveContextEstimate(30_000) },
			want:  serverapi.ContextUsage{Tokens: 30_000, TokensEstimated: true, Limit: 128_000, LimitEstimated: true, CompactAt: 102_400},
		},
		{
			name:  "the model's window",
			setup: modelWindow,
			want:  serverapi.ContextUsage{Tokens: 90_000, Limit: 200_000, CompactAt: 160_000},
		},
		{
			name: "a cap below the model's window",
			setup: func(a *Agent) {
				modelWindow(a)
				a.SetAutoCompactWindow(100_000)
			},
			want: serverapi.ContextUsage{Tokens: 90_000, Limit: 100_000, CompactAt: 80_000},
		},
		{
			name: "a compaction size below the window",
			setup: func(a *Agent) {
				modelWindow(a)
				a.compactAt = 50_000
			},
			want: serverapi.ContextUsage{Tokens: 90_000, Limit: 200_000, CompactAt: 50_000},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ls := newSettingsTestSession(t)
			c.setup(ls.agent)
			assert.Equal(t, c.want, ls.maybeEmitState().Context)
		})
	}
}

// A page opened on an idle session gets no state event, so it draws the context from the detail.
func TestSessionDetailCarriesTheContext(t *testing.T) {
	ls := newSettingsTestSession(t)
	s, id := ls.server, ls.id
	setContextWindow(ls.agent, 200_000)
	ls.agent.usage.SetContextLimit(200_000, false)
	ls.agent.usage.SetLiveContext(174_000, false)
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, ""))
	want := serverapi.ContextUsage{Tokens: 174_000, Limit: 200_000, CompactAt: 160_000}

	detail, err := s.sessionDetail(id)
	require.NoError(t, err)
	assert.Equal(t, want, detail.Context, "loaded")

	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	require.Nil(t, s.get(id), "the session should have been unloaded")
	detail, err = s.sessionDetail(id)
	require.NoError(t, err)
	assert.Equal(t, want, detail.Context, "unloaded")

	next := newAppServer(t.Context(), s.client, "next")
	detail, err = next.sessionDetail(id)
	require.NoError(t, err)
	assert.Equal(t, want, detail.Context, "unloaded before the daemon was replaced")

	// A binary that predates the field keeps it as it was while its own turns move the session on.
	header, err := lastSessionHeader(id)
	require.NoError(t, err)
	header.UpdatedAt = time.Now()
	require.NoError(t, SaveSession(header))
	detail, err = next.sessionDetail(id)
	require.NoError(t, err)
	assert.Zero(t, detail.Context, "run by an older binary since it was unloaded")

	require.NoError(t, SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: detail.Workspace, CreatedAt: detail.CreatedAt, UpdatedAt: time.Now()}))
	detail, err = s.sessionDetail(id)
	require.NoError(t, err)
	assert.Zero(t, detail.Context, "run by another process since it was unloaded")
}

// A daemon that dies, as in a reboot, unloads nothing, so its successor has only what the last turn saved.
func TestSessionDetailCarriesTheContextAfterTheDaemonDies(t *testing.T) {
	ls := newSettingsTestSession(t)
	setContextWindow(ls.agent, 200_000)
	ls.agent.usage.SetContextLimit(200_000, false)
	ls.agent.usage.SetLiveContext(90_000, false)
	require.NoError(t, AppendMessageAs(ls.id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, ""))
	require.NoError(t, ls.agent.saveHeader())

	next := newAppServer(t.Context(), ls.server.client, "next")
	detail, err := next.sessionDetail(ls.id)
	require.NoError(t, err)
	assert.Equal(t, serverapi.ContextUsage{Tokens: 90_000, Limit: 200_000, CompactAt: 160_000}, detail.Context)
}

func TestHeldTurnSettingsApplyBeforeTheNextTurnRuns(t *testing.T) {
	ls := newSettingsTestSession(t)
	startTestTurn(ls)
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("o:p/next")}, false); err != nil {
		t.Fatal(err)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if ch := ls.beginTurnStream(cancelled, "hi", nil, nil); ch != nil {
		t.Fatal("a cancelled turn must not start")
	}
	if got := ls.agent.Model(); got != "o:p/next" {
		t.Fatalf("model = %q, want the held one applied at the turn's start", got)
	}
	_, replay, unwatch := ls.watch(0, false)
	unwatch()
	if !slices.ContainsFunc(replay, func(ev serverapi.StreamEvent) bool {
		return ev.Type == serverapi.EventState && ev.State.Model == "o:p/next"
	}) {
		t.Error("clients were not told the turn runs on the held model")
	}
}

// A slash turn cancelled while it expanded leaves nothing for the next prompt to be labelled or credited with.
func TestCancelledTurnDropsItsSlashInvocation(t *testing.T) {
	ls := newSettingsTestSession(t)
	ls.agent.notePendingCommand("deploy", "prod")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if ch := ls.beginTurnStream(cancelled, "Deploy prod with care.", nil, nil); ch != nil {
		t.Fatal("a cancelled turn must not start")
	}
	if pc, pending := ls.agent.takePendingCommand(); pending {
		t.Fatalf("the cancelled turn's /%s is still pending for the next prompt", pc.name)
	}
}

func TestSettingsApplyAtOnceOutsideATurn(t *testing.T) {
	ls := newSettingsTestSession(t)
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("o:p/idle"), Effort: new("low")}, false); err != nil {
		t.Fatal(err)
	}
	if got := turnSettingsOf(ls); got.model != "o:p/idle" || got.effort != "low" {
		t.Fatalf("idle settings = %+v, want them applied at once", got)
	}
}

// Each pick is said once in the picker's words, with when a mid-turn one applies; its save and a re-pick say nothing more.
func TestSettingsPicksAreAnnouncedInThePickersWords(t *testing.T) {
	ls := newSettingsTestSession(t)
	apply := func(patches ...serverapi.SessionSettingsPatch) {
		t.Helper()
		for _, p := range patches {
			if err := ls.applySettings(t.Context(), p, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	model, saveModel := serverapi.SessionSettingsPatch{Model: new("o:p/next")}, serverapi.SessionSettingsPatch{Model: new("o:p/next"), PersistModel: true}

	apply(model, saveModel, model, saveModel)
	startTestTurn(ls)
	apply(serverapi.SessionSettingsPatch{Model: new("o:p/third")}, serverapi.SessionSettingsPatch{Model: new("o:p/third"), PersistModel: true})
	apply(serverapi.SessionSettingsPatch{Effort: new("max"), PersistEffort: true}, serverapi.SessionSettingsPatch{Effort: new("minimal")})
	ls.emit(serverapi.StreamEvent{Type: serverapi.EventUsageLimitWait, Content: "waiting"})
	apply(serverapi.SessionSettingsPatch{Allocation: new("research")}, serverapi.SessionSettingsPatch{Allocation: new("research"), PersistAllocation: true})
	apply(serverapi.SessionSettingsPatch{SubagentModel: new("o:p/child")})
	want := []string{
		"Model: o:p/next",
		"Model: o:p/third (applies to the next turn)",
		"Effort: max (applies to the next turn)",
		// An earlier name for a level is said as the level it is.
		"Effort: low (applies to the next turn)",
		"Allocation: research (applies now)",
		"Subagent model: o:p/child",
	}
	if got := announced(ls.agent); !slices.Equal(got, want) {
		t.Errorf("announced %q, want %q", got, want)
	}
}

// A pick of what the next turn already runs on, such as the web's slider sending its own level, says nothing; one taking back a held change is said, waiting for nothing.
func TestSettingPickedAgainUnchangedSaysNothing(t *testing.T) {
	ls := newSettingsTestSession(t)
	apply := func(patches ...serverapi.SessionSettingsPatch) {
		t.Helper()
		for _, p := range patches {
			if err := ls.applySettings(t.Context(), p, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	apply(serverapi.SessionSettingsPatch{Model: new("org:p/m"), Allocation: new("research")}, serverapi.SessionSettingsPatch{SubagentModel: new("o:p/child")})
	running := turnSettingsOf(ls)
	require.Equal(t, turnSettings{model: "org:p/m", effort: "high", allocation: "research"}, running)
	again := []serverapi.SessionSettingsPatch{
		{Effort: new("high")},
		{Model: new("org:p/m")},
		{Model: new("org:p/m"), PersistModel: true},
		{Allocation: new("research")},
		{SubagentModel: new("o:p/child")},
	}
	apply(again...)
	startTestTurn(ls)
	apply(again...)
	apply(
		serverapi.SessionSettingsPatch{Effort: new("max")},
		serverapi.SessionSettingsPatch{Effort: new("max")},
		serverapi.SessionSettingsPatch{Effort: new("high")},
		serverapi.SessionSettingsPatch{Model: new("org:p/other")},
		serverapi.SessionSettingsPatch{Model: new("org:p/m")},
	)
	want := []string{
		"Model: org:p/m",
		"Allocation: research",
		"Subagent model: o:p/child",
		"Effort: max (applies to the next turn)",
		"Effort: high",
		"Model: org:p/other (applies to the next turn)",
		"Model: org:p/m",
	}
	if got := announced(ls.agent); !slices.Equal(got, want) {
		t.Errorf("announced %q, want %q", got, want)
	}
	ls.finishTurn()
	if got := turnSettingsOf(ls); got != running {
		t.Fatalf("after the turn = %+v, want %+v with the held changes taken back", got, running)
	}
}

// A typed /effort, /allocation or /model of what the session runs on says so without a line, and /effort still saves the level for new sessions.
func TestSlashSettingAlreadyInUseSaysSoWithoutALine(t *testing.T) {
	ls := newSettingsTestSession(t)
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("org:p/m"), Allocation: new("research")}, false); err != nil {
		t.Fatal(err)
	}
	require.NoError(t, settings.SaveCodeEffort("max"))
	before := announced(ls.agent)
	run := func() {
		t.Helper()
		for _, c := range []struct{ name, args, reply string }{
			{"effort", "high", "Already using effort: high"},
			{"allocation", "research", "Already using allocation: research"},
			{"model", "org:p/m", "Already using model: org:p/m"},
		} {
			got, err := ls.agent.HandleSlashCommand(t.Context(), c.name, c.args)
			require.NoError(t, err)
			require.Equal(t, c.reply, got)
		}
	}
	run()
	require.Equal(t, "high", settings.LoadCode().Effort)
	startTestTurn(ls)
	run()
	if got := announced(ls.agent); !slices.Equal(got, before) {
		t.Errorf("announced %q, want nothing past %q", got, before)
	}
}

// A setting the web sends unchanged beside the one picked, and a save after another window's patch, say nothing.
func TestSettingsSayOnlyWhatChanges(t *testing.T) {
	ls := newSettingsTestSession(t)
	for _, p := range []serverapi.SessionSettingsPatch{
		{Model: new("o:p/m"), Allocation: new("research")},
		{Model: new("o:p/next"), Allocation: new("research")},
		{Effort: new("max")},
		{PermissionMode: new("plan")},
		{Effort: new("max"), PersistEffort: true},
		{SubagentModel: new("o:p/child")},
		{SubagentModel: new("o:p/child"), Effort: new("max")},
	} {
		if err := ls.applySettings(t.Context(), p, false); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"Allocation: research", "Model: o:p/next", "Effort: max", "Subagent model: o:p/child"}
	if got := announced(ls.agent); !slices.Equal(got, want) {
		t.Errorf("announced %q, want %q", got, want)
	}
}

// A level the model lacks is said with the level the model runs it as, for the model the same patch picks.
func TestEffortPickSaysWhatTheModelRunsItAs(t *testing.T) {
	ls := newSettingsTestSession(t)
	ls.agent.SetModelCatalog([]parallelworks.ModelEntry{
		{ID: "o:p/m", ReasoningEfforts: []string{"low", "medium", "high"}},
		{ID: "o:p/wide", ReasoningEfforts: []string{"low", "medium", "high", "xhigh", "max"}},
		{ID: "o:p/fixed", ReasoningEfforts: []string{"none"}},
	})
	for _, p := range []serverapi.SessionSettingsPatch{
		{Effort: new("xhigh")},
		{Effort: new("medium")},
		{Model: new("o:p/wide"), Effort: new("max")},
		{Model: new("o:p/fixed"), Effort: new("low")},
	} {
		if err := ls.applySettings(t.Context(), p, false); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"Effort: xhigh, which this model runs as high",
		"Effort: medium",
		"Model: o:p/wide",
		"Effort: max",
		"Model: o:p/fixed",
		"Effort: low, though this model has no effort levels",
	}
	if got := announced(ls.agent); !slices.Equal(got, want) {
		t.Errorf("announced %q, want %q", got, want)
	}
}

// An announce patch says what the session runs on and applies nothing, so a launch's picks are said without being made again.
func TestAnnouncePatchSaysOnlyWhatTheSessionRunsOn(t *testing.T) {
	ls := newSettingsTestSession(t)
	before := turnSettingsOf(ls)
	running := ls.agent.Model()
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: &running, Allocation: new("research"), Announce: true}, false); err != nil {
		t.Fatal(err)
	}
	if got, want := announced(ls.agent), []string{"Model: " + running}; !slices.Equal(got, want) {
		t.Errorf("announced %q, want %q", got, want)
	}
	if got := turnSettingsOf(ls); got != before {
		t.Errorf("the announce changed the session: %+v, want %+v", got, before)
	}
}

func TestRejectedSettingsPatchLeavesTheSessionUnchanged(t *testing.T) {
	ls := newSettingsTestSession(t)
	mode, remote := ls.agent.engine.Mode(), ls.agent.RemoteControl()
	for _, p := range []serverapi.SessionSettingsPatch{
		{PermissionMode: new("read-only"), Effort: new("extreme")},
		{PermissionMode: new("read-only"), RemoteControl: new(!remote), Model: new("unqualified")},
	} {
		if err := ls.applySettings(t.Context(), p, false); err == nil {
			t.Fatalf("patch %+v was accepted", p)
		}
		if got := ls.agent.engine.Mode(); got != mode {
			t.Fatalf("a rejected patch moved the session to %s", got)
		}
		if ls.agent.RemoteControl() != remote {
			t.Fatal("a rejected patch changed remote control")
		}
	}
}

func TestSettingsATurnDoesNotReadApplyMidTurn(t *testing.T) {
	ls := newSettingsTestSession(t)
	startTestTurn(ls)
	p := serverapi.SessionSettingsPatch{PermissionMode: new("plan"), SubagentModel: new("o:p/child"), Model: new("o:p/held")}
	if err := ls.applySettings(t.Context(), p, false); err != nil {
		t.Fatal(err)
	}
	if got := ls.agent.PermissionModeString(); got != "plan" {
		t.Fatalf("permission mode = %q, want plan at once", got)
	}
	if got := ls.agent.SubagentModel(); got != "o:p/child" {
		t.Fatalf("subagent model = %q, want it at once", got)
	}
	if got := ls.agent.Model(); got != "o:p/m" {
		t.Fatalf("model = %q, want it held for the turn", got)
	}
}

func TestHeldOrgModelCountsTheHeldAllocation(t *testing.T) {
	ls := newSettingsTestSession(t)
	startTestTurn(ls)
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Allocation: new("research")}, false); err != nil {
		t.Fatal(err)
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("org:p/m")}, false); err != nil {
		t.Fatalf("an org model after a held allocation: %v", err)
	}
	ls.finishTurn()
	if got := turnSettingsOf(ls); got.model != "org:p/m" || got.allocation != "research" {
		t.Fatalf("after the turn = %+v, want the org model on the held allocation", got)
	}
}

var heldSettingNotices = []string{
	"Model changed to: org:p/next (applies to the next turn)",
	"Effort set to low (applies to the next turn)",
	"Allocation changed to: research (applies to the next turn)",
}

// /model, /effort and /allocation run mid-turn, so they ride the same hold as
// the pickers instead of switching models under the request in flight.
func TestSlashCommandSettingsWaitForTheRunningTurnToEnd(t *testing.T) {
	ls := newSettingsTestSession(t)
	before := turnSettingsOf(ls)
	startTestTurn(ls)

	for _, c := range []struct{ name, args string }{
		{"model", "org:p/next"},
		{"effort", "low"},
		{"allocation", "research"},
	} {
		if _, err := ls.agent.HandleSlashCommand(t.Context(), c.name, c.args); err != nil {
			t.Fatal(err)
		}
	}
	if got := announced(ls.agent); !slices.Equal(got, heldSettingNotices) {
		t.Errorf("announced %q, want each change to say it waits for the turn", got)
	}
	if got := turnSettingsOf(ls); got != before {
		t.Fatalf("mid-turn commands reached the running turn: %+v, want %+v", got, before)
	}

	ls.finishTurn()
	want := turnSettings{model: "org:p/next", effort: "low", allocation: "research"}
	if got := turnSettingsOf(ls); got != want {
		t.Fatalf("after the turn = %+v, want %+v", got, want)
	}
}

// Switching back mid-turn has to undo the model held for the turn's end, not
// report the running one as already in use.
func TestSlashModelBackToTheRunningModelReplacesTheHeldOne(t *testing.T) {
	ls := newSettingsTestSession(t)
	running := ls.agent.Model()
	startTestTurn(ls)

	for _, model := range []string{"o:p/next", running} {
		if _, err := ls.agent.HandleSlashCommand(t.Context(), "model", model); err != nil {
			t.Fatal(err)
		}
	}

	ls.finishTurn()
	if got := ls.agent.Model(); got != running {
		t.Fatalf("model after the turn = %q, want %q switched back to", got, running)
	}
}

// A mid-turn /effort is checked against the model it will run on, the one held
// for the turn's end.
func TestSlashEffortChecksTheHeldModel(t *testing.T) {
	ls := newSettingsTestSession(t)
	ls.agent.SetModelCatalog([]parallelworks.ModelEntry{
		{ID: ls.agent.Model(), ReasoningEfforts: []string{"low", "high"}},
		{ID: "o:p/next", ReasoningEfforts: []string{"low", "high", "max"}},
	})
	startTestTurn(ls)

	if _, err := ls.agent.HandleSlashCommand(t.Context(), "model", "o:p/next"); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.agent.HandleSlashCommand(t.Context(), "effort", "max"); err != nil {
		t.Fatal(err)
	}
	if got := announced(ls.agent); !slices.Contains(got, "Effort set to max (applies to the next turn)") {
		t.Fatalf("announced %q, want /effort max accepted for the held model", got)
	}

	ls.finishTurn()
	if got := ls.agent.Effort(); got != "max" {
		t.Fatalf("effort after the turn = %q, want max", got)
	}
}

// A subagent's task, a compaction and a `!` command hold the agent's turn slot
// without a daemon turn, so the agent holds a change until that slot frees.
func TestSlashCommandSettingsWaitForTheAgentsOwnTurn(t *testing.T) {
	ls := newSettingsTestSession(t)
	before := turnSettingsOf(ls)
	prev, release := ls.agent.beginTurn()
	if prev != nil {
		<-prev
	}

	for _, c := range []struct{ name, args string }{
		{"model", "org:p/next"},
		{"effort", "low"},
		{"allocation", "research"},
	} {
		if _, err := ls.agent.HandleSlashCommand(t.Context(), c.name, c.args); err != nil {
			t.Fatal(err)
		}
	}
	if got := announced(ls.agent); !slices.Equal(got, heldSettingNotices) {
		t.Errorf("announced %q, want each change to say it waits for the turn", got)
	}
	if got := turnSettingsOf(ls); got != before {
		t.Fatalf("changes reached the running turn: %+v, want %+v", got, before)
	}

	release()
	want := turnSettings{model: "org:p/next", effort: "low", allocation: "research"}
	if got := turnSettingsOf(ls); got != want {
		t.Fatalf("after the slot freed = %+v, want %+v", got, want)
	}
	if got := ls.agent.heldTurnSettings(); got.Model != nil || got.Effort != nil || got.Allocation != nil {
		t.Errorf("held after release = %+v, want nothing", got)
	}
}

// A window that sends /compact while the session is busy waits for the
// machine's answer; the feed tells it once the compaction has the session, and
// says nothing of one the machine refused.
func TestCompactTellsTheAskingWindowWhenItStarts(t *testing.T) {
	ls := newSettingsTestSession(t)
	started := func() []serverapi.StreamEvent {
		t.Helper()
		_, replay, unwatch := ls.watch(0, false)
		unwatch()
		var out []serverapi.StreamEvent
		for _, ev := range replay {
			if ev.Type == serverapi.EventCommandStarted {
				out = append(out, ev)
			}
		}
		return out
	}

	startTestTurn(ls)
	ls.mu.Lock()
	ls.queued = append(ls.queued, turnPrompt{text: "next", turnId: newTurnId()})
	ls.mu.Unlock()
	_, _, err := ls.compact(t.Context(), "", "refused")
	require.ErrorIs(t, err, ErrTurnBusy)
	assert.Empty(t, started(), "a refused /compact must not say it started")

	ls.mu.Lock()
	ls.turnActive, ls.queued = false, nil
	ls.mu.Unlock()
	_, _, err = ls.compact(t.Context(), "", "web-1")
	require.NoError(t, err)
	got := started()
	require.Len(t, got, 1)
	assert.Equal(t, "compact", got[0].Name)
	assert.Equal(t, "web-1", got[0].Client)
}

// A summary that never comes ends at the cap, and the history stays as it was.
func TestACompactionStopsAtItsCap(t *testing.T) {
	release := make(chan struct{})
	ls, _ := newRecapSession(t, func(string) (int, string) {
		<-release
		return http.StatusServiceUnavailable, ""
	})
	t.Cleanup(func() { close(release) })
	prev := compactTimeout
	compactTimeout = time.Millisecond
	t.Cleanup(func() { compactTimeout = prev })
	before := ls.agent.snapshotMessages()

	_, compacted, err := ls.compact(t.Context(), "", "web-1")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.False(t, compacted)
	assert.Equal(t, before, ls.agent.snapshotMessages())
}
