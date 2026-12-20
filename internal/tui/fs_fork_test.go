package tui

import (
	"errors"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/parallelworks/piko/serverapi"
)

func forkConfig(t *testing.T, stub *stubAgent) Config {
	return Config{Ctx: t.Context(), Agent: stub, ResumeCommand: func(id string) string { return "pw piko -r " + id }}
}

func forkFS(t *testing.T, stub *stubAgent) FSModel {
	t.Helper()
	m := beginTurn(t, sizedFS(t, NewFullscreenModel(forkConfig(t, stub)), 100, 30), "refactor the parser")
	next, _ := m.Update(agentTurnDoneMsg{Content: "done", Session: rootSessionID})
	return next.(FSModel)
}

func runFork(t *testing.T, m FSModel, text string) FSModel {
	t.Helper()
	m.composer.textarea.SetValue(text)
	m, cmd := pressFS(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*spinnerSurface](t, m)
	for _, msg := range collectCmdMsgs(cmd) {
		if forked, ok := msg.(forkedMsg); ok {
			next, cmd := m.Update(forked)
			m = next.(FSModel)
			if _, switching := m.host.owner().(*switchSpinner); switching {
				return completeSessionSwitch(t, m, cmd)
			}
			return m
		}
	}
	t.Fatal("the fork never ran")
	return m
}

func requireKeptWorking(t *testing.T, m FSModel) {
	t.Helper()
	if m.quitting || m.host.owner() != nil || !m.composer.textarea.Focused() {
		t.Fatalf("this window did not keep working: quitting %v, owner %T, composer focused %v", m.quitting, m.host.owner(), m.composer.textarea.Focused())
	}
}

func TestBranchSwitchesToACopyWithoutAPrompt(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", forkResult: ForkResult{Id: "copy", Output: "Forked into a new worktree."}}
	m := runFork(t, forkFS(t, stub), "/branch")
	requireKeptWorking(t, m)
	if stub.branches != 1 || len(stub.forks) != 0 || stub.resumedSession != "copy" || stub.resumedMoved {
		t.Fatalf("branches %d, forks %q, resumed %q, moved %v; want to open the idle copy in its own workspace", stub.branches, stub.forks, stub.resumedSession, stub.resumedMoved)
	}
	if !slices.Equal(stub.turnPrompts, []string{"refactor the parser"}) || len(stub.recordedCommands) != 0 || len(stub.slashCalls) != 0 {
		t.Fatalf("unexpected turns %q, recorded %q, slash calls %q", stub.turnPrompts, stub.recordedCommands, stub.slashCalls)
	}
	if !transcriptHas(m.cur().items, "Forked into a new worktree. Switched to the copy.") || transcriptHas(m.cur().items, "Resumed session") {
		t.Fatalf("unexpected branch confirmation: %s", m.View().Content)
	}
}

func TestBranchFailedSwitchKeepsOriginalAndNamesCopy(t *testing.T) {
	for _, precheck := range []bool{true, false} {
		stub := &stubAgent{mode: "accept-edits", forkResult: ForkResult{Id: "copy"}}
		if precheck {
			stub.canResumeErr = errors.New("unavailable")
		} else {
			stub.resumeErr = errors.New("unavailable")
		}
		m := runFork(t, forkFS(t, stub), "/branch")
		requireKeptWorking(t, m)
		if m.branchPick != nil || !transcriptHas(m.cur().items, "refactor the parser") || !transcriptHas(m.cur().items, "Open it: pw piko -r copy") {
			t.Fatalf("precheck %v: failed switch lost the original conversation or recovery command: %s", precheck, m.View().Content)
		}
	}
}

func TestBranchRefusesArgsEmptyOrBusySession(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	for notice, m := range map[string]FSModel{
		"Usage: /branch":        submitFS(t, forkFS(t, stub), "/branch something"),
		"Nothing to branch yet": submitFS(t, sizedFS(t, NewFullscreenModel(forkConfig(t, stub)), 80, 24), "/branch"),
		"still working":         submitFS(t, workingFS(t, stub), "/branch"),
	} {
		if m.host.owner() != nil || len(m.cur().queued) != 0 || !transcriptHas(m.cur().items, notice) {
			t.Fatalf("wanted %q, got %s", notice, m.View().Content)
		}
	}
}

func TestForkShowsTheDaemonsLineAndHowToOpenTheCopy(t *testing.T) {
	line := `⑂ Forked this conversation into "Parser refactor ⑂ write the changelog", which is working on your prompt in this same checkout.`
	stub := &stubAgent{mode: "accept-edits", forkResult: ForkResult{Id: "20261008-fork", Output: line}}
	m := runFork(t, forkFS(t, stub), "/fork write the changelog")

	if !slices.Equal(stub.forks, []string{"write the changelog"}) {
		t.Fatalf("forks = %q, want the prompt", stub.forks)
	}
	requireKeptWorking(t, m)
	want := line + "\nOpen it: pw piko -r 20261008-fork"
	if !slices.Equal(stub.recordedCommands, []string{"fork write the changelog => " + want}) {
		t.Errorf("recorded %q, want the notice", stub.recordedCommands)
	}
	if !transcriptHas(m.cur().items, "Open it: pw piko -r 20261008-fork") {
		t.Error("the transcript does not say how to open the copy")
	}
}

func TestForkThatFailsRecordsNothing(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", forkErr: errors.New("session is mid-turn; retry once it settles")}
	m := runFork(t, forkFS(t, stub), "/fork")

	requireKeptWorking(t, m)
	if !transcriptHas(m.cur().items, "Error: session is mid-turn") {
		t.Error("the transcript does not say why the fork failed")
	}
	if len(stub.recordedCommands) != 0 {
		t.Errorf("a failed fork was recorded: %v", stub.recordedCommands)
	}
}

func TestForkWithNothingSaidStays(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := submitFS(t, sizedFS(t, NewFullscreenModel(forkConfig(t, stub)), 100, 30), "/fork")
	if len(stub.forks) != 0 || m.host.owner() != nil {
		t.Fatalf("/fork copied an empty conversation: forks %v, owner %T", stub.forks, m.host.owner())
	}
	if !transcriptHas(m.cur().items, "Nothing to fork yet. Send a message first.") {
		t.Error("the transcript does not say there is nothing to fork")
	}
}

// The daemon copies the conversation up to the last reply, so the fork need not wait for the turn.
func TestForkMidTurnRunsAtOnce(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", forkResult: ForkResult{Id: "20261008-fork"}}
	m := beginTurn(t, sizedFS(t, NewFullscreenModel(forkConfig(t, stub)), 100, 30), "refactor the parser")

	m = runFork(t, m, "/fork write the changelog")
	if !slices.Equal(stub.forks, []string{"write the changelog"}) || len(m.cur().queued) != 0 {
		t.Fatalf("forks %v, queued %v; want the fork to run while the turn does", stub.forks, m.cur().queued)
	}
	if !m.cur().turnInFlight() {
		t.Error("forking ended the turn it ran beside")
	}
}

// A `!` command or compaction holds main's turn slot, so the daemon would refuse the copy rather than wait for it.
func TestForkQueuesBehindAShellCommandOrCompaction(t *testing.T) {
	for name, hold := range map[string]func(s *agentSession){
		"a ! command":  func(s *agentSession) { s.shell = &shellRun{command: "sleep 10"} },
		"a compaction": func(s *agentSession) { s.compaction = &compactItem{} },
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{mode: "accept-edits", forkResult: ForkResult{Id: "20261008-fork"}}
			m := forkFS(t, stub)
			hold(m.cur())

			m = submitFS(t, m, "/fork write the changelog")
			if len(stub.forks) != 0 || !slices.Equal(m.cur().queued, []string{"/fork write the changelog"}) {
				t.Fatalf("forks %v, queued %v; want the fork to wait its turn", stub.forks, m.cur().queued)
			}
		})
	}
}

func TestForkFromAChildWindowCopiesMain(t *testing.T) {
	root := &stubAgent{mode: "accept-edits", forkResult: ForkResult{Id: "20261008-fork"}}
	m, child := childWindowFS(t, forkConfig(t, root), func(m FSModel) FSModel {
		m = beginTurn(t, m, "refactor the parser")
		next, _ := m.Update(agentTurnDoneMsg{Content: "done", Session: rootSessionID})
		return next.(FSModel)
	})

	runFork(t, m, "/fork write the changelog")
	if len(root.forks) != 1 || len(child.forks) != 0 {
		t.Fatalf("main forks %v, child forks %v; want main copied", root.forks, child.forks)
	}
}

func TestForkFromAChildWindowWhileMainWorks(t *testing.T) {
	root := &stubAgent{mode: "accept-edits", forkResult: ForkResult{Id: "20261008-fork"}}
	m, child := childWindowFS(t, forkConfig(t, root), func(m FSModel) FSModel { return beginTurn(t, m, "refactor the parser") })

	runFork(t, m, "/fork write the changelog")
	if len(root.forks) != 1 || len(child.forks) != 0 {
		t.Fatalf("main forks %v, child forks %v; want main copied while it works", root.forks, child.forks)
	}
}

// The daemon copies a working subagent as far as it had got, so the fork need not wait for it.
func TestForkWhileASubagentWorks(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", forkResult: ForkResult{Id: "20261008-fork"}, subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := forkFS(t, stub)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})

	runFork(t, next.(FSModel), "/fork write the changelog")
	if !slices.Equal(stub.forks, []string{"write the changelog"}) {
		t.Fatalf("forks = %v, want the fork to run while the subagent works", stub.forks)
	}
}

// The copy is asked for with the placeholder the composer shows and the paste it names.
func TestForkSendsThePastePlaceholderToTheCopy(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", forkResult: ForkResult{Id: "20261008-fork"}}
	m := paste(t, forkFS(t, stub), numberedLines(200))

	runFork(t, m, "/fork summarize [Pasted text #1 +200 lines]")
	if !slices.Equal(stub.forks, []string{"summarize [Pasted text #1 +200 lines]"}) {
		t.Fatalf("the copy was not asked for with the placeholder: %v", stub.forks)
	}
	if want := []serverapi.PasteRef{{Placeholder: "[Pasted text #1 +200 lines]", Id: 1, Session: "stub"}}; len(stub.forkPastes) != 1 || !slices.Equal(stub.forkPastes[0], want) {
		t.Fatalf("pastes sent = %v, want %v", stub.forkPastes, want)
	}
}
