package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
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

	m = typeFS(t, m, "!echo hi")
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

// The run's newest progress waits for the window to draw it, and its reader stops once the run returns.
func TestRunShellCmdInvokesAgent(t *testing.T) {
	newest := serverapi.ShellProgress{Tail: []string{"one", "two"}, Lines: 2}
	agent := &stubAgent{mode: "accept-edits", shellOutput: "hi-from-shell\n", shellProgress: []serverapi.ShellProgress{{Tail: []string{"one"}, Lines: 1}, newest}}
	s := &agentSession{agent: agent}
	run := s.beginShell("echo hi", func() {})
	cmds := runShellCmd(s, t.Context(), run)().(tea.BatchMsg)
	msg := cmds[0]().(shellResultMsg)

	if len(agent.shellRan) != 1 || agent.shellRan[0] != "echo hi" {
		t.Errorf("RunShellCommand not invoked with command: %v", agent.shellRan)
	}
	if msg.from != s || msg.run != run || msg.output != "hi-from-shell\n" {
		t.Errorf("shellResultMsg = %+v", msg)
	}
	progress := cmds[1]().(shellProgressMsg)
	if progress.run != run || !slices.Equal(progress.progress.Tail, newest.Tail) || progress.progress.Lines != newest.Lines {
		t.Errorf("progress = %+v, want only the newest", progress.progress)
	}
	if next := readShellProgress(run, progress.updates)(); next != nil {
		t.Errorf("reader after the run = %+v, want it stopped", next)
	}
}

// shellReply is the turn a session started to reply to a `!` run; its feed is closed so running the reader returns.
func shellReply() *TurnStartedMsg {
	events := make(chan any)
	close(events)
	return &TurnStartedMsg{Session: rootSessionID, Events: events, Cancel: func() {}, TakeBack: func() {}}
}

// The session replies to a finished command, and the window that ran it streams the reply as its turn.
func TestShellResultOpensTheSessionsReply(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	run := m.cur().beginShell("echo hi", func() {})

	updated, cmd := m.Update(shellResultMsg{from: m.cur(), run: run, output: "hi\n", recorded: true, reply: shellReply()})
	m = updated.(FSModel)
	requirePhase(t, m, phaseTurn)
	execCmds(cmd)
	if len(stub.turnPrompts) != 0 {
		t.Errorf("turn prompts = %q, want the session's reply and no turn of the window's own", stub.turnPrompts)
	}
	if _, ok := m.cur().items[len(m.cur().items)-1].(*shellOutputItem); !ok {
		t.Errorf("the turn echoed something after the output: %T", m.cur().items[len(m.cur().items)-1])
	}
}

// What queued while the command ran waits for the reply, then runs as its own turn.
func TestQueuedInputWaitsForTheShellReply(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	run := m.cur().beginShell("go test ./...", func() {})
	m.cur().queued = []string{"fix whatever failed"}

	updated, cmd := m.Update(shellResultMsg{from: m.cur(), run: run, output: "FAIL\n", recorded: true, reply: shellReply()})
	m = updated.(FSModel)
	execCmds(cmd)
	if len(stub.turnPrompts) != 0 || !slices.Equal(m.cur().queued, []string{"fix whatever failed"}) {
		t.Fatalf("turn prompts = %q, queued = %q; want the message waiting for the reply", stub.turnPrompts, m.cur().queued)
	}

	updated, _ = m.Update(agentTurnDoneMsg{Content: "3 tests failed", Session: rootSessionID})
	m = updated.(FSModel)
	requirePhase(t, m, phaseTurn)
	if len(m.cur().queued) != 0 || !transcriptHas(m.cur().items, "fix whatever failed") {
		t.Errorf("queued = %q after the reply, want the message sent as the next turn", m.cur().queued)
	}
}

// A `!` typed in a child window records into main's conversation, so main shows it and replies, and the child window stays put.
func TestShellReplyFromAChildWindowRunsOnMain(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)
	run := m.cur().beginShell("git status", func() {})
	stub.convHistory = []HistoryItem{{Kind: "user", Text: "<shell-input>git status</shell-input>\n<shell-stdout>clean\n</shell-stdout>"}}

	updated, cmd := m.Update(shellResultMsg{from: m.cur(), run: run, output: "clean\n", recorded: true, reply: shellReply()})
	m = updated.(FSModel)
	execCmds(cmd)
	requirePhase(t, m, phaseIdle)
	if m.cur() != child || m.sessions[0].phase() != phaseTurn {
		t.Errorf("want the child on screen and main replying; viewed %q, main's phase %d", m.cur().id, m.sessions[0].phase())
	}
	if got := itemTexts(m, m.sessions[0]); !strings.Contains(got, "git status") {
		t.Errorf("main replies with no command above the reply:\n%s", got)
	}
}

// A reply the session started streams even when its command's result lands after the run was stopped.
func TestShellReplyStreamsAfterTheRunWasStopped(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	run := m.cur().beginShell("echo hi", func() {})
	m.cur().endShell()

	updated, _ := m.Update(shellResultMsg{from: m.cur(), run: run, output: "hi\n", recorded: true, reply: shellReply()})
	m = updated.(FSModel)
	requirePhase(t, m, phaseTurn)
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

// A late result from an interrupted command neither lands on nor cancels the one running after it.
func TestStaleShellResultNotMisroutedToNewCommand(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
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
	m.composer.setValue("!make")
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
	m.composer.setValue("!make")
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

// Stopping a session stops its `!` too.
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

// The composer stays live while a `!` runs: a message typed meanwhile queues, since no model reads it until the reply.
func TestTypingWhileAShellRunsQueues(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.cur().beginShell("go test ./...", func() {})

	m = typeFS(t, m, "fix it")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !slices.Equal(m.cur().queued, []string{"fix it"}) || len(stub.steered) != 0 || m.composer.textarea.Value() != "" {
		t.Fatalf("queued = %q, steered = %q, composer = %q; want the message queued", m.cur().queued, stub.steered, m.composer.textarea.Value())
	}
	if row := statusRow(m); row != "1 queued · ↑: edit" {
		t.Errorf("status line = %q", row)
	}
	requirePhase(t, m, phaseShell)
}

// Esc stops a running `!` whatever is typed, and hands what queued back to the input, ahead of the draft.
func TestStoppingAShellKeepsWhatWasTyped(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	canceled := false
	m.cur().beginShell("sleep 100", func() { canceled = true })
	m = typeFS(t, m, "fix it")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m = typeFS(t, m, "half typed")

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if !canceled || m.cur().phase() != phaseIdle || len(m.cur().queued) != 0 || m.composer.textarea.Value() != "fix it\nhalf typed" {
		t.Errorf("canceled = %v, phase = %d, queued = %q, composer = %q; want the command stopped and both back in the input", canceled, m.cur().phase(), m.cur().queued, m.composer.textarea.Value())
	}
}

// ctrl+b moves a running `!` or Bash call to the background; with none running it is the input's own key.
func TestCtrlBMovesARunningCommandToTheBackground(t *testing.T) {
	ctrlB := tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl}
	for name, run := range map[string]func(m FSModel) (FSModel, func()){
		"a ! command": func(m FSModel) (FSModel, func()) {
			m.cur().beginShell("npm run dev", func() {})
			return m, m.cur().endShell
		},
		"a Bash call": func(m FSModel) (FSModel, func()) {
			m.cur().events = make(chan any)
			updated, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"go test ./..."}`, Session: rootSessionID})
			m = updated.(FSModel)
			return m, func() { m.Update(agentToolEndMsg{Name: "Bash", Result: "ok", Session: rootSessionID}) }
		},
	} {
		stub := &stubAgent{mode: "accept-edits"}
		m, end := run(sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24))

		m = fsKey(t, m, ctrlB)
		if stub.shellsMoved != 1 {
			t.Fatalf("%s: BackgroundCommands calls = %d, want 1", name, stub.shellsMoved)
		}
		end()
		fsKey(t, m, ctrlB)
		if stub.shellsMoved != 1 {
			t.Errorf("%s: ctrl+b with no command running asked to move one", name)
		}
	}
}

// A Bash call offers ctrl+b under itself once it has run two seconds, counted from when its permission prompt lets it run.
func TestRunningBashCallOffersTheBackgroundAfterTwoSeconds(t *testing.T) {
	const hint = "(ctrl+b to run in background)"
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.cur().events = make(chan any)
	updated, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"go test ./..."}`, Session: rootSessionID})
	m = updated.(FSModel)

	callNamed(m.cur().items, "Bash").started = time.Now().Add(-time.Second)
	updated, _ = m.Update(spinner.TickMsg{})
	m = updated.(FSModel)
	if strings.Contains(strings.Join(m.transcript.plainFull, "\n"), hint) {
		t.Fatalf("a 1s call offers the background:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}

	updated, _ = m.Update(ConfirmRequestMsg{Command: "go test ./...", Session: rootSessionID, Result: make(chan ConfirmResult, 1)})
	m = updated.(FSModel)
	callNamed(m.cur().items, "Bash").started = time.Now().Add(-3 * time.Second)
	updated, _ = m.Update(spinner.TickMsg{})
	m = updated.(FSModel)
	if strings.Contains(strings.Join(m.transcript.plainFull, "\n"), hint) {
		t.Fatalf("a call its prompt holds offers the background:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	updated, _ = m.Update(spinner.TickMsg{})
	m = updated.(FSModel)
	if strings.Contains(strings.Join(m.transcript.plainFull, "\n"), hint) {
		t.Fatalf("a call just approved offers the background:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}

	callNamed(m.cur().items, "Bash").started = time.Now().Add(-3 * time.Second)
	updated, _ = m.Update(spinner.TickMsg{})
	m = updated.(FSModel)
	if row := contentRow(t, m, hint); row != contentRow(t, m, "go test ./...")+1 {
		t.Errorf("the hint is not under the call:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}

	updated, _ = m.Update(agentToolEndMsg{Name: "Bash", Result: "ok", Session: rootSessionID})
	m = updated.(FSModel)
	if strings.Contains(strings.Join(m.transcript.plainFull, "\n"), hint) {
		t.Errorf("a finished call still offers the background:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}
}

// A running `!` shows its newest output, wrapped to the window, over how long it has run, and offers ctrl+b once anyone could press it.
func TestRunningShellRows(t *testing.T) {
	const hint = "(ctrl+b to run in background)"
	for _, tc := range []struct {
		name    string
		width   int
		elapsed time.Duration
		tail    []string
		lines   int
		want    []string
	}{
		{"just started", 80, time.Second, nil, 0, []string{"! make", "  ⎿ Running… (1s)"}},
		{"long running", 80, 3 * time.Second, nil, 0, []string{"! make", "  ⎿ Running… (3s)", "    " + hint}},
		{"printing", 80, time.Second, []string{"\x1b[31mFAIL\x1b[0m\tpkg", "ok"}, 2, []string{"! make", "  ⎿ FAIL pkg", "    ok", "    (1s)"}},
		{"past the tail", 80, 3 * time.Second, []string{"four", "five"}, 5, []string{"! make", "  ⎿ four", "    five", "    +3 lines (3s)", "    " + hint}},
		{"wrapped", 14, 0, []string{"x", "aaaaaaaaaa bbbbbbbbbb", "end"}, 4, []string{"! make", "  ⎿ x", "    aaaaaaaaaa", "    bbbbbbbbbb", "    end", "    +1 line (0s)"}},
		{"a line cut at the top counts as shown", 14, 0, []string{"x", "aaaaaaaaaa bbbbbbbbbb cccccccccc dddddddddd eeeeeeeeee", "end"}, 3, []string{"! make", "  ⎿ bbbbbbbbbb", "    cccccccccc", "    dddddddddd", "    eeeeeeeeee", "    end", "    +1 line (0s)"}},
	} {
		echo := &shellEchoItem{command: "make", running: true, elapsed: tc.elapsed, tail: tc.tail, lines: tc.lines}
		got := echo.render(tc.width)
		for i := range got {
			got[i] = ansi.Strip(got[i])
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: rows = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A finished `!`'s output hangs off its command where its running rows did, wrapped to the window in its own colors.
func TestShellOutputHangsUnderItsCommand(t *testing.T) {
	out := &shellOutputItem{output: "\x1b[32mok\x1b[0m pkg\nCommand was moved to the background"}
	got := out.render(20)
	if !strings.Contains(got[0], "\x1b[32mok\x1b[0m pkg") {
		t.Errorf("first row %q lost the command's colors", got[0])
	}
	for i := range got {
		got[i] = ansi.Strip(got[i])
	}
	if want := []string{"  ⎿ ok pkg", "    Command was", "    moved to the", "    background"}; !slices.Equal(got, want) {
		t.Errorf("rows = %q, want %q", got, want)
	}
}

// The output lands on the row under its command, even past a line the window drew while it ran.
func TestShellOutputLandsUnderItsCommand(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	model, _ := m.startShell("make")
	m = model.(FSModel)
	m.addNotice("meanwhile", plainStyle)
	updated, _ := m.Update(shellResultMsg{from: m.cur(), run: m.cur().shell, output: "built\n", recorded: true})
	m = updated.(FSModel)
	command, output := contentRow(t, m, "! make"), contentRow(t, m, "⎿ built")
	if output != command+1 || contentRow(t, m, "meanwhile") < output {
		t.Errorf("want the output on the row under its command, above the notice:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}
}

// The spinner's tick ages a running `!`, and each progress update lands under it, until the run ends.
func TestRunningShellUpdatesUntilItEnds(t *testing.T) {
	const hint = "(ctrl+b to run in background)"
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	model, _ := m.startShell("make")
	m = model.(FSModel)
	m.cur().shell.start = time.Now().Add(-3 * time.Second)
	updated, _ := m.Update(spinner.TickMsg{})
	m = updated.(FSModel)
	if row := contentRow(t, m, hint); row != contentRow(t, m, "Running… (3s)")+1 {
		t.Errorf("the tick did not age the run:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}
	updates := make(chan serverapi.ShellProgress, 1)
	updates <- serverapi.ShellProgress{Tail: []string{"linking"}, Lines: 2}
	updated, next := m.Update(shellProgressMsg{run: m.cur().shell, progress: serverapi.ShellProgress{Tail: []string{"compiling"}, Lines: 1}, updates: updates})
	m = updated.(FSModel)
	if msg, ok := next().(shellProgressMsg); !ok || msg.progress.Lines != 2 {
		t.Errorf("after one update the window heard %+v, want it listening for the next", msg)
	}
	updated, _ = m.Update(spinner.TickMsg{})
	m = updated.(FSModel)
	if row := contentRow(t, m, "compiling"); row != contentRow(t, m, "! make")+1 {
		t.Errorf("the run's output is not under it:\n%s", strings.Join(m.transcript.plainFull, "\n"))
	}
	m.cur().endShell()
	m.rebuild()
	if full := strings.Join(m.transcript.plainFull, "\n"); strings.Contains(full, "compiling") || strings.Contains(full, hint) {
		t.Errorf("a finished run still shows as running:\n%s", full)
	}
}

// With no reply, as when a turn already waits to read the output, what queued runs once the command ends.
func TestShellWithNoReplyDrainsTheQueue(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	run := m.cur().beginShell("make", func() {})
	m.cur().queued = []string{"/skills reload"}

	updated, cmd := m.Update(shellResultMsg{from: m.cur(), run: run, output: "built\n", recorded: true})
	m = updated.(FSModel)
	execCmds(cmd)
	requireSurface[*spinnerSurface](t, m)
	if len(m.cur().queued) != 0 {
		t.Errorf("queued = %q, want it run", m.cur().queued)
	}
}

// A history change draws a peer's recorded `!`, and this window's own stays where it ran rather than repeating at the end.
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

// A run still going is in no history yet, so a rebuild keeps it after what the peer recorded.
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

// A `!` typed first enters shell mode, shown by the prompt; backspace at the start or esc on an empty command leaves it.
func TestTypingBangEntersShellMode(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	row := func(m FSModel) string { return strings.TrimRight(ansi.Strip(inputRows(m)[0]), " ") }

	m = typeFS(t, m, "!ls")
	if got := row(m); got != "! ls" {
		t.Fatalf("row = %q; want shell mode showing ls after the prompt's !", got)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyHome})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if got := row(m); got != "> ls" {
		t.Fatalf("row = %q after backspace at the start; want a message keeping the text", got)
	}
	m = typeFS(t, m, "!x")
	if got := row(m); got != "! xls" {
		t.Errorf("row = %q; want a ! typed before the text to leave the cursor at the command's start", got)
	}

	m.composer.clearDraft()
	m = typeFS(t, m, "!")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if got := m.composer.value(); got != "" {
		t.Errorf("value = %q after esc on an empty command; want shell mode left", got)
	}

	for _, paste := range []tea.Msg{tea.PasteMsg{Content: "!git status"}, clipboardImageMsg{text: "!git status"}} {
		m.composer.clearDraft()
		next, _ := m.Update(paste)
		m = next.(FSModel)
		if got := m.composer.value(); got != "!git status" {
			t.Errorf("value = %q after %T of !git status; want shell mode", got, paste)
		}
	}
	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m = updated.(FSModel); m.composer.value() != "" {
		t.Errorf("value = %q; want shell mode gone with the command it sent", m.composer.value())
	}
}

func TestLargeShellPasteRunsTheCommand(t *testing.T) {
	script := "cat <<'EOF'\n" + strings.Repeat("hello\n", maxInputHeight) + "EOF"
	longLine := "printf '%s\\n' '" + strings.Repeat("x", pasteCollapseMinBytes) + "'"
	for _, tc := range []struct {
		name, draft, paste, command string
	}{
		{"already in shell mode", "!", strings.ReplaceAll(script, "\n", "\r\n"), script},
		{"enter shell mode with paste", "", "  !" + script, script},
		{"append to a command", "!echo ", longLine, "echo " + longLine},
	} {
		for _, input := range []struct {
			name string
			msg  tea.Msg
		}{
			{"bracketed paste", tea.PasteMsg{Content: tc.paste}},
			{"clipboard fallback", clipboardImageMsg{text: tc.paste}},
		} {
			t.Run(tc.name+"/"+input.name, func(t *testing.T) {
				m, agent := pasteModel(t)
				m.composer.setValue(tc.draft)
				next, cmd := m.Update(input.msg)
				collectCmdMsgs(cmd)
				m = next.(FSModel)
				if len(agent.savedTexts) != 0 {
					t.Fatal("shell paste was uploaded as a chat attachment")
				}
				if got := m.composer.value(); got != "!"+tc.command {
					t.Fatalf("draft = %q, want the pasted command", got)
				}
				if len(agent.shellRan) != 0 || m.cur().shell != nil {
					t.Fatal("paste ran the command before Enter")
				}
				submit(t, m)
				if !slices.Equal(agent.shellRan, []string{tc.command}) {
					t.Fatalf("shell commands = %q, want the pasted command", agent.shellRan)
				}
			})
		}
	}
}

func TestRejectedShellPasteLeavesDraftIntact(t *testing.T) {
	for _, tc := range []struct {
		name, paste, notice string
	}{
		{"too many lines", strings.Repeat(":\n", maxTextareaRows), "Shell paste is too large"},
		{"too many bytes", strings.Repeat("x", maxShellPasteBytes), "Shell paste is too large"},
		{"tab-sensitive script", "cat <<-EOF\n\thello\n\tEOF\necho done", "cannot preserve tabs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, agent := pasteModel(t)
			m.composer.setValue("!echo ready")
			next, cmd := m.Update(tea.PasteMsg{Content: tc.paste})
			collectCmdMsgs(cmd)
			m = next.(FSModel)
			if got := m.composer.value(); got != "!echo ready" {
				t.Fatalf("draft changed unexpectedly (length %d)", len(got))
			}
			if len(agent.savedTexts) != 0 || m.cur().shell != nil {
				t.Fatal("paste was uploaded or ran a command")
			}
			if !strings.Contains(m.View().Content, tc.notice) {
				t.Fatalf("missing notice %q", tc.notice)
			}
		})
	}
}

func TestWrappedShellPasteSurvivesDraftRestore(t *testing.T) {
	m, agent := pasteModel(t)
	child := &agentSession{id: "task-1", agent: &stubAgent{mode: "accept-edits"}}
	m.sessions = append(m.sessions, child)
	m.sessionByID[child.id] = child
	m.composer.textarea.MaxContentHeight = maxInputHeight
	command := strings.Repeat("echo "+strings.Repeat("x", 80)+"\n", maxInputHeight-1) + "echo done"
	m = typeFS(t, m, "!")
	next, _ := m.Update(tea.PasteMsg{Content: command})
	m = next.(FSModel)
	m.switchSession(1)
	m.switchSession(0)
	submit(t, m)
	if !slices.Equal(agent.shellRan, []string{command}) {
		t.Fatalf("shell commands = %q, want the full script after restoring the draft", agent.shellRan)
	}
}

// In shell mode ↑ and ↓ walk only shell commands; from a message they walk everything, switching the mode.
func TestShellModeHistoryRecallsOnlyShellCommands(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.composer.inputHistory = []InputEntry{{Text: "fix it"}, {Text: "!make"}, {Text: "explain the diff"}, {Text: "!git status"}}
	m.composer.historyIdx = len(m.composer.inputHistory)
	up, down := tea.KeyPressMsg{Code: tea.KeyUp}, tea.KeyPressMsg{Code: tea.KeyDown}

	m = typeFS(t, m, "!")
	var walked []string
	for _, k := range []tea.KeyPressMsg{up, up, up, down, down} {
		m = fsKey(t, m, k)
		walked = append(walked, m.composer.value())
	}
	if want := []string{"!git status", "!make", "!make", "!git status", "!"}; !slices.Equal(walked, want) {
		t.Errorf("shell-mode walk = %q, want %q", walked, want)
	}

	m.composer.clearDraft()
	m = fsKey(t, m, up)
	if got := m.composer.value(); got != "!git status" {
		t.Errorf("value = %q; want the recalled command in shell mode", got)
	}
	m = fsKey(t, m, up)
	if got := m.composer.value(); got != "explain the diff" {
		t.Errorf("value = %q; want the message before it, out of shell mode", got)
	}
}

// dirAgent lists a directory as the daemon does for a path-like query, keeping the query's form in each entry.
type dirAgent struct {
	*stubAgent
	dirs map[string][]string
}

func (d dirAgent) SearchFiles(query string) []string { return slices.Clone(d.dirs[query]) }

func shellPathFS(t *testing.T) FSModel {
	t.Helper()
	agent := dirAgent{stubAgent: &stubAgent{mode: "accept-edits"}, dirs: map[string][]string{
		"./cmd/":     {"./cmd/cli/", "./cmd/main.go"},
		"./cmd/cli/": {"./cmd/cli/root.go"},
		"/etc/":      {"/etc/hosts"},
	}}
	return sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
}

// In shell mode a word holding a / lists that directory, and tab completes an entry, a directory listing its own next.
func TestShellPathListsTheDirectoryTyped(t *testing.T) {
	m := typeFS(t, shellPathFS(t), "!ls cmd")
	if m.atPickerActive() {
		t.Fatal("a word with no / listed paths")
	}
	m = typeFS(t, m, "/")
	if f := footerText(m); !strings.Contains(f, "cmd/cli/") || !strings.Contains(f, "cmd/main.go") || strings.Contains(f, "./cmd") {
		t.Fatalf("want cmd's entries as typed; footer:\n%s", f)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.composer.value(); got != "!ls cmd/cli/" || !strings.Contains(footerText(m), "cmd/cli/root.go") {
		t.Fatalf("value = %q; want the directory completed and its entries listed; footer:\n%s", got, footerText(m))
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.composer.value(); got != "!ls cmd/cli/root.go " || m.atPickerActive() {
		t.Errorf("value = %q, picker open = %v; want the file completed and the list closed", got, m.atPickerActive())
	}

	m.composer.clearDraft()
	if m = typeFS(t, m, "!cat /etc/"); !strings.Contains(footerText(m), "/etc/hosts") {
		t.Errorf("an absolute path listed nothing; footer:\n%s", footerText(m))
	}
}

// The path list shows unasked, so enter runs the command unless the list was moved through.
func TestEnterRunsAShellCommandOverItsPathList(t *testing.T) {
	m := fsKey(t, typeFS(t, shellPathFS(t), "!ls cmd/"), tea.KeyPressMsg{Code: tea.KeyEnter})
	if s := m.cur().shell; s == nil || s.command != "ls cmd/" {
		t.Fatalf("shell run = %+v, want ls cmd/ running", s)
	}

	m = typeFS(t, shellPathFS(t), "!ls cmd/")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := m.composer.value(); got != "!ls cmd/cli/" || m.cur().shell != nil {
		t.Fatalf("value = %q, shell run = %+v; want the highlighted directory completed and nothing run", got, m.cur().shell)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if s := m.cur().shell; s == nil || s.command != "ls cmd/cli/" {
		t.Errorf("shell run = %+v; want the directory's own list, not yet moved through, to leave enter to the command", s)
	}
}

// A shell command is no slash command or mention: neither the palette, the /auth sign-in, an agent, the @ picker nor emoji take it.
func TestShellCommandIsNoSlashCommandOrMention(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", files: []string{"tasks.go"}},
		Commands: []SlashCommandInfo{{Name: "model", Description: "pick a model"}}}), 80, 24)
	child := &agentSession{id: "task-1", name: "lint cmd/", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	if m = typeFS(t, m, "!/mo"); m.paletteActive() {
		t.Error("a shell command opened the slash palette")
	}
	m.composer.clearDraft()
	if m = typeFS(t, m, "!/auth tok"); m.host.owner() != nil || m.composer.value() != "!/auth tok" {
		t.Errorf("owner = %T, value = %q; want the shell command left in the input", m.host.owner(), m.composer.value())
	}
	m.composer.clearDraft()
	if m = typeFS(t, m, "!@task-1 ls"); m.inputAgent() != nil {
		t.Error("a shell command addressed the agent it names")
	}
	m.composer.clearDraft()
	if m = typeFS(t, m, "!echo @tas"); m.atPickerActive() {
		t.Error("a shell command opened the @ picker")
	}
	m.composer.clearDraft()
	if m = typeFS(t, m, "!ls cmd/"); m.atPickerActive() {
		t.Error("a shell path offered the agent its name matches")
	}
	m.composer.clearDraft()
	if m = typeFS(t, m, "!echo :smil"); m.emojiPickerActive() {
		t.Error("a shell command opened the emoji picker")
	}
}

// A window's draft keeps its shell mode across a switch away and back.
func TestShellModeFollowsTheDraft(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	child := &agentSession{id: "task-1", name: "c", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	m = typeFS(t, m, "!make")
	m.switchSession(1)
	if got := m.composer.value(); got != "" {
		t.Errorf("the child's draft = %q; want it empty, out of shell mode", got)
	}
	m.switchSession(0)
	if got := m.composer.value(); got != "!make" {
		t.Errorf("value = %q; want main's shell command back", got)
	}
}
