package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

var errNoEditorForTest = errors.New("no editor found; set $EDITOR to edit the plan")

func planCommandModel(t *testing.T, agent *stubAgent) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	return sizedFS(t, m, 80, 24)
}

// runPlan submits /plan and delivers the answer the session sends back: the
// decision is the session's now, so nothing is filed until its reply arrives.
func runPlan(t *testing.T, m FSModel, args string) (FSModel, tea.Cmd) {
	t.Helper()
	updated, cmd := m.submitMessage(strings.TrimSpace("/plan " + args))
	m = updated.(FSModel)
	if cmd == nil {
		return m, nil // refused before it asked
	}
	msg, ok := cmd().(planCommandResultMsg)
	if !ok {
		t.Fatalf("/plan %q returned %T, want the session's answer", args, msg)
	}
	next, cmd := m.Update(msg)
	return next.(FSModel), cmd
}

func stubEditorExit(t *testing.T, plan string, err error) {
	t.Helper()
	restore := editPlanCmd
	t.Cleanup(func() { editPlanCmd = restore })
	editPlanCmd = func(_ string, reply func(planEditedMsg) tea.Msg) (tea.Cmd, bool) {
		return func() tea.Msg { return reply(planEditedMsg{plan: plan, err: err}) }, false
	}
}

func lastPlanItem(m FSModel) *planItem {
	var found *planItem
	for _, it := range m.cur().items {
		if p, ok := it.(*planItem); ok {
			found = p
		}
	}
	return found
}

// planRecordShape names the items a /plan answer filed, in order, so the record's
// layout is asserted rather than just the presence of its parts.
func planRecordShape(s *agentSession, from int) []string {
	var out []string
	for _, it := range s.items[from:] {
		switch v := it.(type) {
		case *userItem:
			out = append(out, "user:"+v.text)
		case *noticeItem:
			out = append(out, "notice:"+ansi.Strip(v.text))
		case *commandAnswerItem:
			out = append(out, "answer:"+ansi.Strip(v.text))
		case *planItem:
			out = append(out, "plan")
		default:
			out = append(out, "other")
		}
	}
	return out
}

// The switch is its own answer, so the session says nothing and this files
// nothing: the status line carries the mode, as it does for the shift+tab that
// lands in the same place.
func TestPlanQuietFilesNothing(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", planResult: PlanResult{Action: PlanQuiet}}
	m := planCommandModel(t, agent)
	before := len(m.cur().items)
	m, _ = runPlan(t, m, "")

	if !slices.Equal(agent.planArgs, []string{""}) {
		t.Errorf("session asked with %q, want one bare /plan", agent.planArgs)
	}
	if got := len(m.cur().items); got != before {
		t.Errorf("/plan added %d transcript items, want none", got-before)
	}
}

// The plan being returned to is put in front of the user rather than left for
// them to scroll for. The record is the session's to file, so this window must
// not file a second one.
func TestPlanAnswerShowsThePlanUnderTheInvocation(t *testing.T) {
	agent := &stubAgent{mode: "plan", planResult: PlanResult{
		Action: PlanShow,
		Body:   "# Plan\n\nGuard the parse.",
		Path:   "/home/dev/.local/state/pw/plans/guard-the-parse-keen-pearl.md",
	}}
	m := planCommandModel(t, agent)
	before := len(m.cur().items)
	m, _ = runPlan(t, m, "")

	shape := planRecordShape(m.cur(), before)
	if len(shape) != 3 || shape[0] != "user:/plan" || shape[2] != "plan" {
		t.Fatalf("plan record = %q, want the /plan row, the path, then the plan", shape)
	}
	if !strings.Contains(shape[1], "guard-the-parse-keen-pearl.md") {
		t.Errorf("caption = %q, want the plan file", shape[1])
	}
	if plan := lastPlanItem(m); plan == nil || plan.plan != agent.planResult.Body {
		t.Error("the plan block does not hold the saved plan")
	}
	if len(agent.recordedCommands) != 0 {
		t.Errorf("filed %q on top of the session's own record", agent.recordedCommands)
	}
}

// Prose the session owns is rendered as it sent it; only the line naming a plan
// file is composed here, because that one wraps to the window.
func TestPlanAnswerRendersWhatTheSessionSaid(t *testing.T) {
	agent := &stubAgent{mode: "plan", planResult: PlanResult{
		Action: PlanAnswer,
		Output: "Already in plan mode. No plan written yet.",
	}}
	m := planCommandModel(t, agent)
	before := len(m.cur().items)
	m, _ = runPlan(t, m, "")

	want := []string{"user:/plan", "answer:Already in plan mode. No plan written yet."}
	if got := planRecordShape(m.cur(), before); !slices.Equal(got, want) {
		t.Errorf("plan record = %q, want %q", got, want)
	}
}

// /plan <description> is one step, not two: the session takes plan mode and this
// sends the request as the turn it is, which is also what names the plan file.
func TestPlanCommandWithARequestStartsPlanning(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", planResult: PlanResult{Action: PlanTurn}}
	m := planCommandModel(t, agent)
	m, cmd := runPlan(t, m, "add a Subtract function to demo.go")

	if cmd == nil {
		t.Error("/plan <request> started no turn")
	}
	if !m.cur().turnInFlight() {
		t.Error("/plan <request> left the session idle")
	}
	if !slices.Equal(agent.planArgs, []string{"add a Subtract function to demo.go"}) {
		t.Errorf("session asked with %q, want the request", agent.planArgs)
	}
	var echoed bool
	for _, it := range m.cur().items {
		if u, ok := it.(*userItem); ok && strings.Contains(u.text, "add a Subtract function") {
			echoed = true
		}
	}
	if !echoed {
		t.Error("/plan <request> did not echo the request")
	}
}

// The answer travels back over the wire, so the window on screen when it lands
// need not be the one that asked. The plan is the session's either way.
func TestPlanAnswerFilesToTheRootWindow(t *testing.T) {
	agent := &stubAgent{mode: "plan", planResult: PlanResult{Action: PlanShow, Body: "# Plan", Path: "/plans/p.md"}}
	m := planCommandModel(t, agent)
	updated, cmd := m.submitMessage("/plan")
	m = updated.(FSModel)
	child := &agentSession{id: "task-1", name: "audit config", agent: &stubAgent{mode: "plan"}, activity: "idle"}
	m.sessions = append(m.sessions, child)
	m.sessionByID[child.id] = child
	m.switchSession(1)

	next, _ := m.Update(cmd().(planCommandResultMsg))
	m = next.(FSModel)

	want := []string{"user:/plan", "answer:/plans/p.md", "plan"}
	if got := planRecordShape(m.sessions[0], 0); !slices.Equal(got, want) {
		t.Errorf("main transcript = %q, want %q", got, want)
	}
	if got := planRecordShape(child, 0); len(got) != 0 {
		t.Errorf("the child window was given the session's plan: %q", got)
	}
}

// The answer comes back over the wire, so a turn another window started can be
// streaming when it lands. Filing the record behind an open block would draw it
// above the response it interrupted.
func TestPlanAnswerClosesAStreamingBlockFirst(t *testing.T) {
	agent := &stubAgent{mode: "plan", planResult: PlanResult{Action: PlanShow, Body: "# Plan", Path: "/plans/p.md"}}
	m := planCommandModel(t, agent)
	updated, cmd := m.submitMessage("/plan")
	m = updated.(FSModel)
	root := m.sessions[0]
	streamed := &assistantItem{model: "me:test/model", raw: "a peer's turn is mid-sentence", streaming: true}
	root.items = append(root.items, streamed)
	root.streaming = streamed

	next, _ := m.Update(cmd().(planCommandResultMsg))
	m = next.(FSModel)

	if root.streaming != nil || streamed.streaming {
		t.Error("the record was filed behind a block still open, so it draws above the response")
	}
	want := []string{"other", "user:/plan", "answer:/plans/p.md", "plan"}
	if got := planRecordShape(root, 0); !slices.Equal(got, want) {
		t.Errorf("transcript = %q, want the streamed text then the record", got)
	}
}

// A turn the main conversation owes is not started in whichever window happens
// to be on screen when the answer arrives.
func TestPlanTurnReturnsToTheMainWindow(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", planResult: PlanResult{Action: PlanTurn}}
	m := planCommandModel(t, agent)
	updated, cmd := m.submitMessage("/plan add a Subtract function")
	m = updated.(FSModel)
	child := &agentSession{id: "task-1", name: "audit config", agent: &stubAgent{mode: "plan"}, activity: "idle"}
	m.sessions = append(m.sessions, child)
	m.sessionByID[child.id] = child
	m.switchSession(1)

	next, _ := m.Update(cmd().(planCommandResultMsg))
	m = next.(FSModel)

	if m.cur() != m.sessions[0] {
		t.Error("the planning turn started in a window the main session does not own")
	}
	if !m.sessions[0].turnInFlight() {
		t.Error("the main session is idle after /plan <request>")
	}
	if child.turnInFlight() {
		t.Error("the child window was made to start the session's planning turn")
	}
}

// A prompt is the session's, not the window's: the planning turn starting under
// one, from either window, leaves it on screen and answerable.
func TestConfirmStaysUpWhenAPlanTurnStarts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		viewChild bool
	}{
		{"child viewed", true},
		{"root viewed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &stubAgent{mode: "accept-edits", planResult: PlanResult{Action: PlanTurn}}
			m := planCommandModel(t, agent)
			updated, cmd := m.submitMessage("/plan add a Subtract function")
			m = updated.(FSModel)
			child := &agentSession{id: "task-1", name: "audit config", agent: &stubAgent{mode: "accept-edits"}, activity: "idle"}
			m.sessions = append(m.sessions, child)
			m.sessionByID[child.id] = child
			if tc.viewChild {
				m.switchSession(1)
			}
			resp := make(chan ConfirmResult, 1)
			next, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf build", Agent: "audit config", Session: "task-1", Result: resp, Done: make(chan struct{})})
			m = next.(FSModel)
			requireConfirm(t, m, "rm -rf build")

			next, _ = m.Update(cmd().(planCommandResultMsg))
			m = next.(FSModel)

			requireConfirm(t, m, "rm -rf build")
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
			select {
			case r := <-resp:
				if !r.Allowed {
					t.Errorf("the prompt answered %+v, want the approval typed", r)
				}
			default:
				t.Fatal("the prompt took the key but answered nothing")
			}
			requireWorking(t, m)
		})
	}
}

// Every form moves the session's mode, and Engine.SetMode on a child sets that
// child's ceiling instead — so from a child's window all of them refuse rather
// than narrow the subagent, without asking the session at all.
func TestPlanCommandRefusesFromAChildWindow(t *testing.T) {
	for _, args := range []string{"", "open", "add a Subtract function"} {
		t.Run("/plan "+args, func(t *testing.T) {
			agent := &stubAgent{mode: "accept-edits"}
			m := planCommandModel(t, agent)
			childAgent := &stubAgent{mode: "accept-edits"}
			child := &agentSession{id: "task-1", name: "audit config", agent: childAgent, activity: "idle"}
			m.sessions = append(m.sessions, child)
			m.sessionByID["task-1"] = child
			m.switchSession(1)

			m, cmd := runPlan(t, m, args)
			if cmd != nil || len(agent.planArgs) != 0 || len(childAgent.planArgs) != 0 {
				t.Error("/plan from a child window asked the session anyway")
			}
			if m.cur().turnInFlight() {
				t.Error("/plan from a child window started work anyway")
			}
			// An editor the plan was handed to files it when it exits.
			m.Update(planEditedMsg{})
			if len(agent.recordedCommands) != 0 {
				t.Errorf("/plan from a child window handed the plan to an editor: %q", agent.recordedCommands)
			}
			want := []string{"user:" + slashInvocationText("plan", args), "answer:" + planFromChildHint}
			if got := planRecordShape(m.cur(), 0); !slices.Equal(got, want) {
				t.Errorf("plan record = %q, want %q", got, want)
			}
		})
	}
}

// The row lands when the editor launches and the outcome when it exits, so the
// two arrive as one record. The plan itself is not reprinted: the file is the
// record, and a bare /plan shows it on demand.
func TestPlanOpenReportsTheEditor(t *testing.T) {
	agent := &stubAgent{mode: "plan", planResult: PlanResult{Action: PlanOpen, Body: "# Plan\n\nOld.", Path: "/plans/p.md"}}
	m := planCommandModel(t, agent)
	before := len(m.cur().items)
	stubEditorExit(t, "# Plan\n\nNew.", nil)
	m, cmd := runPlan(t, m, "open")
	if cmd == nil {
		t.Fatal("/plan open did not hand the file over")
	}
	if got := planRecordShape(m.cur(), before); !slices.Equal(got, []string{"user:/plan open"}) {
		t.Fatalf("record while the editor is open = %q, want the invocation alone", got)
	}

	edited, _ := m.Update(cmd())
	m = edited.(FSModel)
	want := []string{"user:/plan open", "answer:Opened plan in editor: /plans/p.md"}
	if got := planRecordShape(m.cur(), before); !slices.Equal(got, want) {
		t.Errorf("plan record = %q, want %q", got, want)
	}
	// Only this window knows the editor exited, so this record is the client's.
	if !slices.Equal(agent.recordedCommands, []string{"plan open => /plans/p.md"}) {
		t.Errorf("recorded %q, want the opened plan path", agent.recordedCommands)
	}
	if planShown(m) != nil {
		t.Error("/plan open must not open the approval pane")
	}
}

// The path resolves on this machine too, so opening it would edit a different
// file. Say where the plan actually is instead.
func TestPlanOpenRefusesWhenTheSessionIsHostedElsewhere(t *testing.T) {
	agent := &stubAgent{
		mode:       "plan",
		remote:     true,
		planResult: PlanResult{Action: PlanOpen, Body: "# Plan", Path: "/home/dev/.local/state/pw/plans/p.md"},
	}
	m := planCommandModel(t, agent)
	before := len(m.cur().items)
	m, cmd := runPlan(t, m, "open")

	if cmd != nil {
		t.Fatal("an editor was launched on another machine's plan")
	}
	shape := planRecordShape(m.cur(), before)
	if len(shape) != 2 || shape[0] != "user:/plan open" || !strings.Contains(shape[1], "machine hosting this session") {
		t.Errorf("plan record = %q, want the invocation and where the file lives", shape)
	}
	if len(agent.recordedCommands) != 0 {
		t.Errorf("recorded %q for an edit that never happened", agent.recordedCommands)
	}
}

// A refused or failed route is reported under the invocation, not swallowed into
// a window that looks like it did nothing.
func TestPlanCommandFilesTheSessionsError(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", planErr: errors.New("session is mid-turn; retry once it settles")}
	m := planCommandModel(t, agent)
	before := len(m.cur().items)
	m, _ = runPlan(t, m, "")

	want := []string{"user:/plan", "answer:Error: session is mid-turn; retry once it settles"}
	if got := planRecordShape(m.cur(), before); !slices.Equal(got, want) {
		t.Errorf("plan record = %q, want %q", got, want)
	}
}

// A resumed session rebuilds the record from the plan the session read for it,
// so the plan comes back as the file now reads rather than as a copy saved
// beside it. A record with no plan behind it, deleted or handed to an editor,
// leaves the invocation and its path, which is the truth of it.
func TestPlanViewRehydratesFromTheSessionsRead(t *testing.T) {
	const path = "/home/dev/.local/state/pw/plans/guard-the-parse-keen-pearl.md"
	items := buildTranscriptItems([]HistoryItem{
		{Kind: "plan_view", ToolName: "/plan", Text: path, PlanBody: "# Plan\n\nEdited on disk."},
		{Kind: "plan_view", ToolName: "/plan open", Text: path},
	}, "me:test/model", "dev", 80, "", nil)

	var got []string
	for _, it := range items {
		switch v := it.(type) {
		case *userItem:
			got = append(got, "user:"+v.text)
		case *commandAnswerItem:
			got = append(got, "answer:"+ansi.Strip(v.text))
		case *planItem:
			got = append(got, "plan:"+v.plan)
		}
	}
	want := []string{
		"user:/plan",
		"answer:" + planPathHint(path, 80-commandAnswerIndent),
		"plan:# Plan\n\nEdited on disk.",
		// `open` handed the file over rather than showing it, so it rebuilds as the
		// handoff it was; only the one that showed the plan brings the box back.
		"user:/plan open",
		"answer:Opened plan in editor: " + planPathHint(path, 80-commandAnswerIndent-len("Opened plan in editor: ")),
	}
	if !slices.Equal(got, want) {
		t.Errorf("rehydrated record =\n%q\nwant\n%q", got, want)
	}
}

// An edit that arrives with no /plan open behind it is the approval pane's, or
// nobody's; either way this path must not answer for it.
func TestPlanEditIgnoredWithoutAnOpenCommand(t *testing.T) {
	m := planCommandModel(t, &stubAgent{mode: "plan"})
	before := len(m.cur().items)
	edited, _ := m.Update(planEditedMsg{plan: "# Plan\n\nStray."})
	m = edited.(FSModel)

	if got := planRecordShape(m.cur(), before); len(got) != 0 {
		t.Errorf("a stray plan edit filed %q, want nothing", got)
	}
}

// renderItemLines puts a blank line between blocks. Between a command and its own
// answer that gap reads as a reply that never came, so the answer attaches upward
// and the separator is dropped.
func TestPlanAnswerAttachesToItsInvocation(t *testing.T) {
	lines, owners := renderItemLines([]transcriptItem{
		&userItem{text: "/plan", who: "dev"},
		&commandAnswerItem{text: "Already in plan mode. No plan written yet.", style: dimStyle},
	}, 80)

	for i, owner := range owners {
		if owner == -1 {
			t.Fatalf("line %d is a separator, so the answer detached from the invocation:\n%q", i, lines)
		}
	}
}

// A GUI editor's failure carries its stderr, newlines and all, and a /goal answer
// is long enough to wrap. An item that draws more lines than it returns drifts
// repaintItem's accounting, so every entry has to be exactly one display line.
func TestCommandAnswerItemReturnsOneEntryPerLine(t *testing.T) {
	item := &commandAnswerItem{text: "Error: exec: \"code\": failed\nusage: code [options]\n  --wait", style: errorStyle}

	lines := item.render(40)
	for i, line := range lines {
		if strings.Contains(line, "\n") {
			t.Errorf("entry %d holds a newline: %q", i, ansi.Strip(line))
		}
	}
	joined := ansi.Strip(strings.Join(lines, " "))
	if !strings.Contains(joined, "usage: code [options]") {
		t.Errorf("wrapping dropped the message: %q", joined)
	}
	if !strings.HasPrefix(ansi.Strip(lines[0]), "    ⎿ ") {
		t.Errorf("the answer is not gutter-marked: %q", ansi.Strip(lines[0]))
	}
}

func TestPlanOpenReportsAnEditorFailure(t *testing.T) {
	agent := &stubAgent{mode: "plan", planResult: PlanResult{Action: PlanOpen, Body: "# Plan", Path: "/plans/p.md"}}
	m := planCommandModel(t, agent)
	before := len(m.cur().items)
	stubEditorExit(t, "", errNoEditorForTest)
	m, cmd := runPlan(t, m, "open")

	edited, _ := m.Update(cmd())
	m = edited.(FSModel)
	want := []string{"user:/plan open", "answer:Error: " + errNoEditorForTest.Error()}
	if got := planRecordShape(m.cur(), before); !slices.Equal(got, want) {
		t.Errorf("plan record = %q, want %q", got, want)
	}
}

// A /plan turn landing while a prompt waits on an allocation queues instead of replacing it.
func TestPlanTurnQueuesBehindAPromptWaitingOnAnAllocation(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", planResult: PlanResult{Action: PlanTurn}}
	u, _ := deferredTurnFS(t, stub, "audit the config loader").Update(prodAllocation)
	m := u.(FSModel)

	next, _ := m.Update(planCommandResultMsg{args: "add a Subtract function", result: PlanResult{Action: PlanTurn}})
	m = next.(FSModel)
	requireSurface[*allocationPickerSurface](t, m)
	if q := m.cur().queued; !slices.Equal(q, []string{"add a Subtract function"}) {
		t.Fatalf("queued = %v, want the planning request behind the waiting prompt", q)
	}

	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = deliverStart(t, next.(FSModel), cmd)
	if !slices.Equal(stub.turnPrompts, []string{"audit the config loader"}) {
		t.Fatalf("turn prompts = %v, want the prompt that waited on the allocation", stub.turnPrompts)
	}
	next, _ = m.Update(agentTurnDoneMsg{Session: rootSessionID, Content: "done", Iterations: 1})
	m = next.(FSModel)
	if len(m.cur().queued) != 0 || m.pendingPrompt.text != "add a Subtract function" {
		t.Errorf("queued %v, waiting %q; want the planning request run next", m.cur().queued, m.pendingPrompt.text)
	}
}
