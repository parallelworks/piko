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

func testPlan(t *testing.T, req PlanRequestMsg) (*planPrompt, chan PlanDecision, *stubAgent) {
	resp := make(chan PlanDecision, 1)
	req.Response = resp
	agent := &stubAgent{mode: "plan"}
	return newPlanPrompt(t.Context(), req, agent, false), resp, agent
}

func pressPlan(p *planPrompt, keys ...tea.KeyPressMsg) surfaceResult {
	var res surfaceResult
	for _, k := range keys {
		res, _ = p.update(k)
	}
	return res
}

func planDecision(t *testing.T, resp chan PlanDecision) PlanDecision {
	t.Helper()
	select {
	case d := <-resp:
		return d
	default:
		t.Fatal("the plan was not answered")
		return PlanDecision{}
	}
}

func planOnScreen(t *testing.T, m FSModel, req PlanRequestMsg) FSModel {
	t.Helper()
	if req.Response == nil {
		req.Response = make(chan PlanDecision, 1)
	}
	next, _ := m.Update(req)
	m = next.(FSModel)
	requireSurface[*planPrompt](t, m)
	return m
}

func planShown(m FSModel) *planPrompt {
	p, _ := m.host.owner().(*planPrompt)
	return p
}

var (
	planDown  = tea.KeyPressMsg{Code: tea.KeyDown}
	planUp    = tea.KeyPressMsg{Code: tea.KeyUp}
	planEnter = tea.KeyPressMsg{Code: tea.KeyEnter}
	planNote  = tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
)

func planDigit(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

func TestPlanPromptKeysMoveTheCursor(t *testing.T) {
	last := len(planOptions) - 1
	for _, tc := range []struct {
		name string
		keys []tea.KeyPressMsg
		want int
	}{
		{"down moves", []tea.KeyPressMsg{planDown}, 1},
		{"up stops at the top", []tea.KeyPressMsg{planUp, planUp}, 0},
		{"down stops at the bottom", []tea.KeyPressMsg{planDown, planDown, planDown, planDown, planDown}, last},
		{"number jumps", []tea.KeyPressMsg{planDigit('3')}, 2},
		{"a digit past the last row is inert", []tea.KeyPressMsg{planDigit('9')}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _, _ := testPlan(t, PlanRequestMsg{Plan: "# Plan"})
			if res := pressPlan(p, tc.keys...); res.close {
				t.Fatalf("%s answered the plan", tc.name)
			}
			if p.picker.cursor != tc.want {
				t.Errorf("cursor = %d, want %d", p.picker.cursor, tc.want)
			}
		})
	}
}

// Only the row that keeps the conversation sets the mode here; a clear's mode rides the restart.
func TestPlanPromptApprovesIntoTheRowsMode(t *testing.T) {
	for _, tc := range []struct {
		row     rune
		want    PlanDecision
		mode    string
		outcome string
	}{
		{'1', PlanDecision{Approved: true, Mode: planModeAuto, Clear: true, Plan: "# Plan"}, "plan", "  ✓ Plan approved; clearing the conversation to build it"},
		{'2', PlanDecision{Approved: true, Mode: planModeAuto, Plan: "# Plan"}, planModeAuto, "  ✓ Plan approved; auto mode"},
		{'3', PlanDecision{Approved: true, Mode: planModeAccept, Plan: "# Plan"}, planModeAccept, "  ✓ Plan approved; accept-edits mode"},
	} {
		t.Run(string(tc.row), func(t *testing.T) {
			p, resp, agent := testPlan(t, PlanRequestMsg{Plan: "# Plan"})
			res := pressPlan(p, planDigit(tc.row), planEnter)
			if d := planDecision(t, resp); d != tc.want {
				t.Errorf("decision = %+v, want %+v", d, tc.want)
			}
			if got := agent.PermissionModeString(); got != tc.mode {
				t.Errorf("main session's mode = %q, want %q", got, tc.mode)
			}
			if got, ok := res.intent.(planDecidedMsg); !res.close || !ok || got.outcome != tc.outcome || got.note != "" {
				t.Errorf("result = %+v, want the prompt closed noting %q", res, tc.outcome)
			}
		})
	}
}

// The note goes back on Enter or approves on shift+tab; an empty note decides nothing.
func TestPlanPromptFeedback(t *testing.T) {
	p, resp, _ := testPlan(t, PlanRequestMsg{Plan: "# Plan"})
	if res := pressPlan(p, planDigit('4'), planEnter); res.close {
		t.Fatal("an empty note answered the plan")
	}
	if res := pressPlan(p, planNote); res.close {
		t.Fatal("shift+tab approved with an empty note")
	}
	res := pressPlan(p, planDigit('c'), planDigit('3'), planEnter)
	if d := planDecision(t, resp); d != (PlanDecision{Feedback: "c3", Plan: "# Plan"}) {
		t.Errorf("decision = %+v, want the plan sent back with the note", d)
	}
	want := planDecidedMsg{note: "c3", outcome: "  ✗ Plan not approved; still planning"}
	if got, ok := res.intent.(planDecidedMsg); !ok || got.note != want.note || got.outcome != want.outcome {
		t.Errorf("intent = %+v, want the note and outcome for the main transcript", res.intent)
	}

	p, resp, agent := testPlan(t, PlanRequestMsg{Plan: "# Plan"})
	pressPlan(p, planDigit('4'), planDigit('x'), planUp, planUp, planNote)
	if d := planDecision(t, resp); d != (PlanDecision{Approved: true, Mode: planModeAuto, Plan: "# Plan", Feedback: "x"}) {
		t.Errorf("decision = %+v, want an approval that keeps the conversation, from row 1 too, carrying the note", d)
	}
	if got := agent.PermissionModeString(); got != planModeAuto {
		t.Errorf("main session's mode = %q, want %q", got, planModeAuto)
	}
}

// While an editor holds the plan file, no key decides the plan; esc stops waiting instead.
func TestPlanPromptWaitsOnTheEditor(t *testing.T) {
	stubPlanEditor(t, true)
	p, _, _ := testPlan(t, PlanRequestMsg{Plan: "# Plan", Path: "/plans/p.md"})
	pressPlan(p, tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if !p.editing {
		t.Fatal("ctrl+g did not wait on the editor")
	}
	for _, k := range []tea.KeyPressMsg{planEnter, planDigit('3'), planNote} {
		if res := pressPlan(p, k); res.close {
			t.Fatalf("%v answered the plan while the editor held it", k)
		}
	}
	if res := pressPlan(p, tea.KeyPressMsg{Code: tea.KeyEsc}); res.close || p.editing {
		t.Errorf("esc: closed=%v editing=%v, want it to stop waiting and keep the plan up", res.close, p.editing)
	}
	if res, _ := p.update(planEditedMsg{plan: "# Plan\n\nBy hand."}); res.intent == nil {
		t.Error("the edit coming back noted nothing for the main transcript")
	}
}

// ctrl+c sends the plan back and stops the main agent's turn, whichever window it shows over.
func TestPlanPromptCtrlCStopsTheMainTurn(t *testing.T) {
	p, resp, _ := testPlan(t, PlanRequestMsg{Plan: "# Plan"})
	res, _ := p.interrupt()
	if d := planDecision(t, resp); d != (PlanDecision{}) {
		t.Errorf("decision = %+v, want the plan sent back", d)
	}
	if !res.close || res.intent != (stopPromptOwnerMsg{session: rootSessionID}) {
		t.Errorf("result = %+v, want the prompt closed and the main turn stopped", res)
	}
}

// stubPlanEditor counts launches; gui keeps the pane up.
func stubPlanEditor(t *testing.T, gui bool) *int {
	t.Helper()
	restore := editPlanCmd
	t.Cleanup(func() { editPlanCmd = restore })
	launched := 0
	editPlanCmd = func(string, func(planEditedMsg) tea.Msg) (tea.Cmd, bool) {
		launched++
		return nil, gui
	}
	return &launched
}

// planFS raises the pane over a live root turn, which a plan always arrives in.
func planFS(t *testing.T) (FSModel, chan PlanDecision, string) {
	t.Helper()
	return planFSWith(t, &stubAgent{mode: "plan"})
}

// planFSWith takes the agent first, as the pane reads it when the request arrives.
func planFSWith(t *testing.T, agent *stubAgent) (FSModel, chan PlanDecision, string) {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)
	m.cur().openTurn(make(chan any, 1))
	path := filepath.Join(t.TempDir(), "plans", "p.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# Plan\n\nDo it.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ch := make(chan PlanDecision, 1)
	return planOnScreen(t, m, PlanRequestMsg{Plan: "# Plan\n\nDo it.", Path: path, Response: ch}), ch, path
}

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

// The outcome goes to the root, where the plan block is: the child's transcript is about to be discarded.
func TestPlanApproveWithClearFromAChildWindow(t *testing.T) {
	m, ch, _ := planFS(t)
	child := &agentSession{id: "task-1", name: "audit", agent: &stubAgent{mode: "plan"}, activity: "idle"}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)

	next := fsKey(t, m, planEnter)
	if !(<-ch).Clear {
		t.Fatal("the decision did not clear")
	}
	if !hasNotice(next.session(rootSessionID).items, "Plan approved") {
		t.Error("the root was not told the plan was approved")
	}
	if hasNotice(child.items, "Plan approved") {
		t.Error("the outcome was filed in the child's transcript")
	}
}

// Esc keeps planning rather than stopping the turn: the plan is finished, only the decision waits.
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

// The note is typed in place, so the plan it describes stays in view.
func TestPlanFeedbackRowIsTypedInPlace(t *testing.T) {
	m, ch, _ := planFS(t)
	m = fsKey(t, m, planDigit('4'))

	next := typePlan(t, m, "cover the resume path")
	if planShown(next) == nil {
		t.Fatalf("owner = %T, want the pane to stay open while typing", next.host.owner())
	}
	if got := planShown(next).feedback.input.Value(); got != "cover the resume path" {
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

func TestPlanFeedbackSurvivesLeavingTheRow(t *testing.T) {
	m, _, _ := planFS(t)
	m = fsKey(t, m, planDigit('4'))

	next := typePlan(t, m, "narrow it")
	model, _ := next.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	next = model.(FSModel)
	if got := planShown(next).picker.cursor; got != planFeedbackRow-1 {
		t.Fatalf("cursor = %d, want it to leave the field", got)
	}
	if !strings.Contains(next.View().Content, "narrow it") {
		t.Error("the typed text vanished when the cursor left the row")
	}
	model, _ = next.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if got := planShown(model.(FSModel)).feedback.input.Value(); got != "narrow it" {
		t.Errorf("field holds %q after returning to the row", got)
	}
}

func typePlan(t *testing.T, m FSModel, text string) FSModel {
	t.Helper()
	for _, r := range text {
		model, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = model.(FSModel)
	}
	return m
}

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
	return planOnScreen(t, m, PlanRequestMsg{Plan: body.String(), Path: "/plans/p.md", Response: ch}), ch
}

// Without mouse reporting the terminal turns wheel notches into arrow keys, which move the cursor.
func TestPlanPaneReportsTheWheel(t *testing.T) {
	m, _ := tallPlanFS(t)
	if got := m.mouseMode(); got != tea.MouseModeCellMotion {
		t.Fatalf("mouseMode = %v, want CellMotion so wheel events arrive as wheel events", got)
	}
}

func TestPlanWheelScrollsThePlanNotTheOptions(t *testing.T) {
	m, _ := tallPlanFS(t)
	cursor := planShown(m).picker.cursor

	model, _ := m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	next := model.(FSModel)
	if planShown(next).scroll == 0 {
		t.Error("the wheel did not scroll the plan")
	}
	if planShown(next).picker.cursor != cursor {
		t.Errorf("the wheel moved the option cursor to %d", planShown(next).picker.cursor)
	}
	if next.transcript.vp.YOffset() != m.transcript.vp.YOffset() {
		t.Error("the wheel scrolled the transcript behind the pane")
	}

	model, _ = next.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if got := planShown(model.(FSModel)).scroll; got != 0 {
		t.Errorf("scroll = %d, want it back at the top", got)
	}
}

func TestPlanScrollKeys(t *testing.T) {
	m, _ := tallPlanFS(t)
	budget := planShown(m).rows()

	for _, tc := range []struct {
		key  tea.KeyPressMsg
		want int
	}{
		{tea.KeyPressMsg{Code: tea.KeyPgDown}, max(budget/2, 1)},
		{tea.KeyPressMsg{Code: tea.KeyPgUp}, 0},
		// One row of the window goes to the ↑ marker at the bottom of the plan.
		{tea.KeyPressMsg{Code: tea.KeyEnd}, len(planShown(m).lines) - budget + 1},
		{tea.KeyPressMsg{Code: tea.KeyHome}, 0},
	} {
		model, _ := m.Update(tc.key)
		m = model.(FSModel)
		if planShown(m).scroll != tc.want {
			t.Errorf("%v: scroll = %d, want %d", tc.key, planShown(m).scroll, tc.want)
		}
		if planShown(m).picker.cursor != 0 {
			t.Errorf("%v moved the option cursor", tc.key)
		}
	}
}

// From the typed row, pgup/pgdn and ctrl+home/ctrl+end still scroll the plan.
func TestPlanHomeAndEndBelongToTheFeedbackField(t *testing.T) {
	m, _ := tallPlanFS(t)
	planShown(m).picker.cursor = planFeedbackRow
	m = typePlan(t, m, "narrow it")
	planShown(m).scroll = 10

	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyHome}, {Code: tea.KeyEnd}} {
		model, _ := m.Update(key)
		next := model.(FSModel)
		if planShown(next).scroll != 10 {
			t.Errorf("%v scrolled the plan to %d instead of moving the caret", key, planShown(next).scroll)
		}
		if got := planShown(next).feedback.input.Value(); got != "narrow it" {
			t.Errorf("%v changed the typed note to %q", key, got)
		}
	}
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyHome, Mod: tea.ModCtrl})
	if got := planShown(model.(FSModel)).scroll; got != 0 {
		t.Errorf("ctrl+home from the typed row left the plan at %d", got)
	}
}

func TestPlanArrowsMoveTheOptionsNotTheScroll(t *testing.T) {
	m, _ := tallPlanFS(t)
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	next := model.(FSModel)
	if planShown(next).picker.cursor != 1 {
		t.Errorf("cursor = %d, want 1", planShown(next).picker.cursor)
	}
	if planShown(next).scroll != 0 {
		t.Errorf("an arrow scrolled the plan to %d", planShown(next).scroll)
	}
}

func TestPlanPaneWindowsALongPlan(t *testing.T) {
	m, _ := tallPlanFS(t)
	budget := planShown(m).rows()
	if len(planShown(m).lines) <= budget {
		t.Fatalf("test plan is only %d lines, not taller than the %d-line budget", len(planShown(m).lines), budget)
	}
	if view := m.View().Content; !strings.Contains(view, "↓") {
		t.Error("no more-below marker on a plan taller than the pane")
	}
	planShown(m).scroll = 10
	m.relayout()
	view := m.View().Content
	if !strings.Contains(view, "↑") || !strings.Contains(view, "↓") {
		t.Error("a mid-plan window should mark both ends")
	}
}

func TestPlanPaneHoldsItsHeightWhileScrolling(t *testing.T) {
	for _, height := range []int{24, 40, 14} {
		m, _ := tallPlanFS(t)
		m = sizedFS(t, m, 80, height)

		var optionRow int
		for _, scroll := range []int{0, 1, 7, 999} {
			planShown(m).scroll = scroll
			// Moving onto the typed row must not resize the pane either.
			planShown(m).picker.cursor = scroll % len(planOptions)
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

// A note of several lines grows the row, and the plan window gives up the rows so the frame still fits.
func TestPlanFeedbackRowGrowsWithinThePane(t *testing.T) {
	m, _ := tallPlanFS(t)
	planShown(m).picker.cursor = planFeedbackRow
	model, _ := m.Update(tea.PasteMsg{Content: "cover resume\nand the fork path\nand /clear"})
	m = model.(FSModel)
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	if len(lines) != m.height {
		t.Errorf("frame is %d lines in a %d-line terminal", len(lines), m.height)
	}
	if last := lines[len(lines)-2]; !strings.Contains(last, "ctrl+g") {
		t.Errorf("the pane ends on %q, want the ctrl+g hint", last)
	}
	for _, want := range []string{"cover resume", "and the fork path", "and /clear"} {
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, want) }) {
			t.Errorf("%q is not on screen", want)
		}
	}
}

// Once read, the title and intro scroll away and give the plan their rows.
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

// A short plan draws fewer rows than its budget, so its options sit higher than a long plan's.
func TestPlanRowAtYMatchesTheRenderedRows(t *testing.T) {
	for _, height := range []int{24, 40, 12} {
		for _, plan := range []string{"", "one short plan line"} {
			m, _ := tallPlanFS(t)
			if plan != "" {
				planShown(m).body, planShown(m).width = plan, 0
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
				got, ok := planShown(m).rowAt(wantY - m.transcript.vp.Height())
				if !ok || got != want {
					t.Errorf("height %d, plan %q: rowAt(%d) = %d,%v — row %d is drawn there", height, plan, wantY, got, ok, want)
				}
			}
		}
	}
}

// A plan queues behind earlier permission requests and ahead of later ones.
func TestFSPlansQueueWithPermissionRequests(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "plan"}}), 80, 24)
	m = beginTurn(t, m, "plan the deploy")
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "make deploy", Session: rootSessionID})
	resp := make(chan PlanDecision, 1)
	for _, msg := range []tea.Msg{
		ConfirmRequestMsg{Command: "go vet ./...", Agent: "audit", Session: "task-1", Result: make(chan ConfirmResult, 1)},
		PlanRequestMsg{Plan: "# Plan", Path: "/plans/p.md", Response: resp},
		ConfirmRequestMsg{Command: "go build ./...", Agent: "build", Session: "task-2", Result: make(chan ConfirmResult, 1)},
	} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	requireConfirm(t, m, "make deploy")

	m = fsKey(t, m, planEnter)
	requireConfirm(t, m, "go vet ./...")
	m = fsKey(t, m, planEnter)
	if planShown(m) == nil {
		t.Fatalf("the plan did not follow the request ahead of it; footer:\n%s", footerText(m))
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if d := planDecision(t, resp); d.Approved {
		t.Fatalf("esc approved the plan: %+v", d)
	}
	requireConfirm(t, m, "go build ./...")
}

// Through the hidden-tool path a resumed plan would render as an answered question with no question.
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
	// The plan's result still takes a queue slot, or every later result pairs with the wrong block.
	if read == nil || read.result != "ok" {
		t.Errorf("the following tool block did not get its own result: %+v", read)
	}
}

func TestPlanShiftTabApprovesWithTheNote(t *testing.T) {
	m, ch, _ := planFS(t)

	// With nothing typed the key is inert.
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if next := model.(FSModel); planShown(next) == nil {
		t.Fatalf("an empty field approved on shift+tab; owner = %T", next.host.owner())
	}

	planShown(m).picker.cursor = planFeedbackRow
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
	if decision.Mode != planModeAuto {
		t.Errorf("mode = %q, want %q", decision.Mode, planModeAuto)
	}
	if got := next.agent.PermissionModeString(); got != planModeAuto {
		t.Errorf("permission mode = %q, want %q", got, planModeAuto)
	}
	if !strings.Contains(ansi.Strip(next.View().Content), "also cover Modulo") {
		t.Error("the note is not in the transcript")
	}
}

// The pane caches its render, so an edit has to reach it, not just the transcript block.
func TestPlanEditRefreshesThePane(t *testing.T) {
	m, ch, _ := planFS(t)
	planShown(m).scroll = 1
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
	if planShown(next).scroll != 0 {
		t.Errorf("scroll = %d, want the rewritten plan to start at the top", planShown(next).scroll)
	}

	// And the edit is what gets approved, not the plan that was replaced.
	planShown(next).picker.cursor = 1
	if _, _ = planShown(next).choose(); !strings.Contains((<-ch).Plan, "something else entirely") {
		t.Error("the approval carried the pre-edit plan")
	}
}

// A remote plan's path is on its host, so ctrl+g opens nothing and the pane says where the file is.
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
	if cmd != nil || planShown(next).editing {
		t.Fatalf("an editor was launched on another machine's plan: cmd=%v editing=%v", cmd != nil, planShown(next).editing)
	}
	if planShown(next) == nil {
		t.Errorf("owner = %T, want the pane still waiting for an answer", next.host.owner())
	}
	if got := ansi.Strip(itemTexts(next, next.sessions[0])); strings.Contains(got, "machine hosting this session") {
		t.Errorf("the refusal was filed behind the pane too:\n%s", got)
	}
	// The pane is still live, so the plan can still be answered as it stands.
	planShown(next).picker.cursor = 1
	if _, _ = planShown(next).choose(); !strings.Contains((<-ch).Plan, "Do it.") {
		t.Error("the refused edit cost the pane its plan")
	}
}

// The agent gets the edited plan back, or it revises its own copy and saves that over the edit.
func TestPlanFeedbackCarriesAHandEdit(t *testing.T) {
	m, ch, _ := planFS(t)

	model, _ := m.Update(planEditedMsg{plan: "# Plan\n\nThe user's own wording."})
	next := model.(FSModel)
	planShown(next).picker.cursor = planFeedbackRow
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

// The session's own predicate decides, so a plan written under another machine's home folds too.
func TestPlanWriteKeepsItsOutcomeAndFoldsItsDiff(t *testing.T) {
	const remoteHome = "/home/someone-else/.local/state/pw/plans"
	args := `{"path":"` + remoteHome + `/keen-churning-pearl.md","content":"# Plan\n\n1. Guard the parse.\n"}`

	plan := &toolItem{name: "WriteFile", args: args, done: true, collapsed: true, planFile: planFileEdit("WriteFile", args, permissions.IsPlanFile)}
	if !plan.planFile {
		t.Fatal("a plan write on the session's host was not recognized as one")
	}
	// Stripped: syntax colors split the tokens, so a raw negative match would always pass.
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

	// A click must be able to unfold it, and the click path gates on canCollapse.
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

// A click aimed at what the pane just covered waits out the grace, or it approves a plan nobody read.
func TestPlanClickWaitsOutTheGrace(t *testing.T) {
	advance := holdGrace(t)

	m, ch, _ := planFS(t)
	m.mouseClicks = true
	// Not the default row, so a click that moves the cursor shows.
	y := planOptionY(t, m, planOptions[1])

	model, _ := m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	next := model.(FSModel)
	if planShown(next) == nil {
		t.Fatalf("a click inside the grace window answered the prompt; owner = %T", next.host.owner())
	}
	if planShown(next).picker.cursor != 0 {
		t.Errorf("a click inside the grace window moved the selection to row %d", planShown(next).picker.cursor+1)
	}
	select {
	case d := <-ch:
		t.Fatalf("the plan was decided inside the grace window: %+v", d)
	default:
	}

	advance(time.Second)
	if _, _ = next.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft}); !(<-ch).Approved {
		t.Error("a click after the grace window did not approve the plan")
	}
}

// Scrolling and the cursor decide nothing, so they pass the grace; esc rejects, so it waits.
func TestPlanGraceHoldsOnlyTheAnswerKeys(t *testing.T) {
	holdGrace(t)

	m, ch, _ := planFS(t)

	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	next := model.(FSModel)
	if planShown(next).picker.cursor != 1 {
		t.Errorf("the grace window swallowed a cursor move; cursor = %d", planShown(next).picker.cursor)
	}
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: tea.KeyEsc}} {
		model, _ = next.Update(key)
		next = model.(FSModel)
		if planShown(next) == nil {
			t.Fatalf("%v answered the prompt inside the grace window", key)
		}
		select {
		case d := <-ch:
			t.Fatalf("%v decided the plan inside the grace window: %+v", key, d)
		default:
		}
	}
}

// The plan is the root turn's, so from a child's window its note, outcome and ctrl+c still go to the root.
func TestPlanAnsweredOverAChildWindowActsOnTheRoot(t *testing.T) {
	// A plan that finishes while a child is viewed shows over the child.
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
		if planShown(next) == nil || next.activeID() != "task-1" {
			t.Fatalf("owner = %T over window %q, want the pane open over the child", next.host.owner(), next.activeID())
		}
		return next, ch, child
	}

	m, ch, child := planOverChild()
	planShown(m).picker.cursor = planFeedbackRow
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

	// The mode is the session's, which the main runner holds, not the child the pane covers.
	m, ch, child = planOverChild()
	m = fsKey(t, fsKey(t, m, planDigit('2')), planEnter)
	if d := <-ch; d.Mode != planModeAuto {
		t.Fatalf("decision = %+v, want row 2's approval", d)
	}
	if got := m.session(rootSessionID).agent.PermissionModeString(); got != planModeAuto {
		t.Errorf("main session's mode = %q, want %q", got, planModeAuto)
	}
	if got := child.agent.PermissionModeString(); got != "plan" {
		t.Errorf("the child the pane covered was moved to %q", got)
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

// itemTexts renders at the model's width, so an item answers with its cached render.
func itemTexts(m FSModel, s *agentSession) string {
	var out []string
	for _, item := range s.items {
		out = append(out, ansi.Strip(strings.Join(item.render(m.contentWidth()), "\n")))
	}
	return strings.Join(out, "\n")
}

func TestPlanEditToAnEmptyFileKeepsThePlan(t *testing.T) {
	m, _, _ := planFS(t)
	model, _ := m.Update(planEditedMsg{plan: "   \n"})
	next := model.(FSModel)
	if !strings.Contains(planShown(next).body, "Do it.") {
		t.Errorf("plan body = %q, want the plan the pane was showing", planShown(next).body)
	}
	if !strings.Contains(ansi.Strip(next.View().Content), "empty") {
		t.Error("the emptied file was taken silently")
	}
}

// The width has to reach the live field, or a note longer than the row never scrolls.
func TestPlanFeedbackFieldGetsItsWidth(t *testing.T) {
	m, _, _ := planFS(t)
	planShown(m).picker.cursor = planFeedbackRow
	m.relayout()
	if got := planShown(m).feedback.input.Width(); got <= 0 || got >= m.width {
		t.Errorf("feedback width = %d, want it sized to the row inside %d columns", got, m.width)
	}
}

// A paste goes to the field under the cursor, not the composer behind the pane.
func TestPlanFeedbackAcceptsAPaste(t *testing.T) {
	m, _, _ := planFS(t)
	planShown(m).picker.cursor = planFeedbackRow
	model, _ := m.Update(tea.PasteMsg{Content: "cover the resume path"})
	if got := planShown(model.(FSModel)).feedback.input.Value(); got != "cover the resume path" {
		t.Errorf("field holds %q after a paste", got)
	}
}

// The transcript block caches its render, which an edit has to drop.
func TestPlanBlockRerendersAfterAHandEdit(t *testing.T) {
	m, _, _ := planFS(t)
	m.rebuild()
	// Cache a render of the plan as it was before the edit.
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

// A GUI editor never needs the terminal, so the pane stays up, locked while the file is the answer.
func TestPlanEditInAGUIEditorKeepsThePaneUpAndLocked(t *testing.T) {
	m, ch := tallPlanFS(t)
	launched := stubPlanEditor(t, true)

	model, _ := m.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	next := model.(FSModel)
	if !planShown(next).editing {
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
	if *launched != 1 {
		t.Errorf("ctrl+g opened %d editors, want the one already waiting", *launched)
	}

	// The scroll keys stay live: reading the plan isn't answering it.
	model, _ = next.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	next = model.(FSModel)
	if planShown(next).scroll == 0 {
		t.Error("pgdown did not scroll the plan while the editor was open")
	}

	model, _ = next.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	next = model.(FSModel)
	if planShown(next).editing {
		t.Error("esc did not stop waiting for the editor")
	}
	if planShown(next) == nil {
		t.Errorf("owner = %T, want esc to give up on the editor rather than reject the plan", next.host.owner())
	}
	select {
	case d := <-ch:
		t.Fatalf("esc answered the plan: %+v", d)
	default:
	}
}

func TestPlanEditedMsgStopsTheWait(t *testing.T) {
	m, _, _ := planFS(t)
	planShown(m).editing = true
	model, _ := m.Update(planEditedMsg{plan: "# Plan\n\nRewritten by hand."})
	if planShown(model.(FSModel)).editing {
		t.Error("the pane is still waiting on an editor that returned")
	}
}

// tea.ExecProcess would take the alt screen, and the plan, down for an editor that never uses it.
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

	cmd, waiting := editPlanCmd(path, func(e planEditedMsg) tea.Msg { return e })
	if !waiting {
		t.Fatal("a GUI editor asked for the terminal")
	}
	// An ExecProcess command would answer with its own message, not run the editor.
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

// A plan waiting behind the main turn's permission prompt goes with the turn ctrl+c stops, unanswered.
func TestInterruptTakesAQueuedPlanWithIt(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "plan"}}), 80, 24)
	m = beginTurn(t, m, "plan the parser")
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "make deploy", Session: rootSessionID})
	resp := make(chan PlanDecision, 1)
	next, _ := m.Update(PlanRequestMsg{Plan: "# Plan", Response: resp})

	m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})

	if m.host.prompting() {
		t.Errorf("the interrupt left a prompt; footer:\n%s", footerText(m))
	}
	select {
	case d := <-resp:
		t.Errorf("the stopped turn's plan was answered %+v; the turn resolves it", d)
	default:
	}
}

// A clear takes the plan on screen with it, unanswered, as it does every prompt of the turn it stops.
func TestClearTakesThePlanWithIt(t *testing.T) {
	resp := make(chan PlanDecision, 1)
	m := planOnScreen(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "plan"}}), 80, 24),
		PlanRequestMsg{Plan: "# Plan", Response: resp})

	next, _ := m.Update(SessionClearedMsg{Text: "Conversation cleared. Starting fresh."})
	m = next.(FSModel)

	if m.host.prompting() {
		t.Errorf("the clear left the plan; footer:\n%s", footerText(m))
	}
	select {
	case d := <-resp:
		t.Errorf("the cleared plan was answered %+v", d)
	default:
	}
}

// Keys on the typed row are text, so a pointer never moves the cursor onto it or off it.
func TestPlanHoverLeavesTheTypedRowFocused(t *testing.T) {
	m, ch, _ := planFS(t)
	m.mouseClicks = true
	next, _ := m.Update(tea.MouseMotionMsg{Y: planOptionY(t, m, planOptions[1])})
	m = next.(FSModel)
	if got := planShown(m).picker.cursor; got != 1 {
		t.Fatalf("cursor = %d after hovering row 2", got)
	}
	next, _ = m.Update(tea.MouseMotionMsg{Y: planOptionY(t, m, planFeedbackPlaceholder)})
	m = next.(FSModel)
	if got := planShown(m).picker.cursor; got != 1 {
		t.Fatalf("cursor = %d after hovering the typed row, want it left on row 2", got)
	}

	m = fsKey(t, m, planDigit('4'))
	next, _ = m.Update(tea.MouseMotionMsg{Y: planOptionY(t, m, planOptions[0])})
	m = typePlan(t, next.(FSModel), "2fa")
	fsKey(t, m, planEnter)
	if d := planDecision(t, ch); d.Feedback != "2fa" {
		t.Errorf("decision = %+v, want the note typed after the pointer drifted", d)
	}
}

// A click puts the cursor on the typed row but sends nothing: the note is sent on Enter only.
func TestPlanClickOnTheTypedRowKeepsItsNote(t *testing.T) {
	m, ch, _ := planFS(t)
	m.mouseClicks = true
	m = fsKey(t, m, planDigit('4'))
	m = typePlan(t, m, "narrow it")
	m = fsKey(t, m, planUp)

	next, _ := m.Update(tea.MouseClickMsg{Y: planOptionY(t, m, "narrow it"), Button: tea.MouseLeft})
	m = next.(FSModel)
	select {
	case d := <-ch:
		t.Fatalf("a click on the typed row answered the plan: %+v", d)
	default:
	}
	if p := planShown(m); !p.onFeedbackRow() || p.feedback.value() != "narrow it" {
		t.Errorf("the click left row %d holding %q", p.picker.cursor+1, p.feedback.value())
	}
}

// The file in the editor is the answer being written, so a click can't approve the plan as it stood.
func TestPlanClickWaitsForTheEditor(t *testing.T) {
	stubPlanEditor(t, true)
	m, ch, _ := planFS(t)
	m.mouseClicks = true
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})

	m.Update(tea.MouseClickMsg{Y: planOptionY(t, m, planOptions[1]), Button: tea.MouseLeft})
	select {
	case d := <-ch:
		t.Fatalf("a click approved the plan while the editor held it: %+v", d)
	default:
	}
}

// The pane renders the plan for one width and keeps it through a drag, then fits the settled size.
func TestPlanPaneFitsTheSettledResize(t *testing.T) {
	m, _, _ := planFS(t)
	m = sizedFS(t, m, 60, 24)
	next, _ := m.Update(fsReflowMsg{gen: m.reflowGen})
	m = next.(FSModel)
	for line := range strings.SplitSeq(footerText(m), "\n") {
		if w := ansi.StringWidth(line); w > 60 {
			t.Fatalf("a pane line is %d columns in a 60-column terminal: %q", w, line)
		}
	}
}

// The file /plan open edited is the plan the pane would approve, so the pane takes the edit.
func TestPlanTakesAnEditFromPlanOpen(t *testing.T) {
	m, ch, _ := planFS(t)
	next, _ := m.Update(planEditedMsg{plan: "# Plan\n\nRewritten through /plan open.", opened: "/plans/p.md"})
	m = next.(FSModel)
	if recorded := m.session(rootSessionID).agent.(*stubAgent).recordedCommands; len(recorded) != 0 {
		t.Errorf("recorded %q, want the pane to take the edit", recorded)
	}
	m = fsKey(t, m, planEnter)
	if d := planDecision(t, ch); !strings.Contains(d.Plan, "Rewritten through /plan open") {
		t.Errorf("the approval carried %q, not the edit", d.Plan)
	}
}

// A pane that grows covers transcript rows rather than scrolling them, so what was in view stays put.
func TestPlanPaneCoversTheTranscriptAsItGrows(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "plan"}}), 80, 40)
	m = beginTurn(t, m, "plan the parser")
	for i := range 60 {
		next, _ := m.Update(AmbientNoticeMsg{Text: fmt.Sprintf("background step %d", i)})
		m = next.(FSModel)
	}
	m = planOnScreen(t, m, PlanRequestMsg{Plan: "# Plan\n\nDo it.", Path: "/plans/p.md"})
	m = fsKey(t, m, planDigit('4'))
	// The rows that stay above the pane once it has grown; the first is the pinned prompt.
	above := func(m FSModel) []string { return strings.Split(ansi.Strip(m.View().Content), "\n")[1:12] }
	before := above(m)

	next, _ := m.Update(tea.PasteMsg{Content: "one\ntwo\nthree"})
	if after := above(next.(FSModel)); !slices.Equal(after, before) {
		t.Errorf("the transcript scrolled as the pane grew:\n%s\nthen\n%s", strings.Join(before, "\n"), strings.Join(after, "\n"))
	}
}

// The waiting line costs a row, yet the pane still fits and its rows still take clicks.
func TestPlanCountsTheRequestsBehindIt(t *testing.T) {
	m, ch := tallPlanFS(t)
	m.mouseClicks = true
	next, _ := m.Update(ConfirmRequestMsg{Command: "go vet ./...", Agent: "audit", Session: "task-1", Result: make(chan ConfirmResult, 1)})
	m = next.(FSModel)
	if n := waitingRequests(m); n != 1 {
		t.Fatalf("the pane counts %d requests behind it, want 1; footer:\n%s", n, footerText(m))
	}
	if lines := strings.Split(ansi.Strip(m.View().Content), "\n"); len(lines) != m.height {
		t.Errorf("the frame is %d lines in a %d-line terminal", len(lines), m.height)
	}
	m.Update(tea.MouseClickMsg{Y: planOptionY(t, m, planOptions[1]), Button: tea.MouseLeft})
	if d := planDecision(t, ch); !d.Approved || d.Clear {
		t.Errorf("decision = %+v, want the clicked row 2's approval", d)
	}
}

// An editor left open on a plan already answered doesn't rewrite the plan the agent files next.
func TestPlanDropsAnEditForAPlanThatHasGone(t *testing.T) {
	var reply func(planEditedMsg) tea.Msg
	restore := editPlanCmd
	t.Cleanup(func() { editPlanCmd = restore })
	editPlanCmd = func(_ string, r func(planEditedMsg) tea.Msg) (tea.Cmd, bool) {
		reply = r
		return nil, true
	}
	m, _, _ := planFS(t)
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc}) // stop waiting on the editor
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc}) // send the plan back
	resp := make(chan PlanDecision, 1)
	m = planOnScreen(t, m, PlanRequestMsg{Plan: "# Plan\n\nRevised.", Path: "/plans/p.md", Response: resp})

	next, _ := m.Update(reply(planEditedMsg{plan: "# Plan\n\nThe first plan, edited."}))
	m = fsKey(t, next.(FSModel), planEnter)
	if d := planDecision(t, resp); !strings.Contains(d.Plan, "Revised.") {
		t.Errorf("the approval carried %q, an edit of the plan before it", d.Plan)
	}
	if strings.Contains(itemTexts(m, m.session(rootSessionID)), "Plan updated") {
		t.Error("the main transcript noted an edit for a plan that had gone")
	}
}
