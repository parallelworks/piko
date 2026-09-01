package code

import (
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

// planRecords counts the /plan blocks the conversation holds, which is what a
// resumed transcript rebuilds the record from.
func planRecords(ls *liveSession, invocation string) int {
	n := 0
	for _, m := range ls.agent.Messages() {
		if m.Role == "user" && strings.Contains(contentText(m.Content), "<command-input>"+invocation+"</command-input>") {
			n++
		}
	}
	return n
}

// The switch is the whole answer where the session was not planning, so it says
// nothing and files nothing: every client's status line already carries the mode.
func TestPlanRouteSwitchesQuietly(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)

	resp, err := newDaemonConn(rig.dial).planCommand(t.Context(), id, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Action != serverapi.PlanActionQuiet || resp.Output != "" || resp.Plan.Path != "" {
		t.Errorf("bare /plan on a fresh session = %+v, want a quiet switch", resp)
	}
	if resp.PermissionMode != "plan" {
		t.Errorf("mode after /plan = %q, want plan", resp.PermissionMode)
	}
	if got := planRecords(ls, "/plan"); got != 0 {
		t.Errorf("filed %d records for an answer that said nothing", got)
	}
}

// Already planning with nothing written, /plan answers the other question, and
// the wording says the mode was not the news.
func TestPlanRouteReportsNothingPlannedYet(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	conn := newDaemonConn(rig.dial)
	if _, err := conn.planCommand(t.Context(), id, "", ""); err != nil {
		t.Fatal(err)
	}

	resp, err := conn.planCommand(t.Context(), id, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Action != serverapi.PlanActionAnswer || resp.Output != planNothingYet(false) {
		t.Errorf("second bare /plan = %+v, want the already-planning answer", resp)
	}
	if resp.Plan.Path != "" {
		t.Errorf("answered with a plan file it does not have: %q", resp.Plan.Path)
	}
}

// The plan comes back with the file holding it, filed as the record a resumed
// transcript rebuilds from and announced so a window that did not run the
// command grows the same block. The announcement names the window that asked,
// which already rendered the block and would otherwise reseed a duplicate.
func TestPlanRouteAnswersWithThePlanAndFilesIt(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	path, err := ls.agent.WritePlanFile("# Plan\n\nGuard the parse.")
	if err != nil {
		t.Fatal(err)
	}

	resp, err := newDaemonConn(rig.dial).planCommand(t.Context(), id, "", "window-1")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Action != serverapi.PlanActionShow || resp.Plan.Path != path {
		t.Fatalf("/plan with a saved plan = %+v, want the plan at %s", resp, path)
	}
	if !strings.Contains(resp.Plan.Body, "Guard the parse.") {
		t.Errorf("answer carried %q, not the saved plan", resp.Plan.Body)
	}
	if resp.Output != "" {
		t.Errorf("answered with prose as well as the plan: %q", resp.Output)
	}
	if got := planRecords(ls, "/plan"); got != 1 {
		t.Errorf("the invocation was filed %d times, want once", got)
	}
	if got := historyChangedClient(t, ls); got != "window-1" {
		t.Errorf("announcement names client %q, want the window that asked", got)
	}
}

// `open` names the file for a client to hand to an editor. The record waits for
// that editor to exit, so the session must not file one now.
func TestPlanRouteOpenLeavesTheRecordToTheClient(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	path, err := ls.agent.WritePlanFile("# Plan\n\nGuard the parse.")
	if err != nil {
		t.Fatal(err)
	}

	resp, err := newDaemonConn(rig.dial).planCommand(t.Context(), id, serverapi.PlanOpenArg, "")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Action != serverapi.PlanActionOpen || resp.Plan.Path != path {
		t.Fatalf("/plan open = %+v, want the file to open", resp)
	}
	if got := planRecords(ls, "/plan "+serverapi.PlanOpenArg); got != 0 {
		t.Errorf("filed %d records before the editor had exited", got)
	}
}

// A request is a prompt the user typed, so the session takes plan mode and the
// caller sends it the way it sends every other prompt.
func TestPlanRouteWithARequestAsksForATurn(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)

	resp, err := newDaemonConn(rig.dial).planCommand(t.Context(), id, "add a Subtract function", "")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Action != serverapi.PlanActionTurn || resp.PermissionMode != "plan" {
		t.Errorf("/plan <request> = %+v, want plan mode and a turn to send", resp)
	}
	if resp.Output != "" || resp.Plan.Path != "" {
		t.Errorf("/plan <request> answered as well as asking for a turn: %+v", resp)
	}
	if got := planRecords(ls, "/plan add a Subtract function"); got != 0 {
		t.Errorf("filed %d records for a command whose turn carries its own prompt", got)
	}
	if ls.agent.turnActive() {
		t.Error("the session started the turn itself; the prompt is the caller's to send")
	}
}

// /plan cannot be reached the generic way: without this it fell through to a
// handler that only knows how to name its own route.
func TestPlanIsRefusedOnTheGenericCommandRoute(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)

	_, err := newDaemonConn(rig.dial).command(t.Context(), id, "plan", "")
	if err == nil {
		t.Fatal("/plan ran through the generic command route")
	}
	if !strings.Contains(err.Error(), "own route") {
		t.Errorf("refusal = %v, want it to name the plan route", err)
	}
}

// messagesToHistory building the record right is not enough: it reaches a client
// through historyToWire/historyFromWire, and a field those two do not copy is
// dropped in silence. The plan is the file's, and only this process can read it.
func TestPlanBodySurvivesTheHistoryWire(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir()})
	path, err := a.WritePlanFile("# Plan\n\nGuard the parse.")
	if err != nil {
		t.Fatal(err)
	}
	a.RecordCommandOutput("plan", "", path)
	a.RecordCommandOutput("plan", serverapi.PlanOpenArg, path)

	got := historyFromWire(historyToWire(messagesToHistory(a.Messages())))
	if len(got) != 2 {
		t.Fatalf("rebuilt %d items, want 2: %+v", len(got), got)
	}
	if got[0].Text != path || !strings.Contains(got[0].PlanBody, "Guard the parse.") {
		t.Errorf("the shown plan crossed the wire as %+v", got[0])
	}
	// A handoff shows no plan block, so reading the file for one would be work
	// nobody renders.
	if got[1].PlanBody != "" {
		t.Errorf("an /plan open record carried a plan body: %q", got[1].PlanBody)
	}
}

// The session decides and the window renders, each naming the vocabulary on its
// own side of the wire rather than importing the other's. Nothing but this keeps
// the two one language.
func TestPlanVocabularyMatchesTheWindow(t *testing.T) {
	for _, pair := range [][2]string{
		{serverapi.PlanOpenArg, tui.PlanOpenArg},
		{serverapi.PlanActionAnswer, tui.PlanAnswer},
		{serverapi.PlanActionShow, tui.PlanShow},
		{serverapi.PlanActionTurn, tui.PlanTurn},
		{serverapi.PlanActionOpen, tui.PlanOpen},
		{serverapi.PlanActionQuiet, tui.PlanQuiet},
	} {
		if pair[0] != pair[1] {
			t.Errorf("the session says %q where the window says %q", pair[0], pair[1])
		}
	}
}
