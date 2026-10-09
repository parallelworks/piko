package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestShellCommandParsing(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"!ls -la", "ls -la", true},
		{"! git status", "git status", true},
		{"!echo  hi", "echo  hi", true},
		{"!", "", false},
		{"!   ", "", false},
		{"hello", "", false},
		{"/help", "", false},
	}
	for _, c := range cases {
		got, ok := parseShellCmd(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("parseShellCmd(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestIsShellPrefix(t *testing.T) {
	// The UI gate trims, so leading whitespace still reads as shell mode — it must
	// agree with submitMessage, which runs the trimmed value.
	for in, want := range map[string]bool{
		"!ls":     true,
		"  !ls":   true,
		"!":       true,
		"  ":      false,
		"hello":   false,
		" hello!": false,
	} {
		if got := isShellPrefix(in); got != want {
			t.Errorf("isShellPrefix(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestBangSubmitEntersShellExec(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	m.composer.textarea.SetValue("!echo hi")
	// While typing a ! shortcut, the shell-mode hint replaces the permission line.
	// footerView renders fresh (View() would use the relayout footer cache).
	footer, _ := m.footerView()
	if !strings.Contains(footer, "shell mode") {
		t.Errorf("shell-mode hint not shown while typing !cmd:\n%s", footer)
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(FSModel)
	requirePhase(t, m, phaseShell)
	if run := m.cur().shell; run.command != "echo hi" {
		t.Errorf("shell command = %q, want %q", run.command, "echo hi")
	}
	// The submitted line is recalled from input history, ! and all.
	if len(agent.appended) != 1 || agent.appended[0] != "!echo hi" {
		t.Errorf("input history = %v, want [!echo hi]", agent.appended)
	}
}

func TestBareBangIsANoOp(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)

	updated, cmd := m.submitMessage("!")
	m = updated.(FSModel)
	// A bare ! is shell mode with an empty command: it neither runs a command nor
	// sends "!" to the model.
	requirePhase(t, m, phaseIdle)
	if cmd != nil {
		t.Errorf("bare ! should produce no command")
	}
}

func TestRunShellCmdInvokesAgent(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", shellOutput: "hi-from-shell\n"}
	s := &agentSession{agent: agent}
	run := s.beginShell("echo hi", func() {})
	msg := runShellCmd(s, t.Context(), run)().(shellResultMsg)

	if len(agent.shellRan) != 1 || agent.shellRan[0] != "echo hi" {
		t.Errorf("RunShellCommand not invoked with command: %v", agent.shellRan)
	}
	if msg.from != s || msg.run != run || msg.output != "hi-from-shell\n" {
		t.Errorf("shellResultMsg = %+v", msg)
	}
}

// A finished command's output is the turn's content: the model reacts to it at
// once instead of when the user next types.
func TestShellResultStartsTurnOnOutput(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	run := m.cur().beginShell("echo hi", func() {})

	updated, cmd := m.Update(shellResultMsg{from: m.cur(), run: run, output: "hi\n"})
	m = updated.(FSModel)
	requirePhase(t, m, phaseTurn)
	execCmds(cmd)
	if len(stub.turnPrompts) != 1 || stub.turnPrompts[0] != "" {
		t.Errorf("turn prompts = %q, want one promptless turn", stub.turnPrompts)
	}
	if _, ok := m.cur().items[len(m.cur().items)-1].(*shellOutputItem); !ok {
		t.Errorf("the turn echoed something after the output: %T", m.cur().items[len(m.cur().items)-1])
	}
}

// Interrupting the turn a `!` started hands nothing back to the composer: the
// prompt sent before the command is not what was stopped.
func TestInterruptingShellTurnRestoresNothing(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m.cur().lastSent = "refactor the parser"
	run := m.cur().beginShell("go test ./...", func() {})

	updated, _ := m.Update(shellResultMsg{from: m.cur(), run: run, output: "FAIL\n"})
	m = updated.(FSModel)
	requirePhase(t, m, phaseTurn)
	updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = updated.(FSModel)
	requirePhase(t, m, phaseIdle)
	if got := m.composer.textarea.Value(); got != "" {
		t.Errorf("interrupt restored %q into the composer, want it left empty", got)
	}
}

// Input queued while the command ran leads the turn: the queued message is the
// prompt and the output sits just before it, one turn instead of two.
func TestShellResultComposesQueuedInput(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	run := m.cur().beginShell("go test ./...", func() {})
	m.cur().queued = []string{"fix whatever failed"}

	updated, cmd := m.Update(shellResultMsg{from: m.cur(), run: run, output: "FAIL\n"})
	m = updated.(FSModel)
	execCmds(cmd)
	if len(stub.turnPrompts) != 1 || stub.turnPrompts[0] != "fix whatever failed" {
		t.Fatalf("turn prompts = %q, want the queued message as the one turn", stub.turnPrompts)
	}
	if len(m.cur().queued) != 0 {
		t.Errorf("queue not drained: %q", m.cur().queued)
	}
}

// A `!` typed in a child window records into the root conversation, so the
// child gets no turn of its own; the output waits for the next prompt as before.
func TestShellResultInChildWindowStartsNoTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)
	run := m.cur().beginShell("git status", func() {})

	updated, cmd := m.Update(shellResultMsg{from: m.cur(), run: run, output: "clean\n"})
	m = updated.(FSModel)
	execCmds(cmd)
	requirePhase(t, m, phaseIdle)
	if len(stub.turnPrompts) != 0 {
		t.Errorf("root turn started from a child window: %q", stub.turnPrompts)
	}
}

func TestStaleShellResultIgnoredAfterInterrupt(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	run := m.cur().beginShell("echo hi", func() {})
	m.cur().endShell() // interrupted before its result lands

	updated, cmd := m.Update(shellResultMsg{from: m.cur(), run: run, output: "late\n"})
	m = updated.(FSModel)
	requirePhase(t, m, phaseIdle)
	if cmd != nil {
		t.Errorf("a stale shell result should print nothing, got a command")
	}
}

// TestStaleShellResultNotMisroutedToNewCommand covers the interrupt→new-command
// race: a late result from the interrupted command must not be applied to (and
// cancel) the newer one that is now running.
func TestStaleShellResultNotMisroutedToNewCommand(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	// A second command is now running; the first was interrupted.
	first := m.cur().beginShell("echo one", func() {})
	m.cur().endShell()
	canceled := false
	m.cur().beginShell("echo two", func() { canceled = true })

	updated, _ := m.Update(shellResultMsg{from: m.cur(), run: first, output: "one\n"})
	m = updated.(FSModel)
	requirePhase(t, m, phaseShell)
	if canceled {
		t.Errorf("stale result cancelled the newer command's context")
	}
	if got := m.cur().shell.command; got != "echo two" {
		t.Errorf("shell command changed by stale result: %q", got)
	}
}

// The window can move off a `!` before it finishes; its output still belongs to the session that ran it.
func TestLateShellResultLandsOnTheSessionThatRanIt(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.composer.textarea.SetValue("!make")
	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(FSModel)
	root := m.cur()
	run := root.shell
	m.switchSession(1)

	updated, _ = m.Update(shellResultMsg{from: root, run: run, output: "built\n"})
	m = updated.(FSModel)

	if got := itemTexts(m, m.sessions[0]); !strings.Contains(got, "built") {
		t.Errorf("the output missed the main window that ran it:\n%s", got)
	}
	if got := itemTexts(m, child); strings.Contains(got, "built") {
		t.Errorf("the output landed in the window on screen:\n%s", got)
	}
	m.switchSession(0)
	requirePhase(t, m, phaseIdle)
}

// A peer's turn that opens behind a `!` waits for it, so the `!` keeps the screen until it ends.
func TestShellKeepsTheScreenWhenATurnOpensBehindIt(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.composer.textarea.SetValue("!make")
	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(FSModel)
	run := m.cur().shell

	updated, _ = m.Update(TurnStartedMsg{Session: rootSessionID, Events: make(chan any)})
	m = updated.(FSModel)
	requirePhase(t, m, phaseShell)

	updated, _ = m.Update(shellResultMsg{from: m.cur(), run: run, output: "built\n"})
	m = updated.(FSModel)
	requireWorking(t, m)
}

// Stopping a session stops its `!` too, as Claude Code's stop aborts all of an agent's work.
func TestStopSessionEndsItsShellRun(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	canceled := false
	child.beginShell("sleep 100", func() { canceled = true })

	m.stopSession(1)

	if !canceled || child.phase() != phaseIdle {
		t.Errorf("stopping the session left its command running (canceled %v, phase %d)", canceled, child.phase())
	}
	if m.sessionByID["task-1"] == nil {
		t.Error("a running `!` was taken for a finished row and dismissed")
	}
}

// Stopping everything stops every session's `!`, the viewed one's included.
func TestStopAllEndsEveryShellRun(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	var canceled []string
	m.cur().beginShell("make", func() { canceled = append(canceled, "main") })
	child.beginShell("sleep 100", func() { canceled = append(canceled, "child") })

	m.stopAllSessions(true)

	if len(canceled) != 2 {
		t.Errorf("stopped commands = %v, want both sessions' commands", canceled)
	}
	requirePhase(t, m, phaseIdle)
}

// An interrupted command records nothing, so nothing is sent: esc returns to
// the prompt without a turn.
func TestEscInterruptsShellExec(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	canceled := false
	m.cur().beginShell("sleep 100", func() { canceled = true })

	updated, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = updated.(FSModel)
	requirePhase(t, m, phaseIdle)
	if !canceled {
		t.Errorf("the interrupt left the command running")
	}
	execCmds(cmd)
	if len(stub.turnPrompts) != 0 {
		t.Errorf("an interrupted command started a turn: %q", stub.turnPrompts)
	}
}

// A `!` queued behind a running one runs next, and one turn reacts to both outputs.
func TestQueuedShellChainsBeforeTheTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	run := m.cur().beginShell("make", func() {})
	m.cur().queued = []string{"!make test"}

	updated, cmd := m.Update(shellResultMsg{from: m.cur(), run: run, output: "built\n"})
	m = updated.(FSModel)
	execCmds(cmd)
	requirePhase(t, m, phaseShell)
	if len(stub.turnPrompts) != 0 {
		t.Errorf("a turn started under the queued command: %q", stub.turnPrompts)
	}
}

// A load the queue starts when the command ends holds the reply, as it holds any turn.
func TestShellReplyWaitsForALoadTheQueueStarts(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	run := m.cur().beginShell("make", func() {})
	m.cur().queued = []string{"/skills reload"}

	updated, cmd := m.Update(shellResultMsg{from: m.cur(), run: run, output: "built\n"})
	m = updated.(FSModel)
	execCmds(cmd)
	requireSurface[*spinnerSurface](t, m)
	if len(stub.turnPrompts) != 0 || m.cur().turnInFlight() {
		t.Errorf("a turn started under the load: %q", stub.turnPrompts)
	}
}

// A peer's `!` reaches this window as a history change. The rebuild draws every
// recorded run from history, so the peer's shows, and this window's own stays
// where it ran instead of being added again after everything since.
func TestHistoryChangedDrawsRecordedShellRuns(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	model, _ := m.startShell("echo mine")
	m = model.(FSModel)
	model, _ = m.Update(shellResultMsg{from: m.cur(), run: m.cur().shell, output: "mine-out\n", recorded: true})
	m = model.(FSModel)

	stub.convHistory = []HistoryItem{
		{Kind: "user", Text: "<shell-input>echo mine</shell-input>\n<shell-stdout>mine-out\n</shell-stdout>"},
		{Kind: "assistant", Text: "noted"},
		{Kind: "user", Text: "<shell-input>echo theirs</shell-input>\n<shell-stdout>theirs-out</shell-stdout>"},
		{Kind: "assistant", Text: "seen"},
	}
	model, _ = m.Update(HistoryChangedMsg{Session: RootSessionID})
	m = model.(FSModel)

	got := itemTexts(m, m.sessions[0])
	order := []string{"! echo mine", "mine-out", "noted", "! echo theirs", "theirs-out", "seen"}
	at := -1
	for _, want := range order {
		if strings.Count(got, want) != 1 {
			t.Fatalf("want %q once, in order %q:\n%s", want, order, got)
		}
		i := strings.Index(got, want)
		if i < at {
			t.Fatalf("want the order %q:\n%s", order, got)
		}
		at = i
	}
}

// A run still going is in no history yet, so a rebuild keeps it, after what the
// peer recorded.
func TestHistoryChangedKeepsTheShellRunInFlight(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	model, _ := m.startShell("make")
	m = model.(FSModel)

	stub.convHistory = []HistoryItem{{Kind: "user", Text: "<shell-input>ls</shell-input>\n<shell-stdout>a.go</shell-stdout>"}}
	model, _ = m.Update(HistoryChangedMsg{Session: RootSessionID})
	m = model.(FSModel)

	got := itemTexts(m, m.sessions[0])
	if peer, mine := strings.Index(got, "! ls"), strings.Index(got, "! make"); peer < 0 || mine < peer {
		t.Errorf("want the peer's recorded run, then the one still running:\n%s", got)
	}
}

func TestRecordedShellRun(t *testing.T) {
	cases := []struct {
		text, command, output string
		ok                    bool
	}{
		{"<shell-input>ls</shell-input>\n<shell-stdout>a.go\n</shell-stdout>", "ls", "a.go\n", true},
		{"<shell-input>cat x</shell-input>\n<shell-stdout>has </shell-stdout> inside</shell-stdout>", "cat x", "has </shell-stdout> inside", true},
		{"<command-input>/status</command-input>\n<command-stdout>ok</command-stdout>", "", "", false},
		{"<shell-input>ls</shell-input>", "", "", false},
		{"run <shell-input>ls</shell-input>\n<shell-stdout>a.go</shell-stdout>", "", "", false},
	}
	for _, c := range cases {
		command, output, ok := recordedShellRun(c.text)
		if command != c.command || output != c.output || ok != c.ok {
			t.Errorf("recordedShellRun(%q) = (%q, %q, %v), want (%q, %q, %v)", c.text, command, output, ok, c.command, c.output, c.ok)
		}
	}
}
