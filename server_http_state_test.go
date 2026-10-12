package code

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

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

func TestHeldTurnSettingsApplyBeforeTheNextTurnRuns(t *testing.T) {
	ls := newSettingsTestSession(t)
	startTestTurn(ls)
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("o:p/next")}, false); err != nil {
		t.Fatal(err)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if ch := ls.beginTurnStream(cancelled, "hi", nil); ch != nil {
		t.Fatal("a cancelled turn must not start")
	}
	if got := ls.agent.Model(); got != "o:p/next" {
		t.Fatalf("model = %q, want the held one applied at the turn's start", got)
	}
	_, replay, unwatch := ls.watch(0)
	unwatch()
	if !slices.ContainsFunc(replay, func(ev serverapi.StreamEvent) bool {
		return ev.Type == serverapi.EventState && ev.State.Model == "o:p/next"
	}) {
		t.Error("clients were not told the turn runs on the held model")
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

// /model, /effort and /allocation run mid-turn, so they ride the same hold as
// the pickers instead of switching models under the request in flight.
func TestSlashCommandSettingsWaitForTheRunningTurnToEnd(t *testing.T) {
	ls := newSettingsTestSession(t)
	before := turnSettingsOf(ls)
	startTestTurn(ls)

	for _, c := range []struct{ name, args string }{
		{"model", "o:p/next"},
		{"effort", "high"},
		{"allocation", "research"},
	} {
		out, err := ls.agent.HandleSlashCommand(t.Context(), c.name, c.args)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(out, "(from the next turn)") {
			t.Errorf("/%s %s = %q, want it to say the change waits for the turn", c.name, c.args, out)
		}
	}
	if got := turnSettingsOf(ls); got != before {
		t.Fatalf("mid-turn commands reached the running turn: %+v, want %+v", got, before)
	}

	ls.finishTurn()
	want := turnSettings{model: "o:p/next", effort: "high", allocation: "research"}
	if got := turnSettingsOf(ls); got != want {
		t.Fatalf("after the turn = %+v, want %+v", got, want)
	}
}
