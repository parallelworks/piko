package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// pendingFS is a model mid-turn with these steered messages waiting for the model.
func pendingFS(t *testing.T, stub *stubAgent, notes ...string) FSModel {
	t.Helper()
	m := tailFS(t, stub)
	for _, n := range notes {
		m.cur().steered = append(m.cur().steered, steeredNote{text: n, sent: n, id: n})
	}
	m.relayout()
	return m
}

func lastUserText(m FSModel) string {
	for _, it := range slices.Backward(m.cur().items) {
		if u, ok := it.(*userItem); ok {
			return u.text
		}
	}
	return ""
}

// Every window draws a steered message where the model read it, so the reply before it closes and the next one opens below.
func TestUserNoteDrawsTheMessageWhereTheModelReadIt(t *testing.T) {
	m := pendingFS(t, &stubAgent{mode: "accept-edits"}, "also the tests", "and the docs")
	u, _ := m.Update(agentStreamChunkMsg{Content: "Looking at the loader", Session: rootSessionID})
	m = u.(FSModel)

	for _, note := range []string{"also the tests", "from another window"} {
		u, _ = m.Update(agentUserNoteMsg{Content: note, Session: rootSessionID})
		m = u.(FSModel)
		if got := lastUserText(m); got != note {
			t.Fatalf("last message = %q, want %q", got, note)
		}
	}
	if want := []string{"and the docs"}; !slices.Equal(m.cur().pendingTexts(), want) {
		t.Errorf("pending = %v, want %v", m.cur().pendingTexts(), want)
	}
	u, _ = m.Update(agentStreamChunkMsg{Content: "Checking the tests", Session: rootSessionID})
	m = u.(FSModel)
	if a, ok := m.cur().items[len(m.cur().items)-1].(*assistantItem); !ok || a.raw != "Checking the tests" {
		t.Errorf("the reply after the message did not open its own block: %#v", m.cur().items[len(m.cur().items)-1])
	}
}

// The agent list takes ctrl+x as stop-all, so the send-now line hides while the list has the keys.
func TestSendNowLineHidesWhileTheAgentListHasTheKeys(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := pendingFS(t, stub, "also the tests")
	u, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "long scan", Background: true})
	m = u.(FSModel)
	contentRow(t, m, "ctrl+x ctrl+s to send now")

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if !m.switcher.focused {
		t.Fatal("↓ did not enter the agent list")
	}
	if slices.ContainsFunc(m.transcript.plainFull, func(ln string) bool { return strings.Contains(ln, "to send now") }) {
		t.Errorf("send-now line shows while the agent list has the keys:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}
}

// The line under the pending messages names the key this terminal can send, and shows only when it would do something.
func TestTailSendNowLineNamesTheKeyTheTerminalSends(t *testing.T) {
	m := pendingFS(t, &stubAgent{mode: "accept-edits"}, "also the tests")
	line := contentRow(t, m, "ctrl+x ctrl+s to send now")
	if line != contentRow(t, m, "also the tests")+1 || line > contentRow(t, m, activityHint) {
		t.Errorf("send-now line is not under the pending message and above the activity line:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}

	u, _ := m.Update(tea.KeyboardEnhancementsMsg{Flags: 1})
	m = u.(FSModel)
	m.relayout()
	contentRow(t, m, "ctrl+enter to send now")

	m.cur().steered = nil
	m.cur().queued = []string{"/compact"}
	m.relayout()
	if slices.ContainsFunc(m.transcript.plainFull, func(ln string) bool { return strings.Contains(ln, "to send now") }) {
		t.Errorf("send-now line shows with only a command waiting, which waits for the turn anyway:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}
}

// Send now sends what is typed first, then asks the daemon to stop waiting on the running call, and only for a steered message.
func TestSendNowKeysHandTheSteeredMessagesOver(t *testing.T) {
	ctrlX, ctrlS := tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl}, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl}
	cases := []struct {
		name     string
		steered  []string
		keys     []tea.KeyPressMsg
		sentNow  int
		pending  []string
		composer string
	}{
		{name: "ctrl+enter", steered: []string{"also the tests"}, keys: []tea.KeyPressMsg{{Code: tea.KeyEnter, Mod: tea.ModCtrl}}, sentNow: 1, pending: []string{"also the tests", "and the docs"}},
		{name: "ctrl+x ctrl+s", steered: []string{"also the tests"}, keys: []tea.KeyPressMsg{ctrlX, ctrlS}, sentNow: 1, pending: []string{"also the tests", "and the docs"}},
		{name: "a letter between", steered: []string{"also the tests"}, keys: []tea.KeyPressMsg{ctrlX, {Code: 'a', Text: "a"}, ctrlS}, pending: []string{"also the tests"}, composer: "and the docsa"},
		{name: "only a command waiting", keys: []tea.KeyPressMsg{{Code: tea.KeyEnter, Mod: tea.ModCtrl}}, pending: []string{"/compact"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubAgent{mode: "accept-edits", steerDelivered: true}
			m := pendingFS(t, stub, tc.steered...)
			m.composer.textarea.SetValue("and the docs")
			if tc.steered == nil {
				m.composer.textarea.SetValue("/compact")
			}
			for _, k := range tc.keys {
				m = fsKey(t, m, k)
			}
			if stub.sentNow != tc.sentNow {
				t.Errorf("send now reached the daemon %d times, want %d", stub.sentNow, tc.sentNow)
			}
			if !slices.Equal(m.cur().pendingTexts(), tc.pending) {
				t.Errorf("pending = %v, want %v", m.cur().pendingTexts(), tc.pending)
			}
			if got := m.composer.textarea.Value(); got != tc.composer {
				t.Errorf("composer = %q, want %q", got, tc.composer)
			}
		})
	}
}

// ↑ takes back every waiting message; one the model already has shows as sent once its user_note lands, and a typed draft keeps ↑ for the cursor.
func TestUpArrowTakesBackEveryWaitingMessage(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", notesTaken: []string{"and the docs"}}
	m := pendingFS(t, stub, "also the tests", "and the docs")
	m.cur().queued = []string{"/cost"}

	m.composer.textarea.SetValue("draft")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if m.cur().pendingCount() != 3 {
		t.Fatalf("↑ over a draft took back %v", stub.withdrawn)
	}

	m.composer.textarea.Reset()
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if got, want := m.composer.textarea.Value(), "also the tests\n/cost"; got != want {
		t.Errorf("composer = %q, want %q", got, want)
	}
	if want := []string{"and the docs"}; !slices.Equal(m.cur().pendingTexts(), want) || !slices.Equal(stub.withdrawn, []string{"also the tests"}) {
		t.Errorf("pending = %v, withdrawn = %v; want the note the model has to wait for its user_note", m.cur().pendingTexts(), stub.withdrawn)
	}

	u, _ := m.Update(agentUserNoteMsg{Content: "and the docs", Session: rootSessionID})
	m = u.(FSModel)
	if m.cur().pendingCount() != 0 {
		t.Errorf("still pending after its user_note: %v", m.cur().pendingTexts())
	}
	shown := 0
	for _, it := range m.cur().items {
		if u, ok := it.(*userItem); ok && u.text == "and the docs" {
			shown++
		}
	}
	if shown != 1 {
		t.Errorf("the note the model has shows %d times, want once", shown)
	}
}

// Stopping a running child hands back the input queued behind its task, as a stopped turn does.
func TestEscOnARunningChildHandsItsQueueBack(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}})
	m = sizedFS(t, m, 80, 24)
	u, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = u.(FSModel)
	m.switchSession(len(m.sessions) - 1)
	m = submitFS(t, m, "/version")

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})

	if got := m.composer.textarea.Value(); got != "/version" {
		t.Errorf("composer = %q, want the queued command back", got)
	}
	if m.cur().pendingCount() != 0 {
		t.Errorf("still pending: %v", m.cur().pendingTexts())
	}
}

// A turn can end without reading a note, past its step limit or behind a hook; the note runs next instead of waiting dimmed.
func TestTurnEndRunsANoteTheModelNeverRead(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := pendingFS(t, stub, "also the tests")

	u, _ := m.Update(agentTurnDoneMsg{Content: "done", Iterations: 1, Session: rootSessionID})
	m = u.(FSModel)

	if !slices.Equal(stub.withdrawn, []string{"also the tests"}) {
		t.Errorf("withdrawn = %v, want the note taken back from the daemon", stub.withdrawn)
	}
	requirePhase(t, m, phaseTurn)
	if got := m.cur().lastSent; got != "also the tests" {
		t.Errorf("next turn sent %q, want the unread note", got)
	}
}

// Root stopped while another window is viewed keeps what waited in root's own draft.
func TestRootStoppedWhileViewingAChildKeepsItsPendingInItsDraft(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := pendingFS(t, stub, "also the tests")
	u, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = u.(FSModel)
	m.switchSession(len(m.sessions) - 1)

	u, _ = m.Update(agentErrorMsg{Err: errors.New("interrupted"), Session: rootSessionID, Interrupted: true})
	m = u.(FSModel)

	root := m.sessions[0]
	if root.draft.text != "also the tests" || root.pendingCount() != 0 {
		t.Errorf("root draft = %q, pending = %v; want the note back in root's draft", root.draft.text, root.pendingTexts())
	}
}

// Stopping everything from the agents list hands back what waited, as stopping one session does.
func TestStopAllHandsPendingMessagesBack(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := pendingFS(t, stub, "also the tests")
	u, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "long scan", Background: true})
	m = u.(FSModel)

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if !m.switcher.focused {
		t.Fatal("↓ did not enter the agent list")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})

	if got := m.composer.textarea.Value(); got != "also the tests" || !slices.Equal(stub.withdrawn, []string{"also the tests"}) {
		t.Errorf("composer = %q, withdrawn = %v; want the note taken back into the composer", got, stub.withdrawn)
	}
}

// viewedChildFS views a running child that takes direction.
func viewedChildFS(t *testing.T) (FSModel, *stubAgent) {
	t.Helper()
	child := &stubAgent{mode: "accept-edits", steerDelivered: true}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": child}}})
	m = sizedFS(t, m, 80, 24)
	u, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = u.(FSModel)
	m.switchSession(len(m.sessions) - 1)
	return m, child
}

// A message typed into a running child waits dimmed until the child reads it, and send now hands it over there too.
func TestChildDirectionWaitsUntilTheChildReadsIt(t *testing.T) {
	m, child := viewedChildFS(t)
	m = submitFS(t, m, "skip the vendored code")

	if want := []string{"skip the vendored code"}; !slices.Equal(m.cur().pendingTexts(), want) {
		t.Fatalf("pending = %v, want %v", m.cur().pendingTexts(), want)
	}
	contentRow(t, m, "ctrl+x ctrl+s to send now")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModCtrl})
	if child.sentNow != 1 {
		t.Errorf("send now reached the child %d times, want 1", child.sentNow)
	}

	u, _ := m.Update(SubagentEventMsg{Type: "subagent_user_note", ID: "task-1", Action: "skip the vendored code"})
	m = u.(FSModel)
	if m.cur().pendingCount() != 0 {
		t.Errorf("still pending after the child read it: %v", m.cur().pendingTexts())
	}
}

// A child's task that ends without reading a message runs it next instead of leaving it dimmed.
func TestChildTaskEndQueuesAnUnreadMessage(t *testing.T) {
	m, child := viewedChildFS(t)
	m = submitFS(t, m, "skip the vendored code")

	u, _ := m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = u.(FSModel)

	if !slices.Equal(child.withdrawn, []string{"skip the vendored code"}) {
		t.Errorf("withdrawn = %v, want the unread message taken back", child.withdrawn)
	}
	if got := m.cur().lastSent; got != "skip the vendored code" {
		t.Errorf("next turn sent %q, want the unread message", got)
	}
}

// Send now moving a running task to the background makes a root stop leave it running.
func TestMovedTaskSurvivesARootStop(t *testing.T) {
	m, _ := viewedChildFS(t)
	m.switchSession(0)

	u, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = u.(FSModel)
	m.markSubagentsInterrupted(false)

	if s := m.session("task-1"); !s.background || !s.taskRunning {
		t.Errorf("background = %v, running = %v; want the moved task still running in the background", s.background, s.taskRunning)
	}
}

// A moved task reads as any background task does: its block becomes a launch where it stood, and its report has a line of its own.
func TestMovedTaskBecomesABackgroundLaunch(t *testing.T) {
	m, _ := viewedChildFS(t)
	m.switchSession(0)
	m.appendToRoot(&noticeItem{text: "after the task"})
	for _, step := range []struct {
		msg  SubagentEventMsg
		want string
	}{
		{SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true}, "1 background agent launched"},
		{SubagentEventMsg{Type: "subagent_action", ID: "task-1", Action: "Read a.go"}, "1 background agent launched"},
		{SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "1 tool use"}, "1 background agent launched"},
		{deliveredMsg("task-1", "scan", "completed", "Found 3 callers."), `Agent "scan" finished`},
	} {
		u, _ := m.Update(step.msg)
		m = u.(FSModel)
		if got := ansi.Strip(m.transcript.vp.View()); !strings.Contains(got, step.want) || strings.Contains(got, "Task(scan)") || strings.Contains(got, "Done") {
			t.Errorf("after %s the transcript = %q, want %q and no Task block", step.msg.Type, got, step.want)
		}
	}
	if got := rootTranscriptText(m); strings.Index(got, "launched") > strings.Index(got, "after the task") {
		t.Errorf("transcript = %q, want the launch where the block stood", got)
	}
}

// Send now moves parallel tasks in no fixed order, and they read as the one group a replay rebuilds either way.
func TestTasksMovedTogetherShareOneLaunch(t *testing.T) {
	for _, order := range [][]string{{"task-1", "task-2"}, {"task-2", "task-1"}} {
		m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{}, "task-2": &stubAgent{}}}})
		m = sizedFS(t, m, 80, 24)
		start := func(id string, background bool) {
			u, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: id, Description: "scan " + id, Background: background})
			m = u.(FSModel)
		}
		start("task-1", false)
		start("task-2", false)
		for _, id := range order {
			start(id, true)
		}
		var got []string
		for _, row := range lastLaunchItem(m.sessions[0].items).rows {
			got = append(got, row.description)
		}
		if want := []string{"scan task-1", "scan task-2"}; !slices.Equal(got, want) {
			t.Errorf("moved %v: launch rows = %q, want %q", order, got, want)
		}
	}
}

// A launch has nothing to open, so the blocks after a moved task keep the choices made for them.
func TestMovedTaskLeavesOtherBlocksAsTheyWereOpened(t *testing.T) {
	m, _ := viewedChildFS(t)
	m.switchSession(0)
	first, second := &toolItem{name: "EditFile", done: true}, &toolItem{name: "EditFile", done: true}
	m.appendToRoot(first)
	m.appendToRoot(second)
	m.cur().collapse.set(blockRef{ordinal: 0}, false)
	m.cur().collapse.set(blockRef{ordinal: 2}, false)

	u, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = u.(FSModel)

	if !first.collapsed || second.collapsed {
		t.Errorf("collapsed = %v, %v; want only the second block open, as it was", first.collapsed, second.collapsed)
	}
}

// A moved task has no block left, so a follow-up the turn waits on draws its own, which send now can move again.
func TestFollowUpToAMovedTaskShowsWhileItRuns(t *testing.T) {
	m, _ := viewedChildFS(t)
	m.switchSession(0)
	send := func(msg SubagentEventMsg) {
		msg.ID, msg.Description = "task-1", "scan"
		u, _ := m.Update(msg)
		m = u.(FSModel)
	}
	send(SubagentEventMsg{Type: "subagent_start", Background: true})
	send(SubagentEventMsg{Type: "subagent_end", Summary: "1 tool use"})
	m.appendToRoot(&noticeItem{text: "next turn"})

	send(SubagentEventMsg{Type: "subagent_start"})
	send(SubagentEventMsg{Type: "subagent_action", Action: "Read b.go"})
	if got := rootTranscriptText(m); !strings.Contains(got, "Task(scan)") || !strings.Contains(got, "Read b.go") {
		t.Errorf("transcript = %q, want the running follow-up in it", got)
	}
	send(SubagentEventMsg{Type: "subagent_start", Background: true})
	if got := rootTranscriptText(m); strings.Contains(got, "Task(scan)") || strings.Count(got, "1 background agent launched") != 2 {
		t.Errorf("transcript = %q, want the moved follow-up as a second launch", got)
	}
}

// A user_note names the message it reports, so another window's message with the same text leaves this window's waiting.
func TestUserNoteMatchesItsOwnMessageByID(t *testing.T) {
	m := pendingFS(t, &stubAgent{mode: "accept-edits"})
	m.cur().steered = []steeredNote{{text: "yes", sent: "yes", id: "note-2"}}

	u, _ := m.Update(agentUserNoteMsg{Content: "yes", NoteID: "note-1", Session: rootSessionID})
	m = u.(FSModel)
	if m.cur().pendingCount() != 1 {
		t.Fatal("another window's identical message cleared this window's")
	}
	u, _ = m.Update(agentUserNoteMsg{Content: "yes", NoteID: "note-2", Session: rootSessionID})
	m = u.(FSModel)
	if m.cur().pendingCount() != 0 {
		t.Errorf("still pending after its own user_note: %v", m.cur().pendingTexts())
	}
}

// Stop-all dismisses the children, so what waited on them or was typed into them comes back in main's input.
func TestStopAllCarriesChildrensMessagesToMain(t *testing.T) {
	m, child := viewedChildFS(t)
	m = submitFS(t, m, "skip the vendored code")
	m.composer.textarea.SetValue("half typed")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if !m.switcher.focused {
		t.Fatal("↓ did not enter the agent list")
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})

	if m.activeID() != rootSessionID || len(m.sessions) != 1 {
		t.Fatalf("active = %s with %d sessions, want main alone", m.activeID(), len(m.sessions))
	}
	if got, want := m.composer.textarea.Value(), "skip the vendored code\nhalf typed"; got != want {
		t.Errorf("composer = %q, want %q", got, want)
	}
	if !slices.Equal(child.withdrawn, []string{"skip the vendored code"}) {
		t.Errorf("withdrawn = %v, want the child's message taken back", child.withdrawn)
	}
}
