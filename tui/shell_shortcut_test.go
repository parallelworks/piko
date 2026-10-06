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
	m.state = stateReady

	m.textarea.SetValue("!echo hi")
	// While typing a ! shortcut, the shell-mode hint replaces the permission line.
	// footerView renders fresh (View() would use the relayout footer cache).
	footer, _ := m.footerView()
	if !strings.Contains(footer, "shell mode") {
		t.Errorf("shell-mode hint not shown while typing !cmd:\n%s", footer)
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(FSModel)
	if m.state != stateShellExec {
		t.Fatalf("expected stateShellExec after submitting !cmd, got %d", m.state)
	}
	if m.shellCommand != "echo hi" {
		t.Errorf("shellCommand = %q, want %q", m.shellCommand, "echo hi")
	}
	// The submitted line is recalled from input history, ! and all.
	if len(agent.appended) != 1 || agent.appended[0] != "!echo hi" {
		t.Errorf("input history = %v, want [!echo hi]", agent.appended)
	}
}

func TestBareBangIsANoOp(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateReady

	updated, cmd := m.submitMessage("!")
	m = updated.(FSModel)
	// A bare ! is shell mode with an empty command: it neither runs a command nor
	// sends "!" to the model.
	if m.state != stateReady {
		t.Fatalf("bare ! should be a no-op that stays ready, got state %d", m.state)
	}
	if cmd != nil {
		t.Errorf("bare ! should produce no command")
	}
}

func TestRunShellCmdInvokesAgent(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", shellOutput: "hi-from-shell\n"}
	msg := runShellCmd(agent, t.Context(), 7, "echo hi")().(shellResultMsg)

	if len(agent.shellRan) != 1 || agent.shellRan[0] != "echo hi" {
		t.Errorf("RunShellCommand not invoked with command: %v", agent.shellRan)
	}
	if msg.gen != 7 || msg.output != "hi-from-shell\n" {
		t.Errorf("shellResultMsg = %+v", msg)
	}
}

// A finished command's output is the turn's content: the model reacts to it at
// once instead of when the user next types.
func TestShellResultStartsTurnOnOutput(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m.state = stateShellExec
	m.shellCommand = "echo hi"
	m.shellGen = 1

	updated, cmd := m.Update(shellResultMsg{gen: 1, output: "hi\n"})
	m = updated.(FSModel)
	if m.shellCommand != "" {
		t.Errorf("shellCommand not cleared: %q", m.shellCommand)
	}
	if m.state != stateStreaming || m.cur().cancelTurn == nil {
		t.Fatalf("expected the output to start a turn, got state %d", m.state)
	}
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
	m.state = stateShellExec
	m.shellCommand = "go test ./..."
	m.shellGen = 1

	updated, _ := m.Update(shellResultMsg{gen: 1, output: "FAIL\n"})
	m = updated.(FSModel)
	if m.state != stateStreaming {
		t.Fatalf("expected the output to start a turn, got state %d", m.state)
	}
	updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = updated.(FSModel)
	if m.state != stateReady {
		t.Fatalf("esc should interrupt the turn, got state %d", m.state)
	}
	if got := m.textarea.Value(); got != "" {
		t.Errorf("interrupt restored %q into the composer, want it left empty", got)
	}
}

// Input queued while the command ran leads the turn: the queued message is the
// prompt and the output sits just before it, one turn instead of two.
func TestShellResultComposesQueuedInput(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m.state = stateShellExec
	m.shellCommand = "go test ./..."
	m.shellGen = 1
	m.cur().queued = []string{"fix whatever failed"}

	updated, cmd := m.Update(shellResultMsg{gen: 1, output: "FAIL\n"})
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
	m.state = stateShellExec
	m.shellCommand = "git status"
	m.shellGen = 1

	updated, cmd := m.Update(shellResultMsg{gen: 1, output: "clean\n"})
	m = updated.(FSModel)
	execCmds(cmd)
	if m.state != stateReady || m.cur().turnInFlight() {
		t.Fatalf("child window should return to ready without a turn, got state %d", m.state)
	}
	if len(stub.turnPrompts) != 0 {
		t.Errorf("root turn started from a child window: %q", stub.turnPrompts)
	}
}

func TestStaleShellResultIgnoredAfterInterrupt(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateReady // already interrupted back to ready
	m.shellGen = 1

	updated, cmd := m.Update(shellResultMsg{gen: 1, output: "late\n"})
	m = updated.(FSModel)
	if m.state != stateReady {
		t.Fatalf("state should stay ready, got %d", m.state)
	}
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
	// A second command is now running (gen 2); the first (gen 1) was interrupted.
	m.state = stateShellExec
	m.shellCommand = "echo two"
	m.shellGen = 2
	canceled := false
	m.shellCancel = func() { canceled = true }

	updated, _ := m.Update(shellResultMsg{gen: 1, output: "one\n"})
	m = updated.(FSModel)
	if m.state != stateShellExec {
		t.Fatalf("stale result must not end the newer command's exec, got state %d", m.state)
	}
	if canceled {
		t.Errorf("stale result cancelled the newer command's context")
	}
	if m.shellCommand != "echo two" {
		t.Errorf("shellCommand changed by stale result: %q", m.shellCommand)
	}
}

// An interrupted command records nothing, so nothing is sent: esc returns to
// the prompt without a turn.
func TestEscInterruptsShellExec(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m.state = stateShellExec
	m.shellCommand = "sleep 100"
	m.shellCancel = func() {}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = updated.(FSModel)
	if m.state != stateReady {
		t.Fatalf("esc should interrupt shell exec back to ready, got %d", m.state)
	}
	if m.shellCancel != nil {
		t.Errorf("shellCancel should be cleared after interrupt")
	}
	execCmds(cmd)
	if len(stub.turnPrompts) != 0 {
		t.Errorf("an interrupted command started a turn: %q", stub.turnPrompts)
	}
}
