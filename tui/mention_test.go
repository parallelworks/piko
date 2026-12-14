package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestLeadingMention(t *testing.T) {
	cases := []struct {
		in       string
		wantID   string
		wantRest string
		wantOk   bool
	}{
		{"@task-1 take another look", "task-1", "take another look", true},
		{"  @task-1   spaced out  ", "task-1", "spaced out", true},
		{"@task-1", "task-1", "", true},
		{"@task-1: fix it", "task-1", "fix it", true},
		{"@task-1\nsecond line", "task-1", "second line", true},
		{"look at @task-1", "", "", false},
		{"@ nothing", "", "", false},
		{"plain text", "", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		id, rest, ok := leadingMention(c.in)
		if id != c.wantID || rest != c.wantRest || ok != c.wantOk {
			t.Errorf("leadingMention(%q) = (%q, %q, %v), want (%q, %q, %v)", c.in, id, rest, ok, c.wantID, c.wantRest, c.wantOk)
		}
	}
}

func TestMatchMentions(t *testing.T) {
	targets := []mentionTarget{
		{id: "task-1", name: "Summarize Go files", agentType: "explore"},
		{id: "task-2", name: "Review auth changes", agentType: "reviewer"},
	}
	ids := func(ts []mentionTarget) []string {
		var out []string
		for _, t := range ts {
			out = append(out, t.id)
		}
		return out
	}
	cases := []struct {
		q    string
		want []string
	}{
		{"", []string{"task-1", "task-2"}},
		{"task", []string{"task-1", "task-2"}},
		{"REV", []string{"task-2"}},
		{"go files", []string{"task-1"}},
		{"nothing", nil},
		{"~/task", nil},
		{"./task", nil},
		{"..", nil},
	}
	for _, c := range cases {
		got := ids(matchMentions(targets, c.q))
		if len(got) != len(c.want) {
			t.Errorf("matchMentions(%q) = %v, want %v", c.q, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("matchMentions(%q) = %v, want %v", c.q, got, c.want)
				break
			}
		}
	}
}

func mentionModel(t *testing.T, childAgent *stubAgent, agentType string) (FSModel, *stubAgent) {
	t.Helper()
	root := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: root})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "review auth", AgentType: agentType})
	return next.(FSModel), root
}

func finishChildTask(t *testing.T, m FSModel) FSModel {
	t.Helper()
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	return next.(FSModel)
}

func collectCmdMsgs(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, collectCmdMsgs(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func startedTurn(msgs []tea.Msg) bool {
	for _, msg := range msgs {
		if _, ok := msg.(agentStartedMsg); ok {
			return true
		}
	}
	return false
}

func TestAtPickerListsAgentsBeforeFiles(t *testing.T) {
	m, root := mentionModel(t, &stubAgent{mode: "accept-edits"}, "")
	root.files = []string{"cmd/task_runner.go"}

	m.composer.textarea.SetValue("look at @task")
	m.refreshCompletions()
	if !m.atPickerActive() {
		t.Fatal("typing @task with a live child should open the @ picker")
	}
	if len(m.composer.mentionMatches) != 1 || m.composer.mentionMatches[0].id != "task-1" || !m.composer.mentionMatches[0].working {
		t.Fatalf("mention matches = %+v, want the working task-1", m.composer.mentionMatches)
	}
	if len(m.composer.fileMatches) != 1 {
		t.Fatalf("file matches = %v, want the one workspace file", m.composer.fileMatches)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.composer.textarea.Value(); got != "look at @task-1 " {
		t.Fatalf("tab inserted %q, want the subagent id", got)
	}
	if m.atPickerActive() {
		t.Fatal("the picker should close after inserting a mention")
	}

	m.composer.textarea.SetValue("look at @task")
	m.refreshCompletions()
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.composer.textarea.Value(); got != "look at @cmd/task_runner.go " {
		t.Fatalf("tab on the file row inserted %q", got)
	}
}

func TestAtPickerWithoutChildrenListsOnlyFiles(t *testing.T) {
	root := &stubAgent{mode: "accept-edits", files: []string{"cmd/task_runner.go"}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: root})
	m = sizedFS(t, m, 80, 24)
	m.composer.textarea.SetValue("@task")
	m.refreshCompletions()
	if len(m.composer.mentionMatches) != 0 || len(m.composer.fileMatches) != 1 {
		t.Fatalf("mentions=%v files=%v, want files only", m.composer.mentionMatches, m.composer.fileMatches)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := m.composer.textarea.Value(); got != "@cmd/task_runner.go " {
		t.Fatalf("enter inserted %q", got)
	}
}

// An @ inside the path, as in a directory named cache@2, is part of what the pick replaces.
func TestAtPickerReplacesAPathHoldingAnAt(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", files: []string{"cache@2/a.go"}}}), 80, 24)
	m.composer.textarea.SetValue("see @cache@2/a")
	m.refreshCompletions()
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.composer.textarea.Value(); got != "see @cache@2/a.go " {
		t.Errorf("tab inserted %q", got)
	}
}

func TestMentionRunsFollowUpTurnOnIdleChild(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "task prompt"}}}
	m, root := mentionModel(t, childAgent, "")
	m = finishChildTask(t, m)

	m.composer.textarea.SetValue("@task-1 take another look at auth.go")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)

	if m.active != 0 {
		t.Fatalf("the view switched to session %d; a mention must not leave the main window", m.active)
	}
	if got := root.directed; len(got) != 1 || got[0] != "task-1|take another look at auth.go" {
		t.Fatalf("DirectSubagent calls = %v", got)
	}
	if !startedTurn(collectCmdMsgs(cmd)) {
		t.Fatal("no follow-up turn started on the idle child")
	}
	if got := childAgent.turnPrompts; len(got) != 1 || got[0] != "take another look at auth.go" {
		t.Fatalf("child prompts = %v, want the message without the mention", got)
	}
	if len(root.turnPrompts) != 0 {
		t.Fatalf("the root ran a turn: %v", root.turnPrompts)
	}
	child := m.sessionByID["task-1"]
	if child.cancelTurn == nil {
		t.Fatal("the child has no turn in flight")
	}
	if !transcriptHas(child.items, "take another look at auth.go") {
		t.Error("the child's transcript is missing the echoed message")
	}
	if !transcriptHas(m.sessions[0].items, "sent to") {
		t.Error("the main transcript is missing the delivery line")
	}
	if m.composer.textarea.Value() != "" {
		t.Errorf("composer still holds %q", m.composer.textarea.Value())
	}
	if n := len(m.composer.inputHistory); n == 0 || m.composer.inputHistory[n-1].Text != "@task-1 take another look at auth.go" {
		t.Errorf("input history = %v, want the mention recorded", m.composer.inputHistory)
	}
	m.switchSession(1)
	requireWorking(t, m)
}

func TestMentionDirectsWorkingChild(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits"}
	m, root := mentionModel(t, childAgent, "")
	root.directDelivered = true

	m.composer.textarea.SetValue("@task-1 focus on the token refresh path")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)

	if got := root.directed; len(got) != 1 || got[0] != "task-1|focus on the token refresh path" {
		t.Fatalf("DirectSubagent calls = %v", got)
	}
	if startedTurn(collectCmdMsgs(cmd)) || len(childAgent.turnPrompts) != 0 {
		t.Fatal("a mid-task child must take direction, not a new turn")
	}
	if q := m.sessionByID["task-1"].queued; len(q) != 0 {
		t.Fatalf("direction was queued locally instead: %v", q)
	}
	if !transcriptHas(m.sessions[0].items, "direction sent to") {
		t.Error("the main transcript is missing the direction line")
	}
}

func TestMentionWaitsBehindTheChildsQueuedMessage(t *testing.T) {
	m, root := mentionModel(t, &stubAgent{mode: "accept-edits"}, "")
	root.directDelivered = true
	child := m.sessionByID["task-1"]
	child.queued = []string{"first"}
	m = submitFS(t, m, "@task-1 second")

	if got := m.sessionByID["task-1"].queued; len(root.directed) != 0 || len(got) != 2 || got[0] != "first" || got[1] != "second" {
		t.Fatalf("directed %q, queued %q; want both messages queued in order", root.directed, got)
	}
}

func TestMentionQueuesWhenChildBusyLocally(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "task prompt"}}}
	m, root := mentionModel(t, childAgent, "")

	m.composer.textarea.SetValue("@task-1 then list the callers")
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)

	if len(root.directed) != 1 {
		t.Fatalf("DirectSubagent calls = %v", root.directed)
	}
	child := m.sessionByID["task-1"]
	if got := child.queued; len(got) != 1 || got[0] != "then list the callers" {
		t.Fatalf("queued = %v, want the message held for the busy child", got)
	}
	if !transcriptHas(m.sessions[0].items, "queued for") {
		t.Error("the main transcript is missing the queued line")
	}

	next, cmd := m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)
	if !startedTurn(collectCmdMsgs(cmd)) {
		t.Fatal("the queued message did not run once the child's task ended")
	}
	if got := childAgent.turnPrompts; len(got) != 1 || got[0] != "then list the callers" {
		t.Fatalf("child prompts = %v", got)
	}
	if len(m.sessionByID["task-1"].queued) != 0 {
		t.Fatal("queued message stranded on the child")
	}
}

func TestMentionRoutesWhileRootStreams(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "task prompt"}}}
	m, root := mentionModel(t, childAgent, "")
	m = finishChildTask(t, m)
	m = beginTurn(t, m, "refactor the session store")

	m.composer.textarea.SetValue("@task-1 also check refresh tokens")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)

	if len(m.sessions[0].queued) != 0 {
		t.Fatalf("the mention queued on the root instead of routing: %v", m.sessions[0].queued)
	}
	if !startedTurn(collectCmdMsgs(cmd)) {
		t.Fatal("no turn started on the child")
	}
	if got := childAgent.turnPrompts; len(got) != 1 || got[0] != "also check refresh tokens" {
		t.Fatalf("child prompts = %v", got)
	}
	if got := root.turnPrompts; len(got) != 1 || got[0] != "refactor the session store" {
		t.Fatalf("root prompts = %v; the root's turn must be untouched", got)
	}
	requireWorking(t, m)
}

func TestMentionResolvesUniqueAgentType(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "task prompt"}}}
	m, root := mentionModel(t, childAgent, "reviewer")
	m = finishChildTask(t, m)

	m.composer.textarea.SetValue("@reviewer re-check auth.go")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)

	if got := root.directed; len(got) != 1 || got[0] != "task-1|re-check auth.go" {
		t.Fatalf("DirectSubagent calls = %v, want the reviewer child resolved by type", got)
	}
	collectCmdMsgs(cmd)
	if got := childAgent.turnPrompts; len(got) != 1 || got[0] != "re-check auth.go" {
		t.Fatalf("child prompts = %v", got)
	}
}

func TestAmbiguousAgentTypeMentionIsAnOrdinaryPrompt(t *testing.T) {
	first := &stubAgent{mode: "accept-edits"}
	second := &stubAgent{mode: "accept-edits"}
	root := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": first, "task-2": second}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: root})
	m = sizedFS(t, m, 80, 24)
	for _, id := range []string{"task-1", "task-2"} {
		next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: id, Description: "review " + id, AgentType: "reviewer"})
		m = next.(FSModel)
		next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: id, Summary: "done"})
		m = next.(FSModel)
	}

	m.composer.textarea.SetValue("@reviewer which of you found the bug")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	collectCmdMsgs(cmd)

	if len(root.directed) != 0 || len(first.turnPrompts) != 0 || len(second.turnPrompts) != 0 {
		t.Fatalf("an ambiguous type routed to a child: directed=%v", root.directed)
	}
	if got := root.turnPrompts; len(got) != 1 || got[0] != "@reviewer which of you found the bug" {
		t.Fatalf("root prompts = %v, want the message sent to the root as typed", got)
	}
}

func TestUnknownMentionIsAnOrdinaryPrompt(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits"}
	m, root := mentionModel(t, childAgent, "")
	m = finishChildTask(t, m)

	m.composer.textarea.SetValue("@nobody hello there")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	collectCmdMsgs(cmd)

	if len(root.directed) != 0 || len(childAgent.turnPrompts) != 0 {
		t.Fatalf("an unknown mention routed to a child: directed=%v", root.directed)
	}
	if got := root.turnPrompts; len(got) != 1 || got[0] != "@nobody hello there" {
		t.Fatalf("root prompts = %v", got)
	}
}

func TestBareMentionSubmitsNothing(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits"}
	m, root := mentionModel(t, childAgent, "")
	m = finishChildTask(t, m)

	m.composer.textarea.SetValue("@task-1 ")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)

	if cmd != nil || len(root.directed) != 0 || len(childAgent.turnPrompts) != 0 || len(root.turnPrompts) != 0 {
		t.Fatal("a mention with no message must send nothing")
	}
	if got := m.composer.textarea.Value(); got != "@task-1 " {
		t.Fatalf("the draft was cleared to %q", got)
	}
}

func TestMentionFromChildWindowReachesSibling(t *testing.T) {
	first := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "first task"}}}
	second := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "second task"}}}
	root := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": first, "task-2": second}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: root})
	m = sizedFS(t, m, 80, 24)
	for _, id := range []string{"task-1", "task-2"} {
		next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: id, Description: "task " + id})
		m = next.(FSModel)
		next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: id, Summary: "done"})
		m = next.(FSModel)
	}
	m.switchSession(1)

	m.composer.textarea.SetValue("@task-2 compare notes with task-1")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	collectCmdMsgs(cmd)

	if m.active != 1 {
		t.Fatalf("view moved to session %d", m.active)
	}
	if got := second.turnPrompts; len(got) != 1 || got[0] != "compare notes with task-1" {
		t.Fatalf("sibling prompts = %v", got)
	}
	if len(first.turnPrompts) != 0 {
		t.Fatalf("the viewed child ran a turn: %v", first.turnPrompts)
	}
	if !transcriptHas(m.sessionByID["task-1"].items, "sent to") {
		t.Error("the viewed child's transcript is missing the delivery line")
	}
}

func TestInputAgent(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.sessions = append(m.sessions,
		&agentSession{id: "task-1", name: "audit config", color: "blue", agent: &stubAgent{mode: "accept-edits"}},
		&agentSession{id: "task-2", name: "review auth", agentType: "reviewer", color: "green", agent: &stubAgent{mode: "accept-edits"}},
	)
	m.sessionByID["task-1"] = m.sessions[1]
	m.sessionByID["task-2"] = m.sessions[2]
	label := func(s *agentSession) string {
		if s == nil {
			return "main"
		}
		return s.id
	}
	check := func(name string, want *agentSession) {
		t.Helper()
		if got := m.inputAgent(); got != want {
			t.Errorf("%s: inputAgent = %s, want %s", name, label(got), label(want))
		}
	}

	check("root window, empty input", nil)
	m.composer.textarea.SetValue("look at @task-2 later")
	check("root window, mention not leading", nil)
	m.composer.textarea.SetValue("@task-2 take another look")
	check("root window, addressed by id", m.sessions[2])
	m.composer.textarea.SetValue("@reviewer take another look")
	check("root window, addressed by agent type", m.sessions[2])
	m.composer.textarea.SetValue("@task-9 nobody")
	check("root window, unknown mention", nil)

	m.composer.textarea.SetValue("")
	m.switchSession(1)
	check("child window", m.sessions[1])
	m.composer.textarea.SetValue("@task-2 take another look")
	check("child window, addressing another child", m.sessions[2])

	m.composer.textarea.SetValue("")
	resp := make(chan AskAnswer, 1)
	u, _ := m.Update(AskUserRequestMsg{Questions: oneQuestion("which file?"), Response: resp})
	m = answerFS(t, u.(FSModel), "config.go")
	select {
	case a := <-resp:
		if got := a.Answers[0].Text; got != "config.go" {
			t.Errorf("root question got %q, want the answer typed over the child window", got)
		}
	default:
		t.Fatal("an answer typed over a child window never reached the root's question")
	}
	if a := findAskAnswer(m.sessions[0].items); a == nil || a.lines[0].answer != "config.go" {
		t.Errorf("answer recorded on main = %+v, want config.go", a)
	}
}
