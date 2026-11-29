package tui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// goalModel is a sized full-screen model over a stub with the given goal state.
func goalModel(t *testing.T, stub *stubAgent) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	return sizedFS(t, m, 80, 24)
}

// runGoalCommand stands in for the tea runtime: /goal runs off the update loop,
// so the test executes the returned command and feeds its result back.
func runGoalCommand(t *testing.T, m FSModel, text string) FSModel {
	t.Helper()
	m.composer.textarea.SetValue(text)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	if cmd == nil {
		t.Fatal("/goal returned no command")
	}
	msg, ok := cmd().(goalCommandResultMsg)
	if !ok {
		t.Fatalf("/goal returned %T, want a goalCommandResultMsg", cmd())
	}
	next, _ = m.Update(msg)
	return next.(FSModel)
}

// The session owns the loop, so the TUI's whole job for /goal is to hand the
// argument over and report what came back; the turn it starts arrives on the
// event feed like any other.
func TestFSGoalCommandReportsWhatTheSessionSaid(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := goalModel(t, stub)

	m = runGoalCommand(t, m, "/goal the tests pass")

	if len(stub.goalCommands) != 1 || stub.goalCommands[0] != "the tests pass" {
		t.Fatalf("GoalCommand calls = %v", stub.goalCommands)
	}
	if m.sessions[0].cancelTurn != nil {
		t.Error("the TUI started a turn of its own; the session owns the loop")
	}
	if !transcriptHas(m.cur().items, "Goal set: the tests pass") {
		t.Error("the goal is not reported in the transcript")
	}
	if row := ansi.Strip(m.goalIndicatorRow(80)); !strings.Contains(row, "◎ /goal active") {
		t.Errorf("the row above the composer %q does not show the standing goal", row)
	}
}

// The answer is nothing without the command that asked for it, so the invocation
// is echoed above it and the answer hangs off that echo under a gutter.
func TestFSGoalRecordsTheInvocationAndItsAnswer(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := goalModel(t, stub)

	m = runGoalCommand(t, m, "/goal the tests pass")

	items := m.cur().items
	echo, ok := items[len(items)-2].(*userItem)
	if !ok || echo.text != "/goal the tests pass" {
		t.Fatalf("the invocation was not echoed: %#v", items[len(items)-2])
	}
	answer, ok := items[len(items)-1].(*commandAnswerItem)
	if !ok {
		t.Fatalf("the answer is not gutter-marked: %#v", items[len(items)-1])
	}
	if !answer.attachesUp() {
		t.Error("the answer does not attach to the invocation above it")
	}
	// The session records the invocation itself, so a window that also recorded it
	// would file every /goal twice — once in the conversation the model reads and
	// once more in the transcript a resumed window rebuilds.
	if len(stub.recordedCommands) != 0 {
		t.Errorf("the window recorded the invocation the session already files: %v", stub.recordedCommands)
	}
}

// Clear must work while a turn is in flight: stopping a runaway loop cannot wait
// for the loop. /goal is the only command that runs mid-turn, so it is also the
// only one whose echo can land behind an open streaming block, where it would
// draw above the rest of the response it interrupted.
func TestFSGoalClearRunsDuringATurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
	m := goalModel(t, stub)
	m.sessions[0].events = make(chan any, 1)
	m.cur().events = m.sessions[0].events
	m.appendStreamTo(m.sessions[0], "working on it")

	m = runGoalCommand(t, m, "/goal clear")

	if stub.goalState != "cleared" {
		t.Fatalf("goal state = %q, want cleared", stub.goalState)
	}
	if row := m.goalIndicatorRow(80); row != "" {
		t.Errorf("the row above the composer %q still shows a cleared goal", ansi.Strip(row))
	}
	if m.sessions[0].streaming != nil {
		t.Error("the streaming block is still open behind the echo")
	}
	items := m.cur().items
	if _, ok := items[len(items)-1].(*commandAnswerItem); !ok {
		t.Fatalf("the answer is not last: %#v", items[len(items)-1])
	}
}

func TestFSGoalIndicatorShowsPaused(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "paused", goalCondition: "c"}
	m := goalModel(t, stub)
	if row := ansi.Strip(m.goalIndicatorRow(80)); !strings.Contains(row, "goal paused") {
		t.Errorf("the row above the composer %q does not show the paused goal", row)
	}
}

// The marker has a line of its own above the composer rather than a slot in the
// status line, where it read as chrome among seven badges.
func TestFSGoalIndicatorSitsAboveTheComposer(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
	m := goalModel(t, stub)
	m.relayout()

	// The golden pins how it looks; this pins where it is.
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	if row := lines[m.inputBoxTop-1]; !strings.Contains(row, "◎ /goal active") {
		t.Fatalf("the line above the composer is %q", row)
	}
	if line := ansi.Strip(m.statusLine()); strings.Contains(line, "◎ /goal") {
		t.Errorf("the status line still carries the marker: %q", line)
	}
}

// The row only exists where a composer is drawn, so the states that draw none
// keep it in the status line: a loop waiting on the tool call you are approving
// is exactly when a standing goal has to stay on screen.
func TestFSGoalIndicatorFallsBackWhereThereIsNoComposer(t *testing.T) {
	for name, open := range map[string]func(FSModel) FSModel{
		"permission prompt": func(m FSModel) FSModel {
			next, _ := m.Update(ConfirmRequestMsg{Command: "make", Result: make(chan ConfirmResult, 1)})
			return next.(FSModel)
		},
		"question": func(m FSModel) FSModel {
			return askOnScreen(t, m, AskUserRequestMsg{Questions: oneQuestion("which?")})
		},
	} {
		stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
		m := open(goalModel(t, stub))
		if line := ansi.Strip(m.statusLine()); !strings.Contains(line, "◎ /goal active") {
			t.Errorf("the %s drops the standing goal: %q", name, line)
		}
	}
}

// A check spends tokens with no turn to show for it, so the session has to look
// busy or the spinner stops and the run reads as idle.
func TestFSGoalCheckShowsAsActivity(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c", goalChecking: true}
	m := goalModel(t, stub)
	if !m.anyAgentRunning() {
		t.Error("a goal check in flight does not keep the spinner ticking")
	}
}

// Interrupting stops the work without abandoning the condition, so the notice
// has to name the way back.
func TestFSGoalInterruptNoticeNamesTheWayBack(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
	m := goalModel(t, stub)
	m.sessions[0].events = make(chan any, 1)
	m.cur().events = m.sessions[0].events

	m = endStoppedTurn(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape}))
	if !hasNotice(m.cur().items, interruptedNotice) || !hasNotice(m.cur().items, goalPausedNote) {
		t.Errorf("the stopped turn does not name the way back:\n%s", itemTexts(m, m.cur()))
	}
}

// A stop the session ends as a denial or a failure still paused the goal, so the turn's end names the way back.
func TestFSGoalStopEndingWithoutAStopLineNamesTheWayBack(t *testing.T) {
	for name, end := range map[string]tea.Msg{
		"denied at its prompt": agentTurnDoneMsg{Session: rootSessionID, TurnEnd: &serverapi.TurnEnd{}},
		"failed":               agentErrorMsg{Err: errors.New("stream reset"), Session: rootSessionID},
	} {
		stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
		m := runTools(t, goalModel(t, stub))
		for _, msg := range []tea.Msg{
			agentToolStartMsg{Name: "Bash", Args: `{"command":"rm -rf build"}`},
			ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Result: make(chan ConfirmResult, 1), Done: make(chan struct{})},
			tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl},
			agentToolEndMsg{Name: "Bash", Result: serverapi.RejectedToolUse(""), Session: rootSessionID},
			end,
		} {
			next, _ := m.Update(msg)
			m = next.(FSModel)
		}
		if !hasNotice(m.cur().items, goalPausedNote) || hasNotice(m.cur().items, interruptedNotice) {
			t.Errorf("%s: want the goal's line and no stop line:\n%s", name, itemTexts(m, m.cur()))
		}
	}
}

// A stop that hands the prompt back records no marker, so only the goal's line shows.
func TestFSGoalInterruptHandingThePromptBackNamesOnlyTheGoal(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
	m := fsKey(t, workingFS(t, stub), tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.composer.value() != "refactor the parser" || !hasNotice(m.cur().items, goalPausedNote) || hasNotice(m.cur().items, unrecordedInterruptNotice) {
		t.Errorf("composer %q; want the prompt back and only the goal's line:\n%s", m.composer.value(), itemTexts(m, m.cur()))
	}
}

// A child window's interrupt stops that child; the root's goal is not its to
// stop, so the notice must not claim it paused one.
func TestFSGoalInterruptOfAChildSaysNothingAboutTheGoal(t *testing.T) {
	m := viewedRunningChild(t)
	root, ok := m.sessions[0].agent.(*stubAgent)
	if !ok {
		t.Fatal("root agent is not the stub")
	}
	root.goalState, root.goalCondition = "active", "c"
	m.cur().beginTurn(func() {})

	m = fsKey(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if hasNotice(m.cur().items, goalPausedNote) {
		t.Error("interrupting a child claimed to pause the root's goal")
	}
}

// goalProgress feeds one step of the loop through the update loop.
func goalProgress(t *testing.T, m FSModel, msg GoalProgressMsg) FSModel {
	t.Helper()
	next, _ := m.Update(msg)
	return next.(FSModel)
}

// Click and ctrl+o are the two ways in, and they differ: clicking opens the one
// line, the way a tool call behaves, while ctrl+o is a transcript-wide mode that
// opens every block already filed alongside it.
func TestFSGoalProgressOpensOnClickAndWithCtrlO(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
	m := goalModel(t, stub)
	m = goalProgress(t, m, GoalProgressMsg{Turns: 1, Condition: "the tests pass", Reason: "first reason"})
	m = goalProgress(t, m, GoalProgressMsg{Turns: 2, Condition: "the tests pass", Reason: "second reason"})

	last := len(m.cur().items) - 1
	m.cur().collapse.set(blockRef{ordinal: callsBefore(m.cur().items, last)}, false)
	m.rebuild()
	if !transcriptHas(m.cur().items, "second reason") {
		t.Error("the clicked line did not open")
	}
	if transcriptHas(m.cur().items, "first reason") {
		t.Error("opening one line opened the others too")
	}

	next, _ := m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	m = next.(FSModel)
	if !transcriptHas(m.cur().items, "first reason") {
		t.Error("ctrl+o does not open the goal lines it did not open itself")
	}
	if !transcriptHas(m.cur().items, "Goal: the tests pass") {
		t.Error("the opened line does not name the goal it judged")
	}
}

// A finish and a failure say everything on the line, so offering a fold that
// reveals nothing would read as a block that failed to open.
func TestFSGoalProgressFoldsOnlyWhatItHides(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  GoalProgressMsg
		want bool
	}{
		{"continuing with a reason", GoalProgressMsg{Reason: "not yet"}, true},
		{"continuing with no reason", GoalProgressMsg{}, false},
		{"achieved", GoalProgressMsg{Achieved: true, Reason: "done"}, false},
		{"check failed", GoalProgressMsg{Stopped: true, Err: "timeout"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := &goalProgressItem{msg: tc.msg}
			if got := item.canCollapse(80); got != tc.want {
				t.Errorf("canCollapse = %v, want %v", got, tc.want)
			}
		})
	}
}

// A check held back says why and when it runs again: a usage limit names the limit, and an outage names the failure.
func TestFSGoalHeldBackCheckSaysWhy(t *testing.T) {
	at := time.Date(2026, 10, 12, 15, 42, 0, 0, time.Local)
	for _, tc := range []struct {
		name string
		msg  GoalProgressMsg
		want string
	}{
		{"usage limit", GoalProgressMsg{ResumeAt: at}, "◎ Usage limit reached. The goal is checked again at Oct 12 15:42."},
		{"outage", GoalProgressMsg{ResumeAt: at, Err: "API Error: 529 Overloaded"}, "◎ Goal check failed: API Error: 529 Overloaded\n   The goal is checked again at Oct 12 15:42."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ansi.Strip(strings.Join((&goalProgressItem{msg: tc.msg}).render(120), "\n")); got != tc.want {
				t.Errorf("render = %q, want %q", got, tc.want)
			}
		})
	}
}

// A check-in comes on the minute, so its wait reads in whole minutes, as the web's does.
func TestFSGoalCheckinReadsInMinutes(t *testing.T) {
	for waited, want := range map[time.Duration]string{
		30*time.Minute + 300*time.Millisecond: "(30m)",
		90*time.Minute + 20*time.Second:       "(1h 30m)",
	} {
		if got := (&goalProgressItem{msg: GoalProgressMsg{Waited: waited}}).line(); !strings.HasSuffix(got, want) {
			t.Errorf("check-in after %s reads %q, want it to end %q", waited, got, want)
		}
	}
}

// A stopped loop with nothing to say files nothing: the event exists to unblock a
// run following the loop, not to report.
func TestFSGoalStoppedWithoutAnErrorFilesNothing(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := goalModel(t, stub)
	before := len(m.cur().items)

	m = goalProgress(t, m, GoalProgressMsg{Turns: 3, Stopped: true})

	if got := len(m.cur().items); got != before {
		t.Errorf("filed %d items for a silent stop, want none", got-before)
	}
}

// A check that failed leaves the goal set, so the line has to say the loop is not
// over — and it is a warning, not the quiet continuing line.
func TestFSGoalCheckFailureWarnsAndSaysTheGoalStands(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
	m := goalModel(t, stub)

	m = goalProgress(t, m, GoalProgressMsg{Stopped: true, Err: "gateway timeout"})

	if !transcriptHas(m.cur().items, "gateway timeout") {
		t.Error("the check failure is not reported")
	}
	if !transcriptHas(m.cur().items, "still set") {
		t.Error("the failure line does not say the goal stands")
	}
}

// A resumed transcript rebuilds each goal step from its record alone.
func TestFSGoalStepsRehydrateFromTheirRecords(t *testing.T) {
	record := func(p serverapi.GoalProgress) HistoryItem {
		body, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return HistoryItem{Kind: "goal_progress", Text: string(body)}
	}
	items := buildTranscriptItems([]HistoryItem{
		record(serverapi.GoalProgress{Turns: 2, Condition: "the tests pass", Reason: "one test still fails"}),
		record(serverapi.GoalProgress{Turns: 5, Outcome: serverapi.GoalOutcomeAchieved, ElapsedMs: 52_000, Tokens: 2100}),
		record(serverapi.GoalProgress{Outcome: serverapi.GoalOutcomeStopped, Err: "gateway timeout"}),
	}, 80, "", nil)

	want := []GoalProgressMsg{
		{Turns: 2, Condition: "the tests pass", Reason: "one test still fails"},
		{Turns: 5, Achieved: true, Elapsed: 52 * time.Second, Tokens: 2100},
		{Stopped: true, Err: "gateway timeout"},
	}
	if len(items) != len(want) {
		t.Fatalf("rehydrated %d items, want a step per record: %#v", len(items), items)
	}
	for i, w := range want {
		if step, ok := items[i].(*goalProgressItem); !ok || step.msg != w {
			t.Errorf("item %d = %#v, want a step with %+v", i, items[i], w)
		}
	}
}

// The block belongs to the session, so a window attaching later rebuilds it from
// the conversation rather than showing turns with nothing to explain them.
func TestFSGoalViewRehydratesTheBlock(t *testing.T) {
	items := buildTranscriptItems([]HistoryItem{{
		Kind:     "goal_view",
		ToolName: "/goal the tests pass",
		Text:     "Goal set: the tests pass",
	}}, 80, "", nil)

	if len(items) != 2 {
		t.Fatalf("rehydrated %d items, want the invocation and its answer", len(items))
	}
	echo, ok := items[0].(*userItem)
	if !ok || echo.text != "/goal the tests pass" {
		t.Errorf("first item is not the invocation: %#v", items[0])
	}
	answer, ok := items[1].(*commandAnswerItem)
	if !ok || !strings.Contains(answer.text, "Goal set: the tests pass") {
		t.Errorf("second item is not the answer: %#v", items[1])
	}
}

// A bare /goal edit loads the standing condition into the input to rewrite,
// fetched when asked rather than carried on every state snapshot.
func TestFSGoalEditLoadsTheConditionIntoTheInput(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalCondition: "the tests pass", goalState: "paused"}
	m := goalModel(t, stub)

	m.composer.textarea.SetValue("/goal edit")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	if cmd == nil {
		t.Fatal("/goal edit returned no command")
	}
	next, _ = m.Update(cmd())
	m = next.(FSModel)

	if got := m.composer.textarea.Value(); got != "/goal edit the tests pass" {
		t.Errorf("input = %q, want the condition loaded to rewrite", got)
	}
	if len(stub.goalCommands) != 0 {
		t.Errorf("a bare edit ran /goal %v; it only reads the condition", stub.goalCommands)
	}
}
