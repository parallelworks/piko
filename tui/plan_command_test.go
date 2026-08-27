package tui

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

var errNoEditorForTest = errors.New("no editor found; set $EDITOR to edit the plan")

func planCommandModel(t *testing.T, agent *stubAgent) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	return sizedFS(t, m, 80, 24)
}

func runPlan(t *testing.T, m FSModel, args string) FSModel {
	t.Helper()
	updated, _ := m.submitMessage("/plan " + args)
	return updated.(FSModel)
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
func planRecordShape(m FSModel, from int) []string {
	var out []string
	for _, it := range m.cur().items[from:] {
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

// Switching is the command's headline job, from every mode that is not already
// plan, and on its own it files nothing: the status line carries the mode, as it
// does for the shift+tab that lands in the same place.
func TestPlanCommandEntersPlanModeFromEveryOtherMode(t *testing.T) {
	for _, mode := range []string{"read-only", "accept-edits", "bypass-permissions"} {
		t.Run(mode, func(t *testing.T) {
			agent := &stubAgent{mode: mode}
			m := planCommandModel(t, agent)
			before := len(m.cur().items)
			m = runPlan(t, m, "")

			if agent.mode != "plan" {
				t.Errorf("mode after /plan from %s = %q, want plan", mode, agent.mode)
			}
			if got := len(m.cur().items); got != before {
				t.Errorf("/plan added %d transcript items, want none", got-before)
			}
		})
	}
}

// Going back to planning does both: the mode changes, and the plan being returned
// to is put in front of the user rather than left for them to scroll for. The
// record is shared with the conversation, which is what carries it into the
// session file — the path only, so nothing goes stale and one line is the cost.
func TestPlanCommandSwitchesAndShowsTheSavedPlan(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", planBody: "# Plan\n\nGuard the parse.", planPath: "/plans/p.md"}
	m := planCommandModel(t, agent)
	before := len(m.cur().items)
	m = runPlan(t, m, "")

	if agent.mode != "plan" {
		t.Errorf("mode after /plan with a saved plan = %q, want plan", agent.mode)
	}
	shape := planRecordShape(m, before)
	if len(shape) != 3 || shape[0] != "user:/plan" || shape[2] != "plan" {
		t.Fatalf("plan record = %q, want the /plan row, the path, then the plan", shape)
	}
	if plan := lastPlanItem(m); plan == nil || plan.plan != agent.planBody {
		t.Error("the plan block does not hold the saved plan")
	}
	if !slices.Equal(agent.recordedCommands, []string{"plan  => /plans/p.md"}) {
		t.Errorf("recorded %q, want the plan path alone", agent.recordedCommands)
	}
}

// A resumed session rebuilds the record from the file the record names, so the
// plan comes back as it now reads rather than as a copy saved beside it.
func TestPlanViewRehydratesFromThePlanFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans", "guard-the-parse-keen-pearl.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# Plan\n\nEdited on disk.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	items := buildTranscriptItems([]HistoryItem{
		{Kind: "plan_view", ToolName: "/plan", Text: path},
		{Kind: "plan_view", ToolName: "/plan open", Text: path},
	}, "me:test/model", "dev", 80, "", "")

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

// A plan deleted between sessions leaves the invocation and its path, which is
// the truth of it — not a stale box and not a crash.
func TestPlanViewRehydratesWithoutTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans", "gone.md")
	items := buildTranscriptItems([]HistoryItem{{Kind: "plan_view", ToolName: "/plan", Text: path}},
		"me:test/model", "dev", 80, "", "")

	for _, it := range items {
		if _, ok := it.(*planItem); ok {
			t.Fatal("rebuilt a plan block from a file that is gone")
		}
	}
	if len(items) != 2 {
		t.Errorf("rehydrated %d items, want the invocation and its path", len(items))
	}
}

// In plan mode there is nothing to switch, so /plan answers the other question —
// filed under the invocation that asked it, with the path as the record's caption.
func TestPlanCommandShowsTheSavedPlanInPlanMode(t *testing.T) {
	agent := &stubAgent{
		mode:     "plan",
		planBody: "# Plan\n\n1. Guard the parse.",
		planPath: "/home/dev/.local/state/pw/plans/guard-the-parse-keen-pearl.md",
	}
	m := planCommandModel(t, agent)
	before := len(m.cur().items)
	m = runPlan(t, m, "")

	if agent.mode != "plan" {
		t.Errorf("mode after viewing a plan = %q, want it unchanged", agent.mode)
	}
	shape := planRecordShape(m, before)
	if len(shape) != 3 || shape[0] != "user:/plan" || shape[2] != "plan" {
		t.Fatalf("plan record = %q, want the /plan row, the path, then the plan", shape)
	}
	if !strings.Contains(shape[1], "guard-the-parse-keen-pearl.md") {
		t.Errorf("caption = %q, want the plan file", shape[1])
	}
	if plan := lastPlanItem(m); plan == nil || plan.plan != agent.planBody {
		t.Error("the plan block does not hold the saved plan")
	}
}

func TestPlanCommandInPlanModeWithNothingPlanned(t *testing.T) {
	m := planCommandModel(t, &stubAgent{mode: "plan"})
	before := len(m.cur().items)
	m = runPlan(t, m, "")

	want := []string{"user:/plan", "answer:Already in plan mode. No plan written yet."}
	if got := planRecordShape(m, before); !slices.Equal(got, want) {
		t.Errorf("plan record = %q, want %q", got, want)
	}
}

// /plan <description> is one step, not two: it enters plan mode and starts
// planning, which is also what names the plan file.
func TestPlanCommandWithARequestStartsPlanning(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := planCommandModel(t, agent)
	updated, cmd := m.submitMessage("/plan add a Subtract function to demo.go")
	m = updated.(FSModel)

	if agent.mode != "plan" {
		t.Errorf("mode after /plan <request> = %q, want plan", agent.mode)
	}
	if cmd == nil {
		t.Error("/plan <request> started no turn")
	}
	if !m.cur().turnInFlight() {
		t.Error("/plan <request> left the session idle")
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

// Every form moves the session's mode, and Engine.SetMode on a child sets that
// child's ceiling instead — so from a child's window all of them refuse rather
// than narrow the subagent.
func TestPlanCommandRefusesFromAChildWindow(t *testing.T) {
	for _, args := range []string{"", "open", "add a Subtract function"} {
		t.Run("/plan "+args, func(t *testing.T) {
			agent := &stubAgent{mode: "accept-edits", planBody: "# Plan", planPath: "/plans/p.md"}
			m := planCommandModel(t, agent)
			childAgent := &stubAgent{mode: "accept-edits"}
			child := &agentSession{id: "task-1", name: "audit config", agent: childAgent, activity: "idle"}
			m.sessions = append(m.sessions, child)
			m.sessionByID["task-1"] = child
			m.switchSession(1)

			m = runPlan(t, m, args)
			if agent.mode != "accept-edits" || childAgent.mode != "accept-edits" {
				t.Errorf("modes after /plan from a child = root %q, child %q, want both unchanged",
					agent.mode, childAgent.mode)
			}
			if m.cur().turnInFlight() || m.planOpening != "" {
				t.Error("/plan from a child window started work anyway")
			}
			want := []string{"user:" + slashInvocationText("plan", args), "answer:" + planFromChildHint}
			if got := planRecordShape(m, 0); !slices.Equal(got, want) {
				t.Errorf("plan record = %q, want %q", got, want)
			}
		})
	}
}

// /plan open answers rather than launching an editor on a file that does not
// exist, and only claims plan mode where the command found the session already
// there rather than having just moved it.
func TestPlanOpenWithoutAPlanSaysSo(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{
		{"plan", "Already in plan mode. No plan written yet."},
		{"accept-edits", "No plan written yet."},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			agent := &stubAgent{mode: tc.mode}
			m := planCommandModel(t, agent)
			before := len(m.cur().items)
			updated, cmd := m.submitMessage("/plan open")
			m = updated.(FSModel)

			if cmd != nil {
				t.Error("/plan open launched an editor with no plan file")
			}
			if agent.mode != "plan" {
				t.Errorf("mode after /plan open = %q, want plan", agent.mode)
			}
			if m.planOpening != "" {
				t.Errorf("planOpening = %q, want empty", m.planOpening)
			}
			want := []string{"user:/plan open", "answer:" + tc.want}
			if got := planRecordShape(m, before); !slices.Equal(got, want) {
				t.Errorf("plan record = %q, want %q", got, want)
			}
		})
	}
}

// The row lands when the editor launches and the outcome when it exits, so the
// two arrive as one record. The plan itself is not reprinted: the file is the
// record, and a bare /plan shows it on demand.
func TestPlanOpenReportsTheEditor(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", planBody: "# Plan\n\nOld.", planPath: "/plans/p.md"}
	m := planCommandModel(t, agent)
	before := len(m.cur().items)
	updated, cmd := m.submitMessage("/plan open")
	m = updated.(FSModel)
	if cmd == nil || m.planOpening != "/plans/p.md" {
		t.Fatalf("/plan open did not hand the file over: cmd=%v planOpening=%q", cmd != nil, m.planOpening)
	}
	if agent.mode != "plan" {
		t.Errorf("mode after /plan open = %q, want plan", agent.mode)
	}
	if got := planRecordShape(m, before); !slices.Equal(got, []string{"user:/plan open"}) {
		t.Fatalf("record while the editor is open = %q, want the invocation alone", got)
	}

	edited, _ := m.Update(planEditedMsg{plan: "# Plan\n\nNew."})
	m = edited.(FSModel)
	if m.planOpening != "" {
		t.Errorf("planOpening = %q after the edit, want empty", m.planOpening)
	}
	want := []string{"user:/plan open", "answer:Opened plan in editor: /plans/p.md"}
	if got := planRecordShape(m, before); !slices.Equal(got, want) {
		t.Errorf("plan record = %q, want %q", got, want)
	}
	if m.state == statePlanApprove {
		t.Error("/plan open must not open the approval pane")
	}
}

// An edit that arrives with no /plan open behind it is the approval pane's, or
// nobody's; either way this path must not answer for it.
func TestPlanEditIgnoredWithoutAnOpenCommand(t *testing.T) {
	m := planCommandModel(t, &stubAgent{mode: "plan"})
	before := len(m.cur().items)
	edited, _ := m.Update(planEditedMsg{plan: "# Plan\n\nStray."})
	m = edited.(FSModel)

	if got := planRecordShape(m, before); len(got) != 0 {
		t.Errorf("a stray plan edit filed %q, want nothing", got)
	}
}

// renderItemLines puts a blank line between blocks. Between a command and its own
// answer that gap reads as a reply that never came, so the answer attaches upward
// and the separator is dropped.
func TestPlanAnswerAttachesToItsInvocation(t *testing.T) {
	lines, owners := renderItemLines([]transcriptItem{
		&userItem{text: "/plan", who: "dev"},
		&commandAnswerItem{text: planNothingYet(false), style: dimStyle},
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
	m := planCommandModel(t, &stubAgent{mode: "plan", planBody: "# Plan", planPath: "/plans/p.md"})
	before := len(m.cur().items)
	updated, _ := m.submitMessage("/plan open")
	m = updated.(FSModel)

	edited, _ := m.Update(planEditedMsg{err: errNoEditorForTest})
	m = edited.(FSModel)
	want := []string{"user:/plan open", "answer:Error: " + errNoEditorForTest.Error()}
	if got := planRecordShape(m, before); !slices.Equal(got, want) {
		t.Errorf("plan record = %q, want %q", got, want)
	}
}
