package code

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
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

// /model, /effort and /allocation run mid-turn, so they ride the same hold as
// the pickers instead of switching models under the request in flight.
func TestSlashCommandSettingsWaitForTheRunningTurnToEnd(t *testing.T) {
	ls := newSettingsTestSession(t)
	before := turnSettingsOf(ls)
	startTestTurn(ls)

	for _, c := range []struct{ name, args string }{
		{"model", "org:p/next"},
		{"effort", "high"},
		{"allocation", "research"},
	} {
		out, err := ls.agent.HandleSlashCommand(t.Context(), c.name, c.args)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(out, "(applies to the next turn)") {
			t.Errorf("/%s %s = %q, want it to say the change waits for the turn", c.name, c.args, out)
		}
	}
	if got := turnSettingsOf(ls); got != before {
		t.Fatalf("mid-turn commands reached the running turn: %+v, want %+v", got, before)
	}

	ls.finishTurn()
	want := turnSettings{model: "org:p/next", effort: "high", allocation: "research"}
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
	out, err := ls.agent.HandleSlashCommand(t.Context(), "effort", "max")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Effort set to") {
		t.Fatalf("/effort max = %q, want it accepted for the held model", out)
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
		{"effort", "high"},
		{"allocation", "research"},
	} {
		out, err := ls.agent.HandleSlashCommand(t.Context(), c.name, c.args)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(out, "(applies to the next turn)") {
			t.Errorf("/%s %s = %q, want it to say the change waits for the turn", c.name, c.args, out)
		}
	}
	if got := turnSettingsOf(ls); got != before {
		t.Fatalf("changes reached the running turn: %+v, want %+v", got, before)
	}

	release()
	want := turnSettings{model: "org:p/next", effort: "high", allocation: "research"}
	if got := turnSettingsOf(ls); got != want {
		t.Fatalf("after the slot freed = %+v, want %+v", got, want)
	}
	if got := ls.agent.heldTurnSettings(); got.Model != nil || got.Effort != nil || got.Allocation != nil {
		t.Errorf("held after release = %+v, want nothing", got)
	}
}
