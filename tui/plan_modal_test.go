package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

func TestApplyPlanKey(t *testing.T) {
	last := len(planOptions) - 1
	for _, tc := range []struct {
		name       string
		keys       []string
		start      int
		wantCursor int
		wantEvent  planEvent
	}{
		{name: "down moves", keys: []string{"down"}, wantCursor: 1, wantEvent: planNone},
		{name: "up stops at the top", keys: []string{"up", "up"}, wantCursor: 0, wantEvent: planNone},
		{name: "down stops at the bottom", keys: []string{"down", "down", "down", "down", "down"}, wantCursor: last, wantEvent: planNone},
		{name: "number jumps", keys: []string{"3"}, wantCursor: 2, wantEvent: planNone},
		// A digit past the last row selects nothing: it would otherwise park the
		// cursor off the end, where Enter approves whatever the fallback mode is.
		{name: "a digit past the last row is inert", keys: []string{"9"}, wantCursor: 0, wantEvent: planNone},
		{name: "enter approves", keys: []string{"enter"}, wantCursor: 0, wantEvent: planApprove},
		{name: "esc cancels", keys: []string{"esc"}, wantEvent: planCancel},
		{name: "ctrl+g edits", keys: []string{"ctrl+g"}, wantEvent: planEdit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cursor := tc.start
			var ev planEvent
			for _, key := range tc.keys {
				ev = applyPlanKey(key, &cursor)
			}
			if ev != tc.wantEvent {
				t.Errorf("event = %v, want %v", ev, tc.wantEvent)
			}
			if cursor != tc.wantCursor {
				t.Errorf("cursor = %d, want %d", cursor, tc.wantCursor)
			}
		})
	}
}

// Rows 1-2 build without prompting; row 3 is the one that asks before running.
func TestPlanApprovalMode(t *testing.T) {
	for cursor, want := range []struct {
		mode  string
		clear bool
	}{
		{planModeBypass, true},
		{planModeBypass, false},
		{planModeAccept, false},
	} {
		mode, clear := planApprovalMode(cursor)
		if mode != want.mode || clear != want.clear {
			t.Errorf("row %d = (%q, %v), want (%q, %v)", cursor+1, mode, clear, want.mode, want.clear)
		}
	}
}

// planFS builds a model with a plan prompt already on screen and a live root
// turn, which is what the prompt always appears over.
func planFS(t *testing.T) (FSModel, chan PlanDecision, string) {
	t.Helper()
	return planFSWith(t, &stubAgent{mode: "plan"})
}

// planFSWith raises the pane over a given agent, which showPlan reads: the pane
// snapshots what it needs when it opens, so a stub flipped afterwards is too
// late.
func planFSWith(t *testing.T, agent *stubAgent) (FSModel, chan PlanDecision, string) {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)
	m.cur().events = make(chan any, 1)
	path := filepath.Join(t.TempDir(), "plans", "p.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# Plan\n\nDo it.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ch := make(chan PlanDecision, 1)
	model, _ := m.Update(PlanRequestMsg{Plan: "# Plan\n\nDo it.", Path: path, Response: ch})
	next := model.(FSModel)
	if next.state != statePlanApprove {
		t.Fatalf("state = %v, want statePlanApprove", next.state)
	}
	// The keystroke grace is a real-time window; these tests answer immediately.
	next.plan.shownAt = time.Now().Add(-time.Second)
	return next, ch, path
}

// The plan belongs in the transcript, not the panel, so a long plan can be
// scrolled while the rows stay pinned to the footer.
func TestPlanPromptPutsThePlanInTheTranscript(t *testing.T) {
	m, _, _ := planFS(t)
	items := m.session(rootSessionID).items
	item, ok := items[len(items)-1].(*planItem)
	if !ok {
		t.Fatalf("last transcript item is %T, want *planItem", items[len(items)-1])
	}
	if !strings.Contains(item.plan, "Do it.") {
		t.Errorf("plan item holds %q", item.plan)
	}
	if !strings.Contains(m.View().Content, "Ready to code?") {
		t.Error("the approval panel is not on screen")
	}
}

func TestPlanApproveSwitchesMode(t *testing.T) {
	m, ch, _ := planFS(t)
	m.plan.picker.cursor = 2 // "Yes, manually approve edits"
	model, _ := m.planSelection()
	next := model.(FSModel)

	decision := <-ch
	if !decision.Approved || decision.Mode != planModeAccept || decision.Clear {
		t.Fatalf("decision = %+v, want an approval into accept-edits", decision)
	}
	if got := next.agent.PermissionModeString(); got != planModeAccept {
		t.Errorf("permission mode = %q, want %q", got, planModeAccept)
	}
}

// Row 1 must not wait for the model to end its turn. It used to park the restart
// until agentTurnDoneMsg, and a model that kept calling tools instead — half the
// time in practice — left the session in plan mode with the plan unbuilt.
func TestPlanApproveWithClearStopsTheTurnItself(t *testing.T) {
	m, ch, _ := planFS(t)
	stopped := false
	m.session(rootSessionID).cancelTurn = func() { stopped = true }
	m.plan.picker.cursor = 0 // "Yes, clear context and auto-accept edits"

	model, cmd := m.planSelection()
	next := model.(FSModel)

	decision := <-ch
	if !decision.Approved || !decision.Clear {
		t.Fatalf("decision = %+v, want an approval that clears", decision)
	}
	if !stopped {
		t.Error("the turn that presented the plan was left running")
	}
	// The mode holds until the fresh conversation starts: elevating here would let
	// the model build into a context about to be discarded.
	if got := next.agent.PermissionModeString(); got != "plan" {
		t.Errorf("permission mode = %q, want it to stay plan until the restart", got)
	}
	if cmd == nil {
		t.Fatal("no clear was issued; the restart depends on it")
	}
	if _, ok := cmd().(planClearedMsg); !ok {
		t.Error("the returned command does not clear the conversation")
	}
}

// Answering over a subagent's window still clears and elevates the root. The old
// hook lived in agentTurnDoneMsg, which returns early when the ending turn is not
// the one being viewed, so a plan approved from a child window stranded too.
func TestPlanApproveWithClearFromAChildWindow(t *testing.T) {
	m, ch, _ := planFS(t)
	child := &agentSession{id: "task-1", name: "audit", agent: &stubAgent{mode: "plan"}, activity: "idle"}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)
	m.plan.picker.cursor = 0

	_, cmd := m.planSelection()
	if !(<-ch).Clear {
		t.Fatal("the decision did not clear")
	}
	if cmd == nil {
		t.Fatal("no clear was issued from a child window")
	}
	if _, ok := cmd().(planClearedMsg); !ok {
		t.Error("the returned command does not clear the conversation")
	}
}

// The clear lands and seeds a fresh conversation with the plan and its path.
func TestPlanClearedStartsTheImplementationTurn(t *testing.T) {
	m, _, path := planFS(t)
	m.planRestarting = true // as choosing row 1 leaves it while the clear drains

	model, _ := m.Update(planClearedMsg{plan: "# Plan\n\nDo it.", path: path, mode: planModeBypass})
	next := model.(FSModel)

	if got := next.agent.PermissionModeString(); got != planModeBypass {
		t.Errorf("permission mode = %q, want %q", got, planModeBypass)
	}
	var seeded string
	for _, item := range next.session(rootSessionID).items {
		if u, ok := item.(*userItem); ok {
			seeded = u.text
		}
	}
	if !strings.Contains(seeded, path) {
		t.Errorf("the fresh turn was seeded with %q, which does not name the plan file", seeded)
	}
}

// The clear runs off the update loop, so the restart is pending for as long as
// the cancelled turn takes to drain. An interrupt in that window called the whole
// thing off; starting the turn anyway swallowed it and cleared the conversation.
func TestPlanRestartIsCancelledByAnInterrupt(t *testing.T) {
	m, ch, path := planFS(t)
	m.session(rootSessionID).cancelTurn = func() {}
	m.plan.picker.cursor = 0
	model, _ := m.planSelection()
	next := model.(FSModel)
	<-ch
	if !next.planRestarting {
		t.Fatal("the restart was not marked pending")
	}

	model, _ = next.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	next = model.(FSModel)
	if next.planRestarting {
		t.Error("the interrupt left the restart pending")
	}

	model, _ = next.Update(planClearedMsg{plan: "# Plan\n\nDo it.", path: path, mode: planModeBypass})
	after := model.(FSModel)
	if got := after.agent.PermissionModeString(); got != "plan" {
		t.Errorf("permission mode = %q, want the interrupted restart to leave it alone", got)
	}
	for _, item := range after.session(rootSessionID).items {
		if u, ok := item.(*userItem); ok && strings.Contains(u.text, "Implement the approved plan") {
			t.Error("the interrupted restart still started the implementation turn")
		}
	}
}

// Esc rejects without feedback; the session keeps planning rather than stopping
// the turn, because the plan is finished and only the decision is deferred.
func TestPlanEscKeepsPlanning(t *testing.T) {
	m, ch, _ := planFS(t)
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	next := model.(FSModel)

	decision := <-ch
	if decision.Approved || decision.Feedback != "" {
		t.Fatalf("decision = %+v, want a plain rejection", decision)
	}
	if got := next.agent.PermissionModeString(); got != "plan" {
		t.Errorf("permission mode = %q, want plan", got)
	}
}

// The last row is typed into where it sits. Round 1 opened a second prompt over
// the plan, which hid the thing the user was describing changes to.
func TestPlanFeedbackRowIsTypedInPlace(t *testing.T) {
	m, ch, _ := planFS(t)
	m.plan.picker.cursor = planFeedbackRow

	next := typePlan(t, m, "cover the resume path")
	if next.state != statePlanApprove {
		t.Fatalf("state = %v, want the pane to stay open while typing", next.state)
	}
	if got := next.plan.feedback.Value(); got != "cover the resume path" {
		t.Fatalf("field holds %q", got)
	}
	if !strings.Contains(next.View().Content, "cover the resume path") {
		t.Error("the typed text is not on screen")
	}
	if !strings.Contains(next.View().Content, "Here is the plan:") {
		t.Error("the plan left the screen while typing feedback")
	}

	model, _ := next.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	decision := <-ch
	if decision.Approved || decision.Feedback != "cover the resume path" {
		t.Fatalf("decision = %+v, want the typed feedback", decision)
	}
	if got := model.(FSModel).agent.PermissionModeString(); got != "plan" {
		t.Errorf("permission mode = %q, want plan", got)
	}
}

// An empty field is someone still composing, not a rejection.
func TestPlanFeedbackRowIgnoresEmptyEnter(t *testing.T) {
	m, ch, _ := planFS(t)
	m.plan.picker.cursor = planFeedbackRow

	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := model.(FSModel).state; got != statePlanApprove {
		t.Errorf("state = %v, want the pane to stay open", got)
	}
	select {
	case d := <-ch:
		t.Fatalf("an empty field answered the prompt: %+v", d)
	default:
	}
}

// Arrowing off the row and back must not discard what was typed.
func TestPlanFeedbackSurvivesLeavingTheRow(t *testing.T) {
	m, _, _ := planFS(t)
	m.plan.picker.cursor = planFeedbackRow

	next := typePlan(t, m, "narrow it")
	model, _ := next.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	next = model.(FSModel)
	if next.plan.picker.cursor != planFeedbackRow-1 {
		t.Fatalf("cursor = %d, want it to leave the field", next.plan.picker.cursor)
	}
	if !strings.Contains(next.View().Content, "narrow it") {
		t.Error("the typed text vanished when the cursor left the row")
	}
	model, _ = next.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if got := model.(FSModel).plan.feedback.Value(); got != "narrow it" {
		t.Errorf("field holds %q after returning to the row", got)
	}
}

// typePlan feeds text to the model one key at a time, the way a user does.
func typePlan(t *testing.T, m FSModel, text string) FSModel {
	t.Helper()
	for _, r := range text {
		model, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = model.(FSModel)
	}
	return m
}

// tallPlanFS opens the pane over a plan far longer than the visible budget.
func tallPlanFS(t *testing.T) (FSModel, chan PlanDecision) {
	t.Helper()
	var body strings.Builder
	for i := range 200 {
		fmt.Fprintf(&body, "step %d\n\n", i+1)
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "plan"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().events = make(chan any, 1)
	ch := make(chan PlanDecision, 1)
	model, _ := m.Update(PlanRequestMsg{Plan: body.String(), Path: "/plans/p.md", Response: ch})
	next := model.(FSModel)
	next.plan.shownAt = time.Now().Add(-time.Second)
	return next, ch
}

// The reported bug: the wheel moved the option cursor because the state
// reported MouseModeNone and the terminal turned notches into arrow keys.
func TestPlanPaneReportsTheWheel(t *testing.T) {
	m, _ := tallPlanFS(t)
	if got := m.mouseMode(); got != tea.MouseModeCellMotion {
		t.Fatalf("mouseMode = %v, want CellMotion so wheel events arrive as wheel events", got)
	}
}

func TestPlanWheelScrollsThePlanNotTheOptions(t *testing.T) {
	m, _ := tallPlanFS(t)
	cursor := m.plan.picker.cursor

	model, _ := m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	next := model.(FSModel)
	if next.plan.scroll == 0 {
		t.Error("the wheel did not scroll the plan")
	}
	if next.plan.picker.cursor != cursor {
		t.Errorf("the wheel moved the option cursor to %d", next.plan.picker.cursor)
	}
	// And it must not have scrolled the transcript behind the pane instead.
	if next.vp.YOffset() != m.vp.YOffset() {
		t.Error("the wheel scrolled the transcript behind the pane")
	}

	model, _ = next.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if got := model.(FSModel).plan.scroll; got != 0 {
		t.Errorf("scroll = %d, want it back at the top", got)
	}
}

func TestPlanScrollKeys(t *testing.T) {
	m, _ := tallPlanFS(t)
	budget := m.plan.budget(m.width, m.height)

	for _, tc := range []struct {
		key  tea.KeyPressMsg
		want int
	}{
		{tea.KeyPressMsg{Code: tea.KeyPgDown}, max(budget/2, 1)},
		{tea.KeyPressMsg{Code: tea.KeyPgUp}, 0},
		// One row of the window goes to the ↑ marker at the bottom of the plan.
		{tea.KeyPressMsg{Code: tea.KeyEnd}, len(m.plan.lines) - budget + 1},
		{tea.KeyPressMsg{Code: tea.KeyHome}, 0},
	} {
		model, _ := m.Update(tc.key)
		m = model.(FSModel)
		if m.plan.scroll != tc.want {
			t.Errorf("%v: scroll = %d, want %d", tc.key, m.plan.scroll, tc.want)
		}
		if m.plan.picker.cursor != 0 {
			t.Errorf("%v moved the option cursor", tc.key)
		}
	}
}

// On the typed row home/end are the field's, as in every other text input; the
// plan still answers pgup/pgdn and ctrl+home/ctrl+end from there.
func TestPlanHomeAndEndBelongToTheFeedbackField(t *testing.T) {
	m, _ := tallPlanFS(t)
	m.plan.picker.cursor = planFeedbackRow
	m = typePlan(t, m, "narrow it")
	m.plan.scroll = 10

	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyHome}, {Code: tea.KeyEnd}} {
		model, _ := m.Update(key)
		next := model.(FSModel)
		if next.plan.scroll != 10 {
			t.Errorf("%v scrolled the plan to %d instead of moving the caret", key, next.plan.scroll)
		}
		if got := next.plan.feedback.Value(); got != "narrow it" {
			t.Errorf("%v changed the typed note to %q", key, got)
		}
	}
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyHome, Mod: tea.ModCtrl})
	if got := model.(FSModel).plan.scroll; got != 0 {
		t.Errorf("ctrl+home from the typed row left the plan at %d", got)
	}
}

// Arrows belong to the options, not the plan.
func TestPlanArrowsMoveTheOptionsNotTheScroll(t *testing.T) {
	m, _ := tallPlanFS(t)
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	next := model.(FSModel)
	if next.plan.picker.cursor != 1 {
		t.Errorf("cursor = %d, want 1", next.plan.picker.cursor)
	}
	if next.plan.scroll != 0 {
		t.Errorf("an arrow scrolled the plan to %d", next.plan.scroll)
	}
}

// A plan taller than the budget shows both ends of the window.
func TestPlanPaneWindowsALongPlan(t *testing.T) {
	m, _ := tallPlanFS(t)
	budget := m.plan.budget(m.width, m.height)
	if len(m.plan.lines) <= budget {
		t.Fatalf("test plan is only %d lines, not taller than the %d-line budget", len(m.plan.lines), budget)
	}
	if view := m.View().Content; !strings.Contains(view, "↓") {
		t.Error("no more-below marker on a plan taller than the pane")
	}
	m.plan.scroll = 10
	m.relayout()
	view := m.View().Content
	if !strings.Contains(view, "↑") || !strings.Contains(view, "↓") {
		t.Error("a mid-plan window should mark both ends")
	}
}

// The reported bug: scrolling moved the option block. The frame overflowed the
// terminal by the rows footerView adds outside the pane, and the window grew and
// shrank with the marker count, so the bottom of the panel drifted while paging.
func TestPlanPaneHoldsItsHeightWhileScrolling(t *testing.T) {
	for _, height := range []int{24, 40, 14} {
		m, _ := tallPlanFS(t)
		m = sizedFS(t, m, 80, height)

		var optionRow int
		for _, scroll := range []int{0, 1, 7, 999} {
			m.plan.scroll = scroll
			// Moving onto the typed row must not resize the pane either: the
			// shift+tab hint is drawn whatever the cursor is on for that reason.
			m.plan.picker.cursor = scroll % len(planOptions)
			m.relayout()
			lines := strings.Split(ansi.Strip(m.View().Content), "\n")

			if len(lines) != height {
				t.Errorf("height %d, scroll %d: frame is %d lines", height, scroll, len(lines))
			}
			// The status line is the frame's last row; the pane ends on the one above it.
			if last := lines[len(lines)-2]; !strings.Contains(last, "ctrl+g") {
				t.Errorf("height %d, scroll %d: the pane ends on %q, want the ctrl+g hint", height, scroll, last)
			}
			at := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, planOptions[0]) })
			if scroll == 0 {
				optionRow = at
			} else if at != optionRow {
				t.Errorf("height %d, scroll %d: the options moved from row %d to %d", height, scroll, optionRow, at)
			}
		}
	}
}

// The title and intro lead the scrolled content instead of pinning above it, so
// a long plan gets those rows back once they have been read.
func TestPlanTitleScrollsWithThePlan(t *testing.T) {
	m, _ := tallPlanFS(t)
	m.relayout()
	if !strings.Contains(ansi.Strip(m.View().Content), planTitle) {
		t.Fatalf("%q is not on screen at the top of the plan", planTitle)
	}

	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	m = model.(FSModel)
	if view := ansi.Strip(m.View().Content); strings.Contains(view, planTitle) {
		t.Errorf("%q is still pinned after scrolling to the end of the plan", planTitle)
	}
}

// The click hit-test must measure the same layout the pane draws, or a click
// selects a row other than the one under the cursor. A short plan draws fewer
// rows than the budget allows, so it sits at a different offset than a long one.
func TestPlanRowAtYMatchesTheRenderedRows(t *testing.T) {
	for _, height := range []int{24, 40, 12} {
		for _, plan := range []string{"", "one short plan line"} {
			m, _ := tallPlanFS(t)
			if plan != "" {
				m.plan.body, m.plan.width = plan, 0
			}
			m = sizedFS(t, m, 80, height)
			m.relayout()

			lines := strings.Split(ansi.Strip(m.View().Content), "\n")
			for want, label := range planOptions {
				var wantY int
				for y, line := range lines {
					if strings.Contains(line, label) {
						wantY = y
						break
					}
				}
				if wantY == 0 {
					t.Fatalf("height %d: option %q is not on screen", height, label)
				}
				got, ok := m.planRowAtY(wantY)
				if !ok || got != want {
					t.Errorf("height %d, plan %q: planRowAtY(%d) = %d,%v — row %d is drawn there", height, plan, wantY, got, ok, want)
				}
			}
		}
	}
}

// A plan arriving while a permission dialog owns the footer must wait rather
// than steal it, which would orphan the dialog's channel.
func TestPlanQueuesBehindAConfirm(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "plan"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().events = make(chan any, 1)

	confirmCh := make(chan ConfirmResult, 1)
	model, _ := m.Update(ConfirmRequestMsg{Command: "go test ./...", Reason: "shell command", Result: confirmCh})
	withConfirm := model.(FSModel)
	if withConfirm.state != stateConfirm {
		t.Fatalf("state = %v, want stateConfirm", withConfirm.state)
	}

	planCh := make(chan PlanDecision, 1)
	model, _ = withConfirm.Update(PlanRequestMsg{Plan: "# Plan", Path: "/plans/p.md", Response: planCh})
	queued := model.(FSModel)
	if queued.state != stateConfirm {
		t.Fatalf("the plan stole the permission dialog's footer (state = %v)", queued.state)
	}
	if queued.pendingPlan == nil {
		t.Fatal("the plan was dropped instead of queued")
	}

	queued.confirmPicker.cursor = 0
	model, _ = queued.confirmSelection()
	if shown := model.(FSModel); shown.state != statePlanApprove {
		t.Errorf("state after answering the dialog = %v, want the queued plan to show", shown.state)
	}
}

// A resumed session rebuilds the plan as its own block. Falling through to the
// hidden-tool path would render it as an answered question with no question.
func TestResumeRebuildsThePlanBlock(t *testing.T) {
	items := buildTranscriptItems([]HistoryItem{
		{Kind: "user", Text: "plan the gzip work"},
		{Kind: "tool_call", ToolName: "ExitPlanMode", ToolArgs: `{"plan":"# Plan\n\nCompress on download."}`},
		{Kind: "tool_result", Text: "The user approved the plan."},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"main.go"}`},
		{Kind: "tool_result", Text: "ok"},
	}, "me:test/model", "bob", 80, "", nil)

	var plan *planItem
	var read *toolItem
	for _, it := range items {
		switch v := it.(type) {
		case *planItem:
			plan = v
		case *toolItem:
			if v.name == "ReadFile" {
				read = v
			}
		case *askAnswerItem:
			t.Errorf("the plan rebuilt as an answered question: %+v", v)
		}
	}
	if plan == nil {
		t.Fatal("no plan block after resume")
	}
	if !strings.Contains(plan.plan, "Compress on download") {
		t.Errorf("plan block holds %q", plan.plan)
	}
	// The plan's own result still has to consume a queue slot, or every later
	// result pairs with the wrong block.
	if read == nil || read.result != "ok" {
		t.Errorf("the following tool block did not get its own result: %+v", read)
	}
}

// shift+tab approves and carries the typed note, so a plan needing one change is
// built with it rather than costing a whole planning round trip.
func TestPlanShiftTabApprovesWithTheNote(t *testing.T) {
	m, ch, _ := planFS(t)

	// With nothing typed there is nothing to approve with, so the key is inert.
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if next := model.(FSModel); next.state != statePlanApprove {
		t.Fatalf("an empty field approved on shift+tab; state = %v", next.state)
	}

	m.plan.picker.cursor = planFeedbackRow
	m = typePlan(t, m, "also cover Modulo")
	model, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	next := model.(FSModel)

	decision := <-ch
	if !decision.Approved || decision.Feedback != "also cover Modulo" {
		t.Fatalf("decision = %+v, want an approval carrying the note", decision)
	}
	if decision.Clear {
		t.Error("approving with a note cleared the conversation")
	}
	if decision.Mode != planModeBypass {
		t.Errorf("mode = %q, want %q", decision.Mode, planModeBypass)
	}
	if got := next.agent.PermissionModeString(); got != planModeBypass {
		t.Errorf("permission mode = %q, want %q", got, planModeBypass)
	}
	if !strings.Contains(ansi.Strip(next.View().Content), "also cover Modulo") {
		t.Error("the note is not in the transcript")
	}

	// From an approval row the note rides that row's grant, rather than silently
	// widening a narrower choice the user had already made.
	m, ch, _ = planFS(t)
	m.plan.picker.cursor = planFeedbackRow
	m = typePlan(t, m, "also cover Modulo")
	m.plan.picker.cursor = 2 // "Yes, manually approve edits"
	model, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if decision := <-ch; decision.Mode != planModeAccept {
		t.Errorf("mode = %q, want the selected row's %q", decision.Mode, planModeAccept)
	}
	if got := model.(FSModel).agent.PermissionModeString(); got != planModeAccept {
		t.Errorf("permission mode = %q, want %q", got, planModeAccept)
	}
}

// An edit made in $EDITOR has to reach the pane, not just the transcript block.
// The pane caches its rendered lines, so without invalidating that cache the
// user approves a plan the pane is no longer showing.
func TestPlanEditRefreshesThePane(t *testing.T) {
	m, ch, _ := planFS(t)
	m.plan.scroll = 1
	m.relayout()

	model, _ := m.Update(planEditedMsg{plan: "# Plan\n\nActually do something else entirely."})
	next := model.(FSModel)
	next.relayout()

	pane, _ := next.footerView()
	if pane = ansi.Strip(pane); !strings.Contains(pane, "something else entirely") {
		t.Errorf("the pane still shows the pre-edit plan:\n%s", pane)
	}
	if strings.Contains(pane, "Do it.") {
		t.Errorf("the pre-edit plan is still in the pane:\n%s", pane)
	}
	if next.plan.scroll != 0 {
		t.Errorf("scroll = %d, want the rewritten plan to start at the top", next.plan.scroll)
	}

	// And the edit is what gets approved, not the plan that was replaced.
	next.plan.picker.cursor = 2
	if _, _ = next.planSelection(); !strings.Contains((<-ch).Plan, "something else entirely") {
		t.Error("the approval carried the pre-edit plan")
	}
}

// ctrl+g on the pane opens the plan the session wrote. Where the session is on
// another machine that path is this machine's, so an editor would open a
// different file and the approval would carry a plan nobody wrote. The pane's
// own row carries that, because a transcript line sits behind the pane where
// the user cannot read it.
func TestPlanEditRefusedWhenTheSessionIsHostedElsewhere(t *testing.T) {
	m, ch, path := planFSWith(t, &stubAgent{mode: "plan", remote: true})

	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	if len(lines) != 24 {
		t.Errorf("frame is %d lines, want the pane to still fit the terminal", len(lines))
	}
	// The status line is the frame's last row; the pane ends on the one above it.
	row := lines[len(lines)-2]
	if !strings.Contains(row, "machine hosting this session") || !strings.Contains(row, filepath.Base(path)) {
		t.Errorf("the pane ends on %q, want where the plan file is", row)
	}
	if strings.Contains(row, "ctrl+g") {
		t.Errorf("the pane advertises an editor it will refuse: %q", row)
	}

	model, cmd := m.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	next := model.(FSModel)
	if cmd != nil || next.plan.editing {
		t.Fatalf("an editor was launched on another machine's plan: cmd=%v editing=%v", cmd != nil, next.plan.editing)
	}
	if next.state != statePlanApprove {
		t.Errorf("state = %v, want the pane still waiting for an answer", next.state)
	}
	if got := ansi.Strip(itemTexts(next, next.sessions[0])); strings.Contains(got, "machine hosting this session") {
		t.Errorf("the refusal was filed behind the pane too:\n%s", got)
	}
	// The pane is still live, so the plan can still be answered as it stands.
	next.plan.picker.cursor = 2
	if _, _ = next.planSelection(); !strings.Contains((<-ch).Plan, "Do it.") {
		t.Error("the refused edit cost the pane its plan")
	}
}

// An edit made in $EDITOR has to reach the model too. Sending only the feedback
// let it revise the copy it submitted, and the next save wrote that over the
// user's edit.
func TestPlanFeedbackCarriesAHandEdit(t *testing.T) {
	m, ch, _ := planFS(t)

	model, _ := m.Update(planEditedMsg{plan: "# Plan\n\nThe user's own wording."})
	next := model.(FSModel)
	next.plan.picker.cursor = planFeedbackRow
	next = typePlan(t, next, "and cover resume")
	next.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	decision := <-ch
	if decision.Feedback != "and cover resume" {
		t.Fatalf("decision = %+v, want the typed feedback", decision)
	}
	if !strings.Contains(decision.Plan, "The user's own wording") {
		t.Errorf("the rejection carried %q, losing the hand edit", decision.Plan)
	}
}

// The plan block prints the plan in full a few rows below, so the write that
// saved it keeps its outcome line but folds its diff away until asked for. The
// session's own predicate decides, so a plan written under another machine's home
// folds here too.
func TestPlanWriteKeepsItsOutcomeAndFoldsItsDiff(t *testing.T) {
	const remoteHome = "/home/someone-else/.local/state/pw/plans"
	args := `{"path":"` + remoteHome + `/keen-churning-pearl.md","content":"# Plan\n\n1. Guard the parse.\n"}`

	plan := &toolItem{name: "WriteFile", args: args, done: true, collapsed: true, planFile: planFileEdit("WriteFile", args, permissions.IsPlanFile)}
	if !plan.planFile {
		t.Fatal("a plan write on the session's host was not recognized as one")
	}
	// Stripped: the diff highlights its tokens, so a raw match would pass on any
	// syntax-colored line and the negative assertion would have no teeth.
	body := ansi.Strip(strings.Join(plan.render(80), "\n"))
	if !strings.Contains(body, "keen-churning-pearl.md") {
		t.Error("the collapsed block dropped its header")
	}
	if !strings.Contains(body, "Wrote ") {
		t.Error("the collapsed block dropped its outcome line")
	}
	if strings.Contains(body, "Guard the parse") {
		t.Errorf("the plan is printed twice; the collapsed write still shows its diff:\n%s", body)
	}

	// Folding is only tolerable if a click can undo it, and the click path gates
	// on canCollapse — which every other edit answers no, having nothing to hide.
	if !plan.canCollapse(80) {
		t.Error("the folded plan write refuses the click that would unfold it")
	}

	plan.collapsed = false
	if expanded := ansi.Strip(strings.Join(plan.render(80), "\n")); !strings.Contains(expanded, "Guard the parse") {
		t.Errorf("expanding the block did not bring the diff back:\n%s", expanded)
	}

	// A write anywhere else is untouched.
	other := `{"path":"/work/main.go","content":"package main\n"}`
	elsewhere := &toolItem{name: "WriteFile", args: other, done: true, collapsed: true, planFile: planFileEdit("WriteFile", other, permissions.IsPlanFile)}
	if elsewhere.planFile {
		t.Fatal("a write to something that is not a plan was treated as a plan save")
	}
	if body := ansi.Strip(strings.Join(elsewhere.render(80), "\n")); !strings.Contains(body, "package main") {
		t.Errorf("an ordinary write lost its diff:\n%s", body)
	}
	if elsewhere.canCollapse(80) {
		t.Error("an ordinary write offers a toggle that would reveal nothing")
	}
}

// planOptionY is the screen row an approval label is drawn on.
func planOptionY(t *testing.T, m FSModel, label string) int {
	t.Helper()
	m.relayout()
	for y, line := range strings.Split(ansi.Strip(m.View().Content), "\n") {
		if strings.Contains(line, label) {
			return y
		}
	}
	t.Fatalf("option %q is not on screen", label)
	return 0
}

// The pane swaps in over the transcript, so a click aimed at what was there a
// moment ago must wait out the same grace the answer keys do — otherwise it
// approves a plan the user has not read, clearing the conversation with it.
func TestPlanClickWaitsOutTheGrace(t *testing.T) {
	confirmKeyGrace = 350 * time.Millisecond
	defer func() { confirmKeyGrace = 0 }()

	m, ch, _ := planFS(t)
	m.mouseClicks = true
	m.plan.shownAt = time.Now()
	// A row other than the default, so a click that leaves the selection behind
	// is visible: the user's next Enter would then answer the row they never chose.
	y := planOptionY(t, m, planOptions[2])

	model, _ := m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	next := model.(FSModel)
	if next.state != statePlanApprove {
		t.Fatalf("a click inside the grace window answered the prompt; state = %v", next.state)
	}
	if next.plan.picker.cursor != 0 {
		t.Errorf("a click inside the grace window moved the selection to row %d", next.plan.picker.cursor+1)
	}
	select {
	case d := <-ch:
		t.Fatalf("the plan was decided inside the grace window: %+v", d)
	default:
	}

	next.plan.shownAt = time.Now().Add(-time.Second)
	if _, _ = next.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft}); !(<-ch).Approved {
		t.Error("a click after the grace window did not approve the plan")
	}
}

// The grace holds the keys that decide, the way the permission dialog's does.
// Holding everything instead swallowed scrolling and cursor movement, which
// decide nothing, while letting esc through — and esc rejects the plan.
func TestPlanGraceHoldsOnlyTheAnswerKeys(t *testing.T) {
	confirmKeyGrace = 350 * time.Millisecond
	defer func() { confirmKeyGrace = 0 }()

	m, ch, _ := planFS(t)
	m.plan.shownAt = time.Now()

	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	next := model.(FSModel)
	if next.plan.picker.cursor != 1 {
		t.Errorf("the grace window swallowed a cursor move; cursor = %d", next.plan.picker.cursor)
	}
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: tea.KeyEsc}} {
		model, _ = next.Update(key)
		next = model.(FSModel)
		if next.state != statePlanApprove {
			t.Fatalf("%v answered the prompt inside the grace window", key)
		}
		select {
		case d := <-ch:
			t.Fatalf("%v decided the plan inside the grace window: %+v", key, d)
		default:
		}
	}
}

// The prompt belongs to the root's turn wherever it is answered from. Answering
// over a child's window used to file the note and the outcome in the child's
// transcript, where the plan block is not, and ctrl+c stopped that child instead
// of the turn waiting on the decision.
func TestPlanAnsweredOverAChildWindowActsOnTheRoot(t *testing.T) {
	// The pane opens over whichever window is being viewed, so a plan that
	// finishes while the user is reading a child lands on the child's screen.
	planOverChild := func() (FSModel, chan PlanDecision, *agentSession) {
		t.Helper()
		m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "plan"}})
		m = sizedFS(t, m, 80, 24)
		m.cur().events = make(chan any, 1)
		child := &agentSession{id: "task-1", name: "audit", agent: &stubAgent{mode: "plan"}, activity: "running"}
		child.events = make(chan any, 1)
		m.sessions = append(m.sessions, child)
		m.sessionByID["task-1"] = child
		m.switchSession(1)
		ch := make(chan PlanDecision, 1)
		model, _ := m.Update(PlanRequestMsg{Plan: "# Plan\n\nDo it.", Path: "/plans/p.md", Response: ch})
		next := model.(FSModel)
		if next.state != statePlanApprove || next.activeID() != "task-1" {
			t.Fatalf("state = %v over window %q, want the pane open over the child", next.state, next.activeID())
		}
		next.plan.shownAt = time.Now().Add(-time.Second)
		return next, ch, child
	}

	m, ch, child := planOverChild()
	m.plan.picker.cursor = planFeedbackRow
	m = typePlan(t, m, "narrow it")
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	next := model.(FSModel)
	if got := (<-ch).Feedback; got != "narrow it" {
		t.Fatalf("feedback = %q", got)
	}
	if len(child.items) != 0 {
		t.Errorf("the child's transcript holds the plan outcome: %+v", child.items)
	}
	if !strings.Contains(itemTexts(next, next.session(rootSessionID)), "narrow it") {
		t.Error("the note is not in the root transcript, where the plan is")
	}

	m, _, child = planOverChild()
	model, _ = m.Update(planEditedMsg{plan: "# Plan\n\nRewritten by hand."})
	next = model.(FSModel)
	if len(child.items) != 0 {
		t.Errorf("the child's transcript holds the ctrl+g outcome: %+v", child.items)
	}
	if !strings.Contains(itemTexts(next, next.session(rootSessionID)), "Plan updated") {
		t.Error("the ctrl+g notice is not in the root transcript, where the plan block it rewrote is")
	}

	m, ch, child = planOverChild()
	rootStopped, childStopped := false, false
	m.session(rootSessionID).cancelTurn = func() { rootStopped = true }
	child.cancelTurn = func() { childStopped = true }
	if _, _ = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}); (<-ch).Approved {
		t.Error("ctrl+c approved the plan")
	}
	if !rootStopped {
		t.Error("ctrl+c left the root's planning turn running")
	}
	if childStopped {
		t.Error("ctrl+c stopped the viewed child instead of the turn holding the prompt")
	}
}

// itemTexts renders a session's transcript items flat, for asserting where an
// outcome was filed. It renders at the width the model itself uses, so an item
// holding a cached render answers with it rather than rebuilding.
func itemTexts(m FSModel, s *agentSession) string {
	var out []string
	for _, item := range s.items {
		out = append(out, ansi.Strip(strings.Join(item.render(m.contentWidth()), "\n")))
	}
	return strings.Join(out, "\n")
}

// Emptying the plan file is not a plan. Taking it silently left the pane showing
// a plan the file no longer held, which is then what got approved.
func TestPlanEditToAnEmptyFileKeepsThePlan(t *testing.T) {
	m, _, _ := planFS(t)
	model, _ := m.Update(planEditedMsg{plan: "   \n"})
	next := model.(FSModel)
	if !strings.Contains(next.plan.body, "Do it.") {
		t.Errorf("plan body = %q, want the plan the pane was showing", next.plan.body)
	}
	if !strings.Contains(ansi.Strip(next.View().Content), "empty") {
		t.Error("the emptied file was taken silently")
	}
}

// The field is a live model: sizing it only inside the render pass sizes the
// copy footerView draws from, and a note longer than the row never scrolls.
func TestPlanFeedbackFieldGetsItsWidth(t *testing.T) {
	m, _, _ := planFS(t)
	m.plan.picker.cursor = planFeedbackRow
	m.relayout()
	if got := m.plan.feedback.Width(); got <= 0 || got >= m.width {
		t.Errorf("feedback width = %d, want it sized to the row inside %d columns", got, m.width)
	}
}

// A pasted note belongs to the field the cursor is in, not to the composer
// behind the pane, which is where every paste went.
func TestPlanFeedbackAcceptsAPaste(t *testing.T) {
	m, _, _ := planFS(t)
	m.plan.picker.cursor = planFeedbackRow
	model, _ := m.Update(tea.PasteMsg{Content: "cover the resume path"})
	if got := model.(FSModel).plan.feedback.Value(); got != "cover the resume path" {
		t.Errorf("field holds %q after a paste", got)
	}
}

// The transcript block caches its render, so an edit has to invalidate it or the
// approved plan and the recorded plan are different documents.
func TestPlanBlockRerendersAfterAHandEdit(t *testing.T) {
	m, _, _ := planFS(t)
	m.rebuild()
	// Render at the width the assertion uses, so the block is holding a cached
	// render of the pre-edit plan when the edit lands.
	if before := itemTexts(m, m.session(rootSessionID)); !strings.Contains(before, "Do it.") {
		t.Fatalf("the plan block does not render the plan it was opened with:\n%s", before)
	}

	model, _ := m.Update(planEditedMsg{plan: "# Plan\n\nSomething else entirely."})
	next := model.(FSModel)
	joined := itemTexts(next, next.session(rootSessionID))
	if !strings.Contains(joined, "Something else entirely") {
		t.Errorf("the transcript block still renders the pre-edit plan:\n%s", joined)
	}
}

// A GUI editor never touches the terminal, so the pane stays on screen for it
// rather than being torn down with the alt screen — and stays locked, because
// the file being edited, not the pane, is the answer to the prompt.
func TestPlanEditInAGUIEditorKeepsThePaneUpAndLocked(t *testing.T) {
	m, ch := tallPlanFS(t)
	restore := editPlanCmd
	t.Cleanup(func() { editPlanCmd = restore })
	launched := 0
	editPlanCmd = func(string) (tea.Cmd, bool) {
		launched++
		return nil, true
	}

	model, _ := m.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	next := model.(FSModel)
	if !next.plan.editing {
		t.Fatal("ctrl+g did not leave the pane waiting on the editor")
	}
	if view := ansi.Strip(next.View().Content); !strings.Contains(view, "waiting for the editor") {
		t.Errorf("the pane does not say what it is waiting for:\n%s", view)
	}

	for _, key := range []tea.KeyPressMsg{
		{Code: tea.KeyEnter},
		{Code: '1', Text: "1"},
		{Code: tea.KeyTab, Mod: tea.ModShift},
		{Code: 'g', Mod: tea.ModCtrl},
	} {
		model, _ = next.Update(key)
		next = model.(FSModel)
	}
	select {
	case d := <-ch:
		t.Fatalf("the locked prompt answered the plan: %+v", d)
	default:
	}
	if launched != 1 {
		t.Errorf("ctrl+g opened %d editors, want the one already waiting", launched)
	}

	// Reading the plan is not answering it: the scroll keys stay live, which is
	// half the reason for keeping the pane on screen at all.
	model, _ = next.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	next = model.(FSModel)
	if next.plan.scroll == 0 {
		t.Error("pgdown did not scroll the plan while the editor was open")
	}

	model, _ = next.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	next = model.(FSModel)
	if next.plan.editing {
		t.Error("esc did not stop waiting for the editor")
	}
	if next.state != statePlanApprove {
		t.Errorf("state = %v, want esc to give up on the editor rather than reject the plan", next.state)
	}
	select {
	case d := <-ch:
		t.Fatalf("esc answered the plan: %+v", d)
	default:
	}
}

// The editor returning is what unlocks the prompt; without this the pane waits
// on an editor that has already exited.
func TestPlanEditedMsgStopsTheWait(t *testing.T) {
	m, _, _ := planFS(t)
	m.plan.editing = true
	model, _ := m.Update(planEditedMsg{plan: "# Plan\n\nRewritten by hand."})
	if model.(FSModel).plan.editing {
		t.Error("the pane is still waiting on an editor that returned")
	}
}

// The reported bug: ctrl+g ran every editor through tea.ExecProcess, which
// releases the terminal and takes the alt screen — and with it the plan — down
// for editors that were never going to use it.
func TestPlanEditInAGUIEditorRunsWithoutReleasingTheTerminal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.md")
	if err := os.WriteFile(path, []byte("# Plan\n\nDo it.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A stub named for a GUI editor, found on PATH the way the real one is.
	script := filepath.Join(dir, "code")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf 'edited by hand\\n' >> \"$2\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "code")

	cmd, waiting := editPlanCmd(path)
	if !waiting {
		t.Fatal("a GUI editor asked for the terminal")
	}
	// An ExecProcess command answers with its own internal message and runs the
	// editor only once the program has torn the frame down; this one runs it.
	msg, ok := cmd().(planEditedMsg)
	if !ok {
		t.Fatalf("cmd returned %T, want the edit read back off the update loop", msg)
	}
	if msg.err != nil {
		t.Fatalf("edit failed: %v", msg.err)
	}
	if !strings.Contains(msg.plan, "edited by hand") {
		t.Errorf("plan = %q, want the editor's write", msg.plan)
	}
}

func TestPlanEditorArgv(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "vim")
	got, gui := planEditorArgv("/plans/p.md")
	if len(got) != 2 || got[0] != "vim" || got[1] != "/plans/p.md" {
		t.Errorf("argv = %v, want [vim /plans/p.md]", got)
	}
	if gui {
		// A terminal editor needs the terminal the TUI is drawn on.
		t.Error("vim is reported as a GUI editor")
	}
	// A GUI editor returns immediately without a wait flag, resuming the TUI
	// over an editor the user is still typing in.
	t.Setenv("EDITOR", "code")
	if got, gui = planEditorArgv("/plans/p.md"); len(got) != 3 || got[1] != "--wait" || !gui {
		t.Errorf("argv = %v, gui = %v, want a --wait flag on a GUI editor", got, gui)
	}
	t.Setenv("EDITOR", "code --wait")
	if got, _ = planEditorArgv("/plans/p.md"); len(got) != 3 {
		t.Errorf("argv = %v, want the existing --wait left alone", got)
	}
	t.Setenv("VISUAL", "nvim")
	if got, _ = planEditorArgv("/plans/p.md"); got[0] != "nvim" {
		t.Errorf("argv = %v, want $VISUAL to win", got)
	}
}
