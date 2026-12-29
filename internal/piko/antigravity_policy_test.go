package piko

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fakeagy"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func requireAntigravityDisabled(t *testing.T, err error) {
	t.Helper()
	found, ok := errors.AsType[*problem.Problem](err)
	require.True(t, ok, "expected a policy refusal, got %v", err)
	require.Equal(t, problems.AntigravityDisabled.Code, found.Code)
}

func TestManagedAntigravityRestrictionBlocksUseAndRefreshesBeforeTheNextTurn(t *testing.T) {
	log := installAgyTestBinary(t, fakeagy.Script{Default: []fakeagy.Step{{Say: "ran"}}})
	rig := newClientTestRig(t)
	native := rig.server.get(rig.newSession(t))
	session := newAntigravitySession(t, rig, "accept-edits")
	rig.antigravityDisabled.Store(true)

	_, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: antigravityTestModel}, false, false)
	requireAntigravityDisabled(t, err)
	requireAntigravityDisabled(t, native.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new(antigravityTestModel)}, false))
	_, err = native.agent.HandleSlashCommand(t.Context(), "model", antigravityTestModel)
	requireAntigravityDisabled(t, err)
	_, err = native.agent.AntigravityModels(t.Context(), true)
	requireAntigravityDisabled(t, err)
	_, err = session.agent.RunTurn(t.Context(), "must not run")
	requireAntigravityDisabled(t, err)
	result := antigravityCompletion(t.Context(), rig.sdk, "", antigravityTestModel, "", nil, nil)
	requireAntigravityDisabled(t, result.Err)
	recorder := httptest.NewRecorder()
	rig.server.handler().ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/antigravity/models", nil))
	require.Equal(t, http.StatusForbidden, recorder.Code)
	require.Empty(t, agyTurnPrompts(agyLog(t, log)), "agy was prompted while the organization turned Antigravity off")

	rig.antigravityDisabled.Store(false)
	_, err = session.agent.RunTurn(t.Context(), "may run")
	require.NoError(t, err)
	require.Len(t, agyTurnPrompts(agyLog(t, log)), 1)
}

func TestAntigravityTurnedOffDuringATurnGetsNoMoreRequests(t *testing.T) {
	for name, test := range map[string]struct{ steer, sendNow, stopHook bool }{
		"a message sent during a call": {steer: true},
		"send now":                     {steer: true, sendNow: true},
		"a Stop hook":                  {stopHook: true},
	} {
		t.Run(name, func(t *testing.T) {
			log := installAgyTestBinary(t, steeringScript())
			rig := newClientTestRig(t)
			ls := newAntigravitySession(t, rig, "bypass-permissions")
			if test.stopHook {
				attachTestHooks(t, ls, rig.ws, map[string][]json.RawMessage{"Stop": {printingHook(t, "", `{"decision":"block","reason":"also this"}`)}})
			}
			stream := ls.agent.RunTurnStreaming(t.Context(), "run it")
			testwait.Within(t, 10*time.Second, "the call to start", func() bool {
				_, err := os.Stat(filepath.Join(rig.ws, "started"))
				return err == nil
			})
			rig.antigravityDisabled.Store(true)
			if test.steer {
				_, delivered := ls.agent.Steer("also this")
				require.True(t, delivered)
			}
			if test.sendNow {
				ls.agent.SendNow()
			}
			require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "gate"), nil, 0o600))
			var events []AgentStreamEvent
			for event := range stream {
				if e, ok := event.(AgentStreamEvent); ok {
					events = append(events, e)
				}
			}
			require.Len(t, agyTurnPrompts(agyLog(t, log)), 1, "agy was prompted after the organization turned Antigravity off")
			require.Equal(t, "Antigravity is turned off by your organization.", turnError(events))
			// Whichever model the session moves to answers it.
			require.True(t, slices.ContainsFunc(ls.agent.snapshotMessages(), func(m parallelworks.ChatMessage) bool {
				return m.Role == "user" && strings.Contains(chatcontent.Text(m.Content), "also this")
			}), "the conversation lost what the turn was asked meanwhile")
		})
	}
}

func TestAntigravityTurnedOffDuringATurnAtItsStepLimitStillEndsAtTheLimit(t *testing.T) {
	log := installAgyTestBinary(t, steeringScript())
	rig := newClientTestRig(t)
	ls := newAntigravitySession(t, rig, "bypass-permissions")
	ls.agent.maxTurns = 1
	stream := ls.agent.RunTurnStreaming(t.Context(), "run it")
	testwait.Within(t, 10*time.Second, "the call to start", func() bool {
		_, err := os.Stat(filepath.Join(rig.ws, "started"))
		return err == nil
	})
	rig.antigravityDisabled.Store(true)
	require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "gate"), nil, 0o600))
	var events []AgentStreamEvent
	for event := range stream {
		if e, ok := event.(AgentStreamEvent); ok {
			events = append(events, e)
		}
	}
	require.Empty(t, turnError(events), "a turn with nothing more to ask agy failed")
	require.True(t, ls.agent.turnHitLimit)
	require.Len(t, agyTurnPrompts(agyLog(t, log)), 1)
}

func TestAntigravityMessageARefusedSteerHeldGoesBeforeLaterOnes(t *testing.T) {
	const laterBash = `{"command":"touch later && while [ ! -f later-gate ]; do sleep 0.05; done && echo finished","description":"wait for the later gate"}`
	log := installAgyTestBinary(t, fakeagy.Script{Rules: []fakeagy.Rule{{When: "run it", Steps: []fakeagy.Step{
		{Call: "Bash", Args: json.RawMessage(gatedBash)},
		{Say: "between"},
		{Call: "Bash", Args: json.RawMessage(laterBash)},
	}}}})
	rig := newClientTestRig(t)
	ls := newAntigravitySession(t, rig, "bypass-permissions")
	stream := ls.agent.RunTurnStreaming(t.Context(), "run it")
	sendDuring := func(started, gate, message string, disabled bool) {
		testwait.Within(t, 10*time.Second, "the call to start", func() bool {
			_, err := os.Stat(filepath.Join(rig.ws, started))
			return err == nil
		})
		rig.antigravityDisabled.Store(disabled)
		_, delivered := ls.agent.Steer(message)
		require.True(t, delivered)
		require.NoError(t, os.WriteFile(filepath.Join(rig.ws, gate), nil, 0o600))
	}
	sendDuring("started", "gate", "first message", true)
	sendDuring("later", "later-gate", "second message", false)
	var events []AgentStreamEvent
	for event := range stream {
		if e, ok := event.(AgentStreamEvent); ok {
			events = append(events, e)
		}
	}
	require.Empty(t, turnError(events))
	prompts := agyTurnPrompts(agyLog(t, log))
	require.Len(t, prompts, 2)
	require.True(t, prompts[1].Steer)
	require.Equal(t, "first message\nsecond message", prompts[1].Prompt)
	var sent []string
	for _, m := range ls.agent.snapshotMessages() {
		if text := chatcontent.Text(m.Content); m.Role == "user" && strings.HasSuffix(text, " message") {
			sent = append(sent, text)
		}
	}
	require.Equal(t, []string{"first message", "second message"}, sent)
}

func TestNothingReachesAgyWhileAntigravityIsTurnedOff(t *testing.T) {
	log := installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	resetAntigravityModels(t)
	native := rig.server.get(rig.newSession(t)).agent
	saved := newAntigravitySession(t, rig, "auto")
	require.Empty(t, turnError(runAntigravityTurn(t, saved, "first")))
	id := saved.id
	rig.server.shutdownAll("other")
	server := newAppServer(t.Context(), rig.sdk, "test")
	t.Cleanup(func() { server.shutdownAll("other") })
	resumed, err := server.createSession(id, serverapi.CreateSessionRequest{Workspace: rig.ws}, true, false)
	require.NoError(t, err)
	a := resumed.agent
	for _, message := range dropLeadingSystem(compactTestMessages(strings.Repeat("history ", 300), 14)) {
		a.appendMessage(message)
	}
	_, _, err = a.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "d", Prompt: "p"})
	require.NoError(t, err)
	a.naming.Wait()
	before := len(agyLog(t, log))
	rig.antigravityDisabled.Store(true)

	for name, use := range map[string]func() error{
		"a permission review": func() error {
			v := a.autoReview(t.Context(), approval.Request{Tool: "Bash", Args: json.RawMessage(`{"command":"touch made.txt"}`), Reason: "writes"})
			require.False(t, v.Allowed)
			return errors.New(v.Text)
		},
		"a prompt hook or goal check": func() error {
			_, err := promptCompleter{a}.Complete(t.Context(), "fake-flash", "is it done?")
			return err
		},
		"an agent hook": func() error {
			_, _, err := agentHookRunner{agent: a}.RunHookAgent(t.Context(), "is it done?", "is it done?")
			return err
		},
		"naming the session": func() error {
			_, err := a.generateName(t.Context(), "a request", a.usageRecorder(t.Context(), "name"))
			return err
		},
		"compaction": func() error {
			_, _, err := a.compactConversation(t.Context(), "manual", "")
			return err
		},
		"a subagent": func() error {
			_, _, err := a.runSubagent(t.Context(), SubagentRequest{ID: "task-2", Description: "d", Prompt: "p"})
			return err
		},
		"a fork": func() error {
			_, _, err := a.runSubagent(t.Context(), SubagentRequest{ID: "task-3", Description: "d", Prompt: "p", Type: "fork"})
			return err
		},
		"a follow-up to a subagent": func() error {
			_, _, err := a.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Prompt: "more", Resume: true})
			return err
		},
		"a platform session's subagent on an Antigravity model": func() error {
			_, _, err := native.runSubagent(t.Context(), SubagentRequest{ID: "task-4", Description: "d", Prompt: "p", Model: antigravityTestModel})
			return err
		},
		"a session on agy's own default": func() error {
			_, err := server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: backendACP}, false, false)
			return err
		},
		"/usage": func() error {
			_, err := a.HandleSlashCommand(t.Context(), "usage", "")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, use(), "Antigravity is turned off by your organization.")
		})
	}
	server.shutdownAll("other")
	_, err = newAppServer(t.Context(), rig.sdk, "test").createSession(id, serverapi.CreateSessionRequest{Workspace: rig.ws}, true, false)
	requireAntigravityDisabled(t, err)
	require.Len(t, agyLog(t, log), before, "agy was reached while the organization turned Antigravity off")
}

func TestAntigravitySessionStillTakesItsOtherSettingsWhileTurnedOff(t *testing.T) {
	installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	ls := newAntigravitySession(t, rig, "bypass-permissions")
	require.Empty(t, turnError(runAntigravityTurn(t, ls, "hello")))
	require.True(t, ls.agent.antigravity.running())
	rig.antigravityDisabled.Store(true)

	require.NoError(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{PermissionMode: new("read-only"), RemoteControl: new(false)}, false))
	require.Equal(t, "read-only", ls.agent.engine.Mode().String())
	requireAntigravityDisabled(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new(antigravityTestModel)}, false))
	require.Contains(t, turnError(runAntigravityTurn(t, ls, "must not run")), "turned off by your organization")
	require.False(t, ls.agent.antigravity.running(), "agy went on running after the organization turned Antigravity off")
	require.NoError(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("o:p/m")}, false))
}

func TestLocalAntigravityOptOutCannotBeOverriddenByWorkspaceSettings(t *testing.T) {
	installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	var status serverapi.Status
	antigravityBackend{}.reportStatus(&status)
	require.True(t, status.AntigravityAllowed)

	path, err := settings.FilePath()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(`{"disableAntigravity":true}`), 0600))
	require.NoError(t, os.MkdirAll(filepath.Join(rig.ws, ".agents"), 0700))
	require.NoError(t, os.WriteFile(settings.ProjectSettingsPath(rig.ws, "settings.json"), []byte(`{"disableAntigravity":false}`), 0600))
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(rig.ws, true))
	require.True(t, *config.Load(rig.ws).DisableAntigravity)
	requireAntigravityDisabled(t, requireAntigravity(t.Context(), rig.sdk))
	_, err = rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: antigravityTestModel}, false, false)
	requireAntigravityDisabled(t, err)
	status = serverapi.Status{}
	antigravityBackend{}.reportStatus(&status)
	require.False(t, status.AntigravityAllowed)
}

func TestRememberedAntigravityBackendGivesWayWhileTurnedOff(t *testing.T) {
	installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	require.NoError(t, settings.SaveCodeModel("o:p/m"))
	require.NoError(t, settings.SaveCodeAntigravityModel(antigravityTestModel))

	session, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws}, false, false)
	require.NoError(t, err)
	require.Equal(t, antigravityTestModel, session.agent.Model())

	rig.antigravityDisabled.Store(true)
	session, err = rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws}, false, false)
	require.NoError(t, err)
	require.Equal(t, "o:p/m", session.agent.Model(), "a new session started on Antigravity while the organization turned it off")
}

func TestAntigravityPolicyLookupFailsClosed(t *testing.T) {
	setTestHome(t)
	require.Error(t, requireAntigravityPolicy(t.Context(), nil))
	sdk := orgSettingsServer(t, http.StatusServiceUnavailable, `{"error":"unavailable"}`)
	require.ErrorContains(t, requireAntigravityPolicy(t.Context(), sdk), "could not reach the platform to check the organization's Antigravity policy")
	sdk = orgSettingsServer(t, http.StatusOK, `not the settings`)
	require.Error(t, requireAntigravityPolicy(t.Context(), sdk), "an answer that isn't the settings allowed Antigravity")
	sdk = orgSettingsServer(t, http.StatusOK, `{"settings":{"disableAntigravity":true}}`)
	requireAntigravityDisabled(t, requireAntigravityPolicy(t.Context(), sdk))
	require.NoError(t, requireClaudeCodePolicy(t.Context(), sdk), "turning Antigravity off turned Claude Code off")
	sdk = orgSettingsServer(t, http.StatusOK, `{"settings":{"disableClaudeCode":true}}`)
	require.NoError(t, requireAntigravityPolicy(t.Context(), sdk), "turning Claude Code off turned Antigravity off")
	requireClaudeDisabled(t, requireClaudeCodePolicy(t.Context(), sdk))
}

func TestOrganizationPolicyRefusalShowsThePlatformsMessage(t *testing.T) {
	setTestHome(t)
	sdk := orgSettingsServer(t, http.StatusUnauthorized, `{"error":true,"message":"Your session expired.","code":"unauthorized"}`)
	for _, err := range []error{requireClaudeCodePolicy(t.Context(), sdk), requireAntigravityPolicy(t.Context(), sdk)} {
		require.EqualError(t, err, "API error 401 Unauthorized: Your session expired.")
		apiErr, ok := errors.AsType[*parallelworks.APIError](err)
		require.True(t, ok)
		require.Equal(t, http.StatusUnauthorized, apiErr.StatusCode)
	}
}

func TestOrganizationPolicyLookupCutShortReadsAsACancellation(t *testing.T) {
	setTestHome(t)
	asked := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	sdk := newPolicyTestClient(t, srv.URL)
	ctx, cancel := context.WithCancelCause(t.Context())
	go func() {
		<-asked
		cancel(errDaemonStopped)
	}()
	require.Equal(t, context.Canceled, requireAntigravityPolicy(ctx, sdk))
}

// One answer holds both integrations' policy, so a check for either keeps it while the platform gives none.
func TestOrganizationPolicyKeepsOneAnswerForBothIntegrations(t *testing.T) {
	setTestHome(t)
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"settings":{"disableAntigravity":true}}`))
	}))
	t.Cleanup(srv.Close)
	sdk := newPolicyTestClient(t, srv.URL)

	require.NoError(t, requireClaudeCodePolicy(t.Context(), sdk))
	down.Store(true)
	requireAntigravityDisabled(t, requireAntigravityPolicy(t.Context(), sdk))
}
