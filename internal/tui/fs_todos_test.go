package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

const threeTodos = `{"todos":[
	{"content":"Inspect the failed job","status":"completed","activeForm":"Inspecting the failed job"},
	{"content":"Reproduce the failing test","status":"in_progress","activeForm":"Reproducing the failing test"},
	{"content":"Open a PR","status":"pending","activeForm":"Opening a PR"}]}`

func TestTodosFromArgsLabelsRunningItemByActiveForm(t *testing.T) {
	rows, _ := todosFromArgs(threeTodos)
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3", len(rows))
	}
	want := []string{"Inspect the failed job", "Reproducing the failing test", "Open a PR"}
	for i, w := range want {
		if rows[i].label != w {
			t.Errorf("row %d label = %q, want %q", i, rows[i].label, w)
		}
	}
}

// An all-completed list reports nothing, which is what clears the panel.
func TestTodosFromArgsClearsWhenAllCompleted(t *testing.T) {
	args := `{"todos":[
		{"content":"A","status":"completed","activeForm":"Doing A"},
		{"content":"B","status":"completed","activeForm":"Doing B"}]}`
	if rows, _ := todosFromArgs(args); rows != nil {
		t.Errorf("got %v, want nil once every todo is completed", rows)
	}
}

func firstTodos(argsJSON string) []todoRow {
	rows, _ := todosFromArgs(argsJSON)
	return rows
}

// Unparsable args report false so a call the tool rejects cannot blank a live
// plan; a well-formed but empty list still reports true and clears it.
func TestTodosFromArgsSeparatesUnusableFromCleared(t *testing.T) {
	for _, args := range []string{"", "not json", `{"todos":"nope"}`, `{"todos":{"a":1}}`} {
		rows, ok := todosFromArgs(args)
		if ok || rows != nil {
			t.Errorf("todosFromArgs(%q) = (%v, %v), want (nil, false)", args, rows, ok)
		}
	}
	for _, args := range []string{`{}`, `{"todos":[]}`} {
		rows, ok := todosFromArgs(args)
		if !ok || rows != nil {
			t.Errorf("todosFromArgs(%q) = (%v, %v), want (nil, true)", args, rows, ok)
		}
	}
}

// A rejected call must not wipe the pinned plan.
func TestUnparsableTodoWriteLeavesPanelIntact(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: make(chan any)})
	m = started.(FSModel)

	s, _ := m.Update(agentToolStartMsg{Name: "TodoWrite", Args: threeTodos})
	m = s.(FSModel)
	s, _ = m.Update(agentToolStartMsg{Name: "TodoWrite", Args: `{"todos":"[{\"content\":\"A\"}]"}`})
	m = s.(FSModel)

	if got := ansi.Strip(m.View().Content); !strings.Contains(got, "Reproducing the failing test") {
		t.Errorf("a rejected TodoWrite blanked the pinned plan:\n%s", got)
	}
}

// todosFromHistory must distinguish "no TodoWrite here" from "the plan finished",
// or a reseeded subagent panel can never retire.
func TestTodosFromHistoryReportsCompletedPlan(t *testing.T) {
	done := `{"todos":[{"content":"A","status":"completed","activeForm":"Doing A"}]}`
	if rows, ok := todosFromHistory([]HistoryItem{
		{Kind: "tool_call", ToolName: "TodoWrite", ToolArgs: done},
	}); !ok || rows != nil {
		t.Errorf("got (%v, %v), want (nil, true) for a finished plan", rows, ok)
	}
	if rows, ok := todosFromHistory([]HistoryItem{
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"x.go"}`},
	}); ok || rows != nil {
		t.Errorf("got (%v, %v), want (nil, false) when history has no TodoWrite", rows, ok)
	}
}

// A reseed after the agent completes its plan must retire the panel, not keep
// the last in-progress rows pinned.
func TestSeedHistoryRetiresCompletedPlan(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.cur().todos = firstTodos(threeTodos)

	done := `{"todos":[{"content":"Open a PR","status":"completed","activeForm":"Opening a PR"}]}`
	m.seedHistory([]HistoryItem{{Kind: "tool_call", ToolName: "TodoWrite", ToolArgs: done}})

	if m.cur().todos != nil {
		t.Errorf("todos = %v, want nil once the replayed plan is complete", m.cur().todos)
	}
}

// A history with no TodoWrite must leave a live panel alone.
func TestSeedHistoryKeepsPanelWhenHistoryHasNoTodos(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.cur().todos = firstTodos(threeTodos)

	m.seedHistory([]HistoryItem{{Kind: "assistant", Text: "no tools here"}})

	if len(m.cur().todos) != 3 {
		t.Errorf("todos = %v, want the live plan preserved", m.cur().todos)
	}
}

func TestTodosFromArgsSanitizesLabels(t *testing.T) {
	rows, _ := todosFromArgs("{\"todos\":[{\"content\":\"drop \\u001b[2Kthis\\nline\",\"status\":\"pending\",\"activeForm\":\"x\"}]}")
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	if strings.ContainsRune(rows[0].label, 0x1b) || strings.Contains(rows[0].label, "\n") {
		t.Errorf("label %q still carries control characters", rows[0].label)
	}
}

func TestTodosFromHistoryUsesLastCall(t *testing.T) {
	rows, _ := todosFromHistory([]HistoryItem{
		{Kind: "tool_call", ToolName: "TodoWrite", ToolArgs: `{"todos":[{"content":"stale","status":"pending","activeForm":"Staling"}]}`},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"x.go"}`},
		{Kind: "tool_call", ToolName: "TodoWrite", ToolArgs: threeTodos},
	})
	if len(rows) != 3 || rows[0].label != "Inspect the failed job" {
		t.Fatalf("got %v, want the latest three-item list", rows)
	}
}

func TestTodoWindowKeepsRunningItemVisible(t *testing.T) {
	rows := make([]todoRow, 10)
	for i := range rows {
		rows[i] = todoRow{label: "task", status: "completed"}
	}
	rows[8] = todoRow{label: "running", status: "in_progress"}

	visible, hiddenDone, hiddenOther := todoWindow(rows, 3)
	if hiddenDone != 7 || hiddenOther != 0 {
		t.Errorf("hidden = %d completed / %d other, want 7 / 0", hiddenDone, hiddenOther)
	}
	if len(visible) != 3 {
		t.Fatalf("got %d visible rows, want 3", len(visible))
	}
	found := false
	for _, r := range visible {
		if r.status == "in_progress" {
			found = true
		}
	}
	if !found {
		t.Error("the in_progress row must stay in the window")
	}
}

func TestTodoWindowKeepsShortListWhole(t *testing.T) {
	rows := []todoRow{{label: "a"}, {label: "b"}}
	visible, hiddenDone, hiddenOther := todoWindow(rows, 6)
	if hiddenDone+hiddenOther != 0 || len(visible) != 2 {
		t.Errorf("got %d visible / %d hidden, want 2 / 0", len(visible), hiddenDone+hiddenOther)
	}
}

// todoPanel joins the panel's rows for the substring assertions below.
func todoPanel(m FSModel) string { return strings.Join(m.todoPanelLines(), "\n") }

func TestTodoPanelView(t *testing.T) {
	m := FSModel{width: 60, height: 24}
	m.sessions = []*agentSession{{todos: firstTodos(threeTodos)}}

	got := ansi.Strip(todoPanel(m))
	for _, want := range []string{"✔ Inspect the failed job", "■ Reproducing the failing test", "□ Open a PR"} {
		if !strings.Contains(got, want) {
			t.Errorf("panel missing %q:\n%s", want, got)
		}
	}

	m.todosHidden = true
	if len(m.todoPanelLines()) != 0 {
		t.Error("ctrl+t should hide the panel")
	}
}

// The tick must survive the completed row's strikethrough: only the label is scored.
func TestTodoPanelViewLeavesTheTickUnscored(t *testing.T) {
	m := FSModel{width: 60, height: 24}
	m.sessions = []*agentSession{{todos: firstTodos(threeTodos)}}

	got := todoPanel(m)
	tick := strings.Index(got, todoBoxDone)
	strike := strings.Index(got, "9m") // SGR 9 opens strikethrough
	if tick < 0 || strike < 0 {
		t.Fatalf("want a tick and a strikethrough run:\n%q", got)
	}
	if strike < tick {
		t.Errorf("strikethrough opens before the tick, so it scores through it:\n%q", got)
	}
}

// The gutter ties the plan to the activity line, so it only appears with one.
func TestTodoPanelViewGutterFollowsTheActivityLine(t *testing.T) {
	m := FSModel{width: 60, height: 24}
	m.sessions = []*agentSession{{todos: firstTodos(threeTodos)}}

	for _, running := range []bool{true, false} {
		if running {
			m.sessions[0].beginTurn(func() {})
		} else {
			m.sessions[0].endTurn()
		}
		got := ansi.Strip(todoPanel(m))
		if strings.Contains(got, "⎿") != running {
			t.Errorf("turn running %v: gutter present = %v, want %v:\n%s", running, !running, running, got)
		}
		if !strings.Contains(got, todoRowIndent+todoBoxRunning) {
			t.Errorf("turn running %v: markers must hold their column:\n%s", running, got)
		}
	}
}

// Elided rows are named only when they can all be accounted for as completed.
func TestTodoPanelViewSummaryNamesCompletedRows(t *testing.T) {
	done := make([]todoRow, 8)
	for i := range done {
		done[i] = todoRow{label: "task", status: "completed"}
	}
	done[7] = todoRow{label: "running", status: "in_progress"}

	mixed := make([]todoRow, 8)
	for i := range mixed {
		mixed[i] = todoRow{label: "task", status: "pending"}
	}
	mixed[1] = todoRow{label: "running", status: "in_progress"}

	for _, tc := range []struct {
		name string
		rows []todoRow
		want string
	}{
		{"all hidden rows completed", done, "… +2 completed"},
		{"a pending row is hidden too", mixed, "… +2 more"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := FSModel{width: 60, height: 40}
			m.sessions = []*agentSession{{todos: tc.rows}}
			if got := ansi.Strip(todoPanel(m)); !strings.Contains(got, tc.want) {
				t.Errorf("want %q:\n%s", tc.want, got)
			}
		})
	}
}

func TestTodoPanelViewNotesTruncation(t *testing.T) {
	rows := make([]todoRow, 12)
	for i := range rows {
		rows[i] = todoRow{label: "task", status: "pending"}
	}
	m := FSModel{width: 60, height: 40}
	m.sessions = []*agentSession{{todos: rows}}

	if got := ansi.Strip(todoPanel(m)); !strings.Contains(got, "… +6 more") {
		t.Errorf("panel should note the elided rows:\n%s", got)
	}
}

// A short terminal must not let the plan crowd out the transcript.
func TestTodoPanelViewShrinksOnShortScreens(t *testing.T) {
	rows := make([]todoRow, 12)
	for i := range rows {
		rows[i] = todoRow{label: "task", status: "pending"}
	}
	m := FSModel{width: 60, height: 10}
	m.sessions = []*agentSession{{todos: rows}}

	if got := len(m.todoPanelLines()); got > 5 {
		t.Errorf("panel used %d lines of a 10-row screen", got)
	}
}

// Pin, hide with ctrl+t, then retire once every item completes.
func TestTodoLifecycleThroughAgentEvents(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: make(chan any)})
	m = started.(FSModel)

	before := len(m.cur().items)
	s, _ := m.Update(agentToolStartMsg{Name: "TodoWrite", Args: threeTodos})
	m = s.(FSModel)
	e, _ := m.Update(agentToolEndMsg{Name: "TodoWrite", Result: "Todos have been modified successfully."})
	m = e.(FSModel)

	if len(m.cur().items) != before {
		t.Errorf("TodoWrite added %d transcript items, want 0", len(m.cur().items)-before)
	}
	view := ansi.Strip(m.View().Content)
	for _, want := range []string{"■ Reproducing the failing test", "Reproducing the failing test…", "ctrl+t to hide tasks"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "TodoWrite(") {
		t.Errorf("TodoWrite leaked a tool block:\n%s", view)
	}

	k, _ := m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	m = k.(FSModel)
	view = ansi.Strip(m.View().Content)
	if strings.Contains(view, "■ Reproducing the failing test") {
		t.Errorf("ctrl+t did not hide the panel:\n%s", view)
	}
	for _, want := range []string{"Reproducing the failing test…", "⎿ Next: Open a PR", "ctrl+t to show tasks"} {
		if !strings.Contains(view, want) {
			t.Errorf("hidden plan missing %q:\n%s", want, view)
		}
	}

	next := `{"todos":[
		{"content":"Inspect the failed job","status":"completed","activeForm":"Inspecting the failed job"},
		{"content":"Reproduce the failing test","status":"completed","activeForm":"Reproducing the failing test"},
		{"content":"Open a PR","status":"in_progress","activeForm":"Opening a PR"}]}`
	s, _ = m.Update(agentToolStartMsg{Name: "TodoWrite", Args: next})
	m = s.(FSModel)
	view = ansi.Strip(m.View().Content)
	if strings.Contains(view, "■ Opening a PR") || strings.Contains(view, "Next:") {
		t.Errorf("an updated plan should stay hidden, with no next task left:\n%s", view)
	}
	if !strings.Contains(view, "Opening a PR…") {
		t.Errorf("activity line should name the running task:\n%s", view)
	}
	k, _ = m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	m = k.(FSModel)

	done := `{"todos":[
		{"content":"Inspect the failed job","status":"completed","activeForm":"Inspecting the failed job"},
		{"content":"Reproduce the failing test","status":"completed","activeForm":"Reproducing the failing test"},
		{"content":"Open a PR","status":"completed","activeForm":"Opening a PR"}]}`
	s, _ = m.Update(agentToolStartMsg{Name: "TodoWrite", Args: done})
	m = s.(FSModel)
	if got := ansi.Strip(m.View().Content); strings.Contains(got, "Open a PR") {
		t.Errorf("panel should retire once every todo is completed:\n%s", got)
	}
}

func TestLongRunningTodoKeepsInterruptHintOnScreen(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: make(chan any)})
	m = started.(FSModel)
	long := `{"todos":[{"content":"x","status":"in_progress","activeForm":"Reproducing the failing integration test against the staging cluster config"}]}`
	s, _ := m.Update(agentToolStartMsg{Name: "TodoWrite", Args: long})
	m = s.(FSModel)
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "esc to interrupt · ctrl+t to hide tasks)") || strings.Contains(view, "...…") {
		t.Errorf("a long task should give way to the hints, with one ellipsis:\n%s", view)
	}
}

// /clear and /resume both abandon the conversation, so its plan must go with it.
func TestResetToRootSessionClearsTodos(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.cur().todos = firstTodos(threeTodos)
	m.resetToRootSession(true)
	if m.cur().todos != nil {
		t.Errorf("todos = %v, want nil after the session reset", m.cur().todos)
	}
}

func TestRenderTodoLinesIsPlain(t *testing.T) {
	lines := RenderTodoLines(threeTodos)
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3", len(lines))
	}
	for _, l := range lines {
		if l != ansi.Strip(l) {
			t.Errorf("line %q should carry no styling", l)
		}
	}
	if !strings.Contains(lines[0], "✔") || !strings.Contains(lines[2], "□") {
		t.Errorf("unexpected checkboxes: %v", lines)
	}
}
