package tui

import (
	"errors"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func forkConfig(t *testing.T, stub *stubAgent) Config {
	return Config{Ctx: t.Context(), Agent: stub, ResumeCommand: func(id string) string { return "pw code -r " + id }}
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
			next, _ := m.Update(forked)
			return next.(FSModel)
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

func TestForkShowsTheDaemonsLineAndHowToOpenTheCopy(t *testing.T) {
	line := `⑂ Forked this conversation into "Parser refactor ⑂ write the changelog", which is working on your prompt in this same checkout.`
	stub := &stubAgent{mode: "accept-edits", forkResult: ForkResult{Id: "20261008-fork", Output: line}}
	m := runFork(t, forkFS(t, stub), "/fork write the changelog")

	if !slices.Equal(stub.forks, []string{"write the changelog"}) {
		t.Fatalf("forks = %q, want the prompt", stub.forks)
	}
	requireKeptWorking(t, m)
	want := line + "\nOpen it: pw code -r 20261008-fork"
	if !slices.Equal(stub.recordedCommands, []string{"fork write the changelog => " + want}) {
		t.Errorf("recorded %q, want the notice", stub.recordedCommands)
	}
	if !transcriptHas(m.cur().items, "Open it: pw code -r 20261008-fork") {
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

// The copy is read from the transcript the turn is still writing.
func TestForkMidTurnQueues(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := beginTurn(t, sizedFS(t, NewFullscreenModel(forkConfig(t, stub)), 100, 30), "refactor the parser")

	m = submitFS(t, m, "/fork write the changelog")
	if len(stub.forks) != 0 || !slices.Equal(m.cur().queued, []string{"/fork write the changelog"}) {
		t.Fatalf("forks %v, queued %v; want the fork to wait for the turn", stub.forks, m.cur().queued)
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

func TestForkFromAChildWindowWaitsForMain(t *testing.T) {
	root := &stubAgent{mode: "accept-edits"}
	m, _ := childWindowFS(t, forkConfig(t, root), func(m FSModel) FSModel { return beginTurn(t, m, "refactor the parser") })

	m = submitFS(t, m, "/fork write the changelog")
	if len(root.forks) != 0 || m.host.owner() != nil {
		t.Fatalf("/fork copied main mid-turn: forks %v, owner %T", root.forks, m.host.owner())
	}
	if !transcriptHas(m.cur().items, "main is still working") {
		t.Error("the transcript does not say main is still working")
	}
}

// The copy walks the children's transcripts too, which a running task is still writing.
func TestForkWaitsForARunningSubagent(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := forkFS(t, stub)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})

	m = submitFS(t, next.(FSModel), "/fork write the changelog")
	if len(stub.forks) != 0 || m.host.owner() != nil {
		t.Fatalf("/fork copied a session whose subagent is working: forks %v, owner %T", stub.forks, m.host.owner())
	}
	if !transcriptHas(m.cur().items, "scan is still working") {
		t.Error("the transcript does not say a subagent is still working")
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
