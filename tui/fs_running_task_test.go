package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

var ctrlC = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

func quits(msgs []tea.Msg) bool {
	return slices.ContainsFunc(msgs, func(msg tea.Msg) bool {
		_, ok := msg.(tea.QuitMsg)
		return ok
	})
}

// askAboutTurn starts a turn and presses ctrl+c over it.
func askAboutTurn(t *testing.T, stub *stubAgent) FSModel {
	t.Helper()
	m := fsKey(t, workingFS(t, stub), ctrlC)
	requireSurface[*runningTaskSurface](t, m)
	return m
}

// choose presses key on the running task prompt and returns what the choice's command produced.
func choose(t *testing.T, m FSModel, key tea.KeyPressMsg) (FSModel, []tea.Msg) {
	t.Helper()
	next, cmd := m.Update(key)
	return next.(FSModel), collectCmdMsgs(cmd)
}

// childWindowFS views an idle child while main is in the state setup leaves it.
func childWindowFS(t *testing.T, cfg Config, setup func(FSModel) FSModel) (FSModel, *stubAgent) {
	t.Helper()
	child := &stubAgent{mode: "accept-edits"}
	cfg.Agent.(*stubAgent).subagentsByID = map[string]AgentRunner{"task-1": child}
	m := setup(sizedFS(t, NewFullscreenModel(cfg), 100, 30))
	for _, ev := range []SubagentEventMsg{{Type: "subagent_start", ID: "task-1", Description: "scan"}, {Type: "subagent_end", ID: "task-1", Summary: "done"}} {
		next, _ := m.Update(ev)
		m = next.(FSModel)
	}
	m.switchSession(len(m.sessions) - 1)
	return m, child
}

// readPrompt delivers the daemon's word that the model has read the viewed turn's prompt.
func readPrompt(t *testing.T, m FSModel) FSModel {
	t.Helper()
	next, _ := m.Update(agentPromptReadMsg{Session: m.activeID()})
	return next.(FSModel)
}

// endStoppedTurn delivers the end event the daemon sends for a stopped turn, which a turn that streamed waits for.
func endStoppedTurn(t *testing.T, m FSModel) FSModel {
	t.Helper()
	next, _ := m.Update(agentErrorMsg{Err: context.Canceled, Session: m.activeID(), Interrupted: true})
	return next.(FSModel)
}

// stops are the ways a turn is stopped; only the window's own stops can tell the daemon what it showed.
var stops = map[string]struct {
	stop  func(*testing.T, FSModel) FSModel
	local bool
}{
	"esc": {func(t *testing.T, m FSModel) FSModel {
		return endStoppedTurn(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape}))
	}, true},
	"Cancel task": {func(t *testing.T, m FSModel) FSModel {
		return endStoppedTurn(t, fsKey(t, fsKey(t, m, ctrlC), tea.KeyPressMsg{Code: tea.KeyEnter}))
	}, true},
	"a stop from another view": {func(t *testing.T, m FSModel) FSModel { return endStoppedTurn(t, m) }, false},
}

// stopLines are the session's lines saying a turn was stopped.
func stopLines(s *agentSession) []*noticeItem {
	var lines []*noticeItem
	for _, it := range s.items {
		if n, ok := it.(*noticeItem); ok && n.text == interruptedNotice {
			lines = append(lines, n)
		}
	}
	return lines
}

// A stopped turn that streamed keeps streaming what the session records, so the window waits for its end event:
// input queues behind it and goes once it ends, and stopping it again pauses nothing more.
func TestAStoppedTurnWaitsForItsEndEvent(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
	m := readPrompt(t, workingFS(t, stub))
	for range 2 {
		next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		m = next.(FSModel)
		collectCmdMsgs(cmd)
	}
	m.composer.textarea.SetValue("and then this")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if m.cur().phase() != phaseTurn || len(stopLines(m.cur())) != 0 || !strings.Contains(ansi.Strip(m.activityView()), "Stopping") {
		t.Fatalf("phase %v, activity %q; want the stopped turn waiting with no stop line yet:\n%s", m.cur().phase(), ansi.Strip(m.activityView()), itemTexts(m, m.cur()))
	}
	if len(stub.steered) != 0 || !slices.Equal(m.cur().queued, []string{"and then this"}) || len(stub.goalCommands) != 1 {
		t.Errorf("steered %q, queued %q, goal commands %q; want the message queued and the goal paused once", stub.steered, m.cur().queued, stub.goalCommands)
	}
	m = endStoppedTurn(t, m)
	if lines := stopLines(m.cur()); len(lines) != 1 || lines[0].local {
		t.Errorf("want one stop line, the recorded one:\n%s", itemTexts(m, m.cur()))
	}
	if len(m.cur().queued) != 0 || !transcriptHas(m.cur().items, "and then this") || m.composer.value() != "" {
		t.Errorf("queued %q, composer %q; want the message sent after the stop:\n%s", m.cur().queued, m.composer.value(), itemTexts(m, m.cur()))
	}
}

// A stop at a permission prompt that the session took as the denial ends as a denial does, so the window
// shows the turn's end line and no stop line, as a resume will.
func TestAStopTakenAsADenialEndsWithoutAStopLine(t *testing.T) {
	m := runTools(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 100, 24))
	for _, msg := range []tea.Msg{
		agentToolStartMsg{Name: "Bash", Args: `{"command":"rm -rf build"}`},
		ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Result: make(chan ConfirmResult, 1), Done: make(chan struct{})},
		ctrlC,
		agentToolEndMsg{Name: "Bash", Result: serverapi.RejectedToolUse(""), Session: rootSessionID},
		agentTurnDoneMsg{Session: rootSessionID, TurnEnd: &serverapi.TurnEnd{}},
	} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	requirePhase(t, m, phaseIdle)
	turnEnded := slices.ContainsFunc(m.cur().items, func(it transcriptItem) bool {
		_, ok := it.(*turnEndItem)
		return ok
	})
	if len(stopLines(m.cur())) != 0 || !turnEnded {
		t.Errorf("want the turn's end line and no stop line:\n%s", itemTexts(m, m.cur()))
	}
}

// The stop line is the one the session recorded, so rebuilding the transcript from history draws it once.
func TestAReseedKeepsOneStopLine(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := endStoppedTurn(t, fsKey(t, readPrompt(t, workingFS(t, stub)), tea.KeyPressMsg{Code: tea.KeyEscape}))
	stub.convHistory = []HistoryItem{{Kind: "user", Text: "refactor the parser"}, {Kind: "assistant", Text: serverapi.InterruptedMarker}}

	m.reseedFromHistory(m.cur())

	if lines := stopLines(m.cur()); len(lines) != 1 {
		t.Errorf("%d stop lines after a reseed, want 1:\n%s", len(lines), itemTexts(m, m.cur()))
	}
}

// Text the model streamed before the stop landed is part of the recorded reply, so it joins the reply it was cut from.
func TestAStoppedReplyKeepsItsLateText(t *testing.T) {
	for name, stop := range map[string]func(FSModel) FSModel{
		"esc": func(m FSModel) FSModel { return fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape}) },
		"the agents row": func(m FSModel) FSModel {
			m.stopSession(0)
			return m
		},
	} {
		m := readPrompt(t, workingFS(t, &stubAgent{mode: "accept-edits"}))
		next, _ := m.Update(agentStreamChunkMsg{Content: "Once upon", Session: rootSessionID})
		m = stop(next.(FSModel))
		next, _ = m.Update(agentStreamChunkMsg{Content: " a time", Session: rootSessionID})
		m = endStoppedTurn(t, next.(FSModel))

		var replies []string
		for _, it := range m.cur().items {
			if a, ok := it.(*assistantItem); ok {
				replies = append(replies, a.raw)
			}
		}
		if !slices.Equal(replies, []string{"Once upon a time"}) {
			t.Errorf("%s: replies %q, want the late text joined to the one it was cut from", name, replies)
		}
	}
}

// History that changed while a stopped turn streamed is redrawn at its end, as at any turn's end.
func TestAStoppedTurnCatchesUpOnHistoryChangedMeanwhile(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := fsKey(t, readPrompt(t, workingFS(t, stub)), tea.KeyPressMsg{Code: tea.KeyEscape})
	stub.convHistory = []HistoryItem{{Kind: "user", Text: "rewound elsewhere"}, {Kind: "assistant", Text: serverapi.InterruptedMarker}}
	next, _ := m.Update(HistoryChangedMsg{Session: rootSessionID})

	m = endStoppedTurn(t, next.(FSModel))

	if !transcriptHas(m.cur().items, "rewound elsewhere") || len(stopLines(m.cur())) != 1 {
		t.Errorf("want the changed history and its one stop line:\n%s", itemTexts(m, m.cur()))
	}
}

// The daemon sends the main session's requests with no session, so stopping main from the agents row must still deny its prompt.
func TestStoppingMainFromTheAgentsRowDropsItsPrompt(t *testing.T) {
	m := runTools(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 100, 24))
	result := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Result: result, Done: make(chan struct{})})
	m = next.(FSModel)

	m.stopSession(0)

	if p := m.host.shownPrompt(); p != nil {
		t.Errorf("prompt %T still on screen", p)
	}
	select {
	case r := <-result:
		if r.Allowed {
			t.Errorf("answered %+v, want a denial", r)
		}
	default:
		t.Error("the prompt was left unanswered")
	}
}

// A prompt the model never read goes back to the input to edit, as in Claude Code, and leaves the transcript.
func TestAStopBeforeTheModelReadsThePromptHandsItBack(t *testing.T) {
	for name, tc := range stops {
		stub := &stubAgent{mode: "accept-edits"}
		m := tc.stop(t, workingFS(t, stub))

		requirePhase(t, m, phaseIdle)
		if got := m.composer.textarea.Value(); got != "refactor the parser" {
			t.Errorf("%s: composer = %q, want the prompt back", name, got)
		}
		if transcriptHas(m.cur().items, "refactor the parser") || hasNotice(m.cur().items, interruptedNotice) || hasNotice(m.cur().items, unrecordedInterruptNotice) {
			t.Errorf("%s: the transcript still shows the stopped prompt:\n%s", name, itemTexts(m, m.cur()))
		}
		if handedBack := errors.Is(context.Cause(stub.turnCtxs[0]), ErrPromptUnread); handedBack != tc.local {
			t.Errorf("%s: told the daemon to hand the prompt back = %v, want %v", name, handedBack, tc.local)
		}
	}
}

// Once the model has read the prompt, a stop keeps it, marks the turn interrupted, and leaves the input alone.
func TestAStopAfterTheModelReadThePromptKeepsIt(t *testing.T) {
	for name, tc := range stops {
		stub := &stubAgent{mode: "accept-edits"}
		m := tc.stop(t, readPrompt(t, workingFS(t, stub)))

		requirePhase(t, m, phaseIdle)
		if got := m.composer.textarea.Value(); got != "" {
			t.Errorf("%s: composer = %q, want it left empty", name, got)
		}
		if !transcriptHas(m.cur().items, "refactor the parser") || !hasNotice(m.cur().items, interruptedNotice) {
			t.Errorf("%s: want the prompt kept and the turn marked interrupted:\n%s", name, itemTexts(m, m.cur()))
		}
		if errors.Is(context.Cause(stub.turnCtxs[0]), ErrPromptUnread) {
			t.Errorf("%s: told the daemon to hand back a prompt the model read", name)
		}
	}
}

// A stop after a steer hands back the unread prompt and the steer in the order they were sent.
func TestAStopAfterASteerHandsBackThePromptBeforeTheSteer(t *testing.T) {
	m := submitFS(t, workingFS(t, &stubAgent{mode: "accept-edits", steerDelivered: true}), "also check the tests")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})

	if got := m.composer.textarea.Value(); got != "refactor the parser\nalso check the tests" {
		t.Errorf("composer = %q, want the unread prompt and then the steer back", got)
	}
}

// What was typed while the turn ran stays, after the prompt handed back.
func TestAPromptHandedBackKeepsTheDraft(t *testing.T) {
	m := workingFS(t, &stubAgent{mode: "accept-edits"})
	m.composer.textarea.SetValue("and the docs")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})

	if got := m.composer.textarea.Value(); got != "refactor the parser\nand the docs" {
		t.Errorf("composer = %q, want the prompt then the draft", got)
	}
}

// A stop from elsewhere hands back the same way: the unread prompt, the steers after it, then the draft.
func TestAStopFromElsewhereHandsBackInTheOrderSent(t *testing.T) {
	m := submitFS(t, workingFS(t, &stubAgent{mode: "accept-edits", steerDelivered: true}), "in pw code")
	m.composer.textarea.SetValue("and the docs")
	next, _ := m.Update(agentErrorMsg{Err: context.Canceled, Session: rootSessionID, Interrupted: true})
	m = next.(FSModel)

	if got := m.composer.textarea.Value(); got != "refactor the parser\nin pw code\nand the docs" {
		t.Errorf("composer = %q, want the prompt, the steer, then the draft", got)
	}
}

// esc on a child's turn hands its unread prompt back, as a stop on main's does.
func TestStoppingAChildsTurnHandsBackItsUnreadPrompt(t *testing.T) {
	m, _ := childWindowFS(t, Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}, func(m FSModel) FSModel { return m })
	m = fsKey(t, beginTurn(t, m, "check the config"), tea.KeyPressMsg{Code: tea.KeyEscape})

	if got := m.composer.textarea.Value(); got != "check the config" {
		t.Errorf("composer = %q, want the child's unread prompt back", got)
	}
	if transcriptHas(m.cur().items, "check the config") {
		t.Errorf("the child's transcript still shows the stopped prompt:\n%s", itemTexts(m, m.cur()))
	}
}

// A prompt that waited on an allocation becomes the turn's own once the pick starts it.
func TestAStopAfterAnAllocationPickHandsThePromptBack(t *testing.T) {
	u, _ := deferredTurnFS(t, &stubAgent{mode: "accept-edits"}, "audit the config loader").Update(prodAllocation)
	m := fsKey(t, fsKey(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyEnter}), tea.KeyPressMsg{Code: tea.KeyEscape})

	if got := m.composer.textarea.Value(); got != "audit the config loader" {
		t.Errorf("composer = %q, want the unread prompt back", got)
	}
	if transcriptHas(m.cur().items, "audit the config loader") {
		t.Errorf("the stopped prompt stayed:\n%s", itemTexts(m, m.cur()))
	}
}

// A dismissed pick runs no turn, so a daemon-started turn after it has no prompt of this window's to take back.
func TestADismissedAllocationPickLeavesNothingForALaterStop(t *testing.T) {
	tookBack := false
	u, _ := deferredTurnFS(t, &stubAgent{mode: "accept-edits"}, "audit the config loader").Update(prodAllocation)
	m := fsKey(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyEscape})
	m.composer.clearDraft()
	next, _ := m.Update(TurnStartedMsg{Session: rootSessionID, Events: make(chan any), Cancel: func() {}, TakeBack: func() { tookBack = true }})
	m = endStoppedTurn(t, fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyEscape}))

	if tookBack || m.composer.textarea.Value() != "" {
		t.Errorf("the stop took a prompt back: through the daemon %v, composer %q", tookBack, m.composer.textarea.Value())
	}
	if !transcriptHas(m.cur().items, "audit the config loader") || !hasNotice(m.cur().items, interruptedNotice) {
		t.Errorf("want the earlier echo kept and the turn marked interrupted:\n%s", itemTexts(m, m.cur()))
	}
}

// A turn no prompt started, here a `!` command's, has nothing to hand back, least of all an earlier prompt.
func TestStoppingATurnWithNoPromptHandsNothingBack(t *testing.T) {
	m := workingFS(t, &stubAgent{mode: "accept-edits"})
	next, _ := m.Update(agentTurnDoneMsg{Content: "done", Session: rootSessionID})
	m = next.(FSModel)
	run := m.cur().beginShell("go test ./...", func() {})
	next, _ = m.Update(shellResultMsg{from: m.cur(), run: run, output: "FAIL\n", recorded: true, reply: shellReply()})
	m = next.(FSModel)

	m = endStoppedTurn(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape}))
	if got := m.composer.textarea.Value(); got != "" {
		t.Errorf("composer = %q, want it left empty", got)
	}
	if !transcriptHas(m.cur().items, "refactor the parser") || !hasNotice(m.cur().items, interruptedNotice) {
		t.Errorf("want the earlier prompt kept and the turn marked interrupted:\n%s", itemTexts(m, m.cur()))
	}
}

// A prompt handed back to a window off screen waits in its draft, so nothing typed is lost.
func TestAPromptHandedBackOffScreenWaitsInItsDraft(t *testing.T) {
	m, _ := childWindowFS(t, Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}, func(m FSModel) FSModel {
		m = readPrompt(t, beginTurn(t, m, "refactor the parser"))
		m.cur().queued = []string{"also fix the docs"}
		return m
	})
	next, cmd := m.Update(agentTurnDoneMsg{Content: "done", Session: rootSessionID})
	m = deliverStart(t, next.(FSModel), cmd)
	next, _ = m.Update(agentErrorMsg{Err: context.Canceled, Session: rootSessionID, Interrupted: true})
	m = next.(FSModel)

	root := m.session(rootSessionID)
	if root.draft != "also fix the docs" || transcriptHas(root.items, "also fix the docs") {
		t.Errorf("main's draft = %q; want the queued message back there and gone from the transcript:\n%s", root.draft, itemTexts(m, root))
	}
	if got := m.composer.textarea.Value(); got != "" {
		t.Errorf("the viewed window's input = %q, want it left alone", got)
	}
}

// A peer's prompt the model never read leaves this window's transcript too, and this window's input alone.
// A stop from here tells the daemon so through the watched turn's take-back.
func TestAStopTakesAPeersUnreadPromptOutOfTheTranscript(t *testing.T) {
	for name, tc := range map[string]struct {
		stop         tea.Msg
		wantTakeBack bool
	}{
		"esc here":                 {tea.KeyPressMsg{Code: tea.KeyEscape}, true},
		"a stop from another view": {agentErrorMsg{Err: context.Canceled, Session: rootSessionID, Interrupted: true}, false},
	} {
		tookBack := false
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
		for _, msg := range []tea.Msg{
			ForeignMessageMsg{Session: rootSessionID, Text: "audit the repo"},
			TurnStartedMsg{Session: rootSessionID, Events: make(chan any), Cancel: func() {}, TakeBack: func() { tookBack = true }},
			tc.stop,
		} {
			next, _ := m.Update(msg)
			m = next.(FSModel)
		}
		if transcriptHas(m.cur().items, "audit the repo") {
			t.Errorf("%s: the peer's unread prompt stayed:\n%s", name, itemTexts(m, m.cur()))
		}
		if got := m.composer.textarea.Value(); got != "" {
			t.Errorf("%s: composer = %q, want it left alone", name, got)
		}
		if tookBack != tc.wantTakeBack {
			t.Errorf("%s: took the prompt back through the daemon = %v, want %v", name, tookBack, tc.wantTakeBack)
		}
	}
}

// A stopped turn's late end, read after the prompt is resent, leaves the resent turn running.
func TestAStoppedTurnsLateEndLeavesTheResentTurnRunning(t *testing.T) {
	stopped, resent := make(chan any, 1), make(chan any, 1)
	stub := &stubAgent{mode: "accept-edits", turnChans: []chan any{stopped, resent}}
	m := beginTurn(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24), "use a worktree")
	waiting := readNextAgentEvent(stopped, rootSessionID)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	m = beginTurn(t, m, m.composer.textarea.Value())

	stopped <- testStreamEvent{typ: "error", content: "context canceled", interrupted: true}
	next, _ := m.Update(waiting())
	m = next.(FSModel)
	resent <- testStreamEvent{typ: "chunk", content: "Creating the worktree."}
	next, _ = m.Update(readNextAgentEvent(resent, rootSessionID)())
	m = next.(FSModel)

	requirePhase(t, m, phaseTurn)
	if err := stub.turnCtxs[1].Err(); err != nil {
		t.Errorf("the resent turn was stopped: %v", err)
	}
	if got := m.composer.textarea.Value(); got != "" {
		t.Errorf("composer = %q, want the resent prompt left sent", got)
	}
	if !transcriptHas(m.cur().items, "use a worktree") {
		t.Errorf("the resent prompt left the transcript:\n%s", itemTexts(m, m.cur()))
	}
	if s := m.cur().streaming; s == nil || !strings.Contains(s.raw, "Creating the worktree.") {
		t.Error("the resent turn's reply is not drawn")
	}
}

// A stopped send whose start arrives after the resend was armed must not open, or its end stops the resend.
func TestAStoppedSendsLateStartLeavesTheResentTurnRunning(t *testing.T) {
	stopped, resent := make(chan any, 1), make(chan any, 1)
	stub := &stubAgent{mode: "accept-edits", turnChans: []chan any{stopped, resent}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.composer.textarea.SetValue("use a worktree")
	next, send := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyEscape})
	next, resend := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)

	stopped <- testStreamEvent{typ: "error", content: "context canceled", interrupted: true}
	for _, msg := range collectCmdMsgs(send) {
		if started, ok := msg.(agentStartedMsg); ok {
			next, cmd := m.Update(started)
			m = next.(FSModel)
			for _, read := range collectCmdMsgs(cmd) {
				next, _ = m.Update(read)
				m = next.(FSModel)
			}
		}
	}
	m = deliverStart(t, m, resend)

	requirePhase(t, m, phaseTurn)
	if err := stub.turnCtxs[1].Err(); err != nil {
		t.Errorf("the resent turn was stopped: %v", err)
	}
	if got := m.composer.textarea.Value(); got != "" {
		t.Errorf("composer = %q, want the resent prompt left sent", got)
	}
}

// A turn start the window declines is still read to its end, or the session's whole feed stalls behind it.
func TestADeclinedTurnStartIsStillRead(t *testing.T) {
	for name, session := range map[string]string{
		"after a stop":              rootSessionID,
		"for a dismissed child row": "task-9",
	} {
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
		events := make(chan any)
		m.Update(agentStartedMsg{events: events, session: session})

		select {
		case events <- testStreamEvent{typ: "chunk", content: "nobody reads this"}:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the declined turn's channel is not read", name)
		}
	}
}

// A peer's message echoed while this window still holds its own turn starts no turn here, so a stop leaves it.
func TestAPeersPromptDuringThisWindowsTurnIsNotItsToTakeBack(t *testing.T) {
	m := workingFS(t, &stubAgent{mode: "accept-edits"})
	next, _ := m.Update(ForeignMessageMsg{Session: rootSessionID, Text: "audit the repo"})
	m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyEscape})

	if !transcriptHas(m.cur().items, "audit the repo") {
		t.Errorf("the stop took the peer's message out:\n%s", itemTexts(m, m.cur()))
	}
	if got := m.composer.textarea.Value(); got != "refactor the parser" {
		t.Errorf("composer = %q, want this window's own unread prompt back", got)
	}
}

func requireTurnRunning(t *testing.T, stub *stubAgent, m FSModel) {
	t.Helper()
	if err := stub.turnCtxs[0].Err(); err != nil {
		t.Fatalf("the turn stopped: %v", err)
	}
	requirePhase(t, m, phaseTurn)
}

func TestCtrlCDuringATurnAsksWhatHappensToIt(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := askAboutTurn(t, stub)

	requireTurnRunning(t, stub, m)
	// ctrl+c takes the prompt back, so the activity line must not offer it as the way to stop.
	if line := ansi.Strip(m.activityView()); strings.Contains(line, "to interrupt") {
		t.Errorf("activity line = %q, want no key under the prompt", line)
	}
	footer := footerText(m)
	for _, want := range []string{
		"Task is still running",
		"Choose what happens to the current task.",
		"1. Cancel task        Stop the current task and stay in pw code",
		"2. Run in background  Exit pw code and leave the task running",
		"3. Exit               Stop the current task and exit pw code",
	} {
		if !strings.Contains(footer, want) {
			t.Errorf("the prompt is missing %q:\n%s", want, footer)
		}
	}
}

func TestCancelTaskStopsTheTurnAndStays(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := fsKey(t, readPrompt(t, workingFS(t, stub)), ctrlC)
	m, msgs := choose(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m = endStoppedTurn(t, m)

	if stub.turnCtxs[0].Err() == nil {
		t.Fatal("Cancel task left the turn running")
	}
	if m.quitting || quits(msgs) {
		t.Fatal("Cancel task left pw code")
	}
	requirePhase(t, m, phaseIdle)
	if m.host.owner() != nil || !m.composer.textarea.Focused() || m.composer.textarea.Value() != "" {
		t.Errorf("input did not come back as it was: owner %T, composer focused %v, holding %q", m.host.owner(), m.composer.textarea.Focused(), m.composer.textarea.Value())
	}
	if !hasNotice(m.cur().items, interruptedNotice) {
		t.Error("the transcript does not say the turn was interrupted")
	}
}

func TestRunInBackgroundLeavesTheTurnRunning(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := fsKey(t, askAboutTurn(t, stub), tea.KeyPressMsg{Code: tea.KeyDown})
	m, msgs := choose(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if !m.quitting || !quits(msgs) {
		t.Fatal("Run in background did not leave")
	}
	requireTurnRunning(t, stub, m)
	if m.ExitStoppedTurn() {
		t.Error("the exit message would say the turn was stopped")
	}
}

func TestExitStopsTheTurnThenLeaves(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m, msgs := choose(t, askAboutTurn(t, stub), tea.KeyPressMsg{Code: '3', Text: "3"})

	if stub.turnCtxs[0].Err() == nil {
		t.Fatal("Exit left the turn running")
	}
	if !m.quitting || !quits(msgs) || !m.ExitStoppedTurn() {
		t.Fatalf("Exit did not leave saying the turn stopped: quitting %v, stopped %v", m.quitting, m.ExitStoppedTurn())
	}
}

// stoppedForExit returns the message the goal's pause ends with.
func stoppedForExit(t *testing.T, msgs []tea.Msg) stoppedForExitMsg {
	t.Helper()
	for _, msg := range msgs {
		if stopped, ok := msg.(stoppedForExitMsg); ok {
			return stopped
		}
	}
	t.Fatalf("Exit never left: %v", msgs)
	return stoppedForExitMsg{}
}

// A goal left active would start its next turn once pw code is gone.
func TestExitPausesAnActiveGoal(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
	m, msgs := choose(t, askAboutTurn(t, stub), tea.KeyPressMsg{Code: '3', Text: "3"})

	if !slices.Equal(stub.goalCommands, []string{"pause"}) {
		t.Fatalf("goal commands %v; want the pause", stub.goalCommands)
	}
	next, cmd := m.Update(stoppedForExit(t, msgs))
	if m = next.(FSModel); !m.quitting || !quits(collectCmdMsgs(cmd)) || !m.ExitStoppedTurn() {
		t.Fatalf("Exit did not leave after the pause: quitting %v, stopped %v", m.quitting, m.ExitStoppedTurn())
	}
}

// The pause is a round trip, and what lands meanwhile must not send the queue.
func TestExitSendsNothingQueuedWhileTheGoalPauses(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
	m := fsKey(t, submitFS(t, workingFS(t, stub), "also fix the docs"), ctrlC)
	m, msgs := choose(t, m, tea.KeyPressMsg{Code: '2', Text: "2"})

	next, cmd := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	collectCmdMsgs(cmd)
	next, _ = next.(FSModel).Update(stoppedForExit(t, msgs))
	if !next.(FSModel).quitting {
		t.Fatal("Exit did not leave after the pause")
	}
	if !slices.Equal(stub.turnPrompts, []string{"refactor the parser"}) {
		t.Errorf("sent %q, want only the stopped turn's prompt", stub.turnPrompts)
	}
}

// Staying, the turn is stopped as by Cancel task, so what waited behind it goes back to the composer.
func TestExitStaysWhenTheGoalWontPause(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c", goalErr: errors.New("daemon unreachable")}
	m := fsKey(t, submitFS(t, workingFS(t, stub), "also fix the docs"), ctrlC)
	m, msgs := choose(t, m, tea.KeyPressMsg{Code: '2', Text: "2"})

	for _, msg := range msgs {
		next, cmd := m.Update(msg)
		m = next.(FSModel)
		collectCmdMsgs(cmd)
	}
	if m.quitting || m.host.owner() != nil || !m.composer.textarea.Focused() {
		t.Fatalf("quitting %v, owner %T, composer focused %v; want to stay at the composer", m.quitting, m.host.owner(), m.composer.textarea.Focused())
	}
	if !transcriptHas(m.cur().items, "Could not pause the goal: daemon unreachable") {
		t.Error("the transcript does not say the goal is still active")
	}
	if !slices.Equal(stub.turnPrompts, []string{"refactor the parser"}) {
		t.Errorf("sent %q, want only the stopped turn's prompt", stub.turnPrompts)
	}
	if got := m.composer.textarea.Value(); got != "refactor the parser\nalso fix the docs" {
		t.Errorf("composer = %q, want the unread prompt and the queued message back", got)
	}
}

func TestCtrlCDuringATurnClearsADraftFirst(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := workingFS(t, stub)
	m.composer.textarea.SetValue("also update the changelog")

	m = fsKey(t, m, ctrlC)
	if m.composer.textarea.Value() != "" || m.host.owner() != nil {
		t.Fatalf("draft %q, owner %T; want the draft cleared and no prompt", m.composer.textarea.Value(), m.host.owner())
	}
	requireTurnRunning(t, stub, m)
	requireSurface[*runningTaskSurface](t, fsKey(t, m, ctrlC))
}

func TestLeavingLosesWorkOnlyThisProcessHolds(t *testing.T) {
	for name, c := range map[string]struct {
		hold func(m *FSModel, child *agentSession)
		want bool
	}{
		"nothing":                         {func(*FSModel, *agentSession) {}, false},
		"a queued message":                {func(_ *FSModel, s *agentSession) { s.queued = []string{"also fix the docs"} }, true},
		"a running ! command":             {func(_ *FSModel, s *agentSession) { s.beginShell("make test", func() {}) }, false},
		"a compaction":                    {func(_ *FSModel, s *agentSession) { s.compaction = &compactItem{} }, true},
		"a prompt waiting on allocations": {func(m *FSModel, _ *agentSession) { m.pendingPrompt = promptSpec{text: "deploy it"} }, true},
		"a ! command behind another": {func(m *FSModel, s *agentSession) {
			m.sessions[0].beginShell("make", func() {})
			s.beginShell("make test", func() {})
		}, true},
	} {
		m, _ := childWindowFS(t, Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}, func(m FSModel) FSModel { return m })
		c.hold(&m, m.sessions[len(m.sessions)-1])
		if got := m.leavingLosesWork(); got != c.want {
			t.Errorf("%s in a child window: leavingLosesWork = %v, want %v", name, got, c.want)
		}
	}
}

// shellFS runs a `!` the test can see stopped.
func shellFS(t *testing.T, stub *stubAgent) (FSModel, *bool) {
	t.Helper()
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	stopped := new(bool)
	m.cur().beginShell("sleep 30", func() { *stopped = true })
	return m, stopped
}

// ctrl+c during a `!` asks what happens to it, as during a turn, and Cancel task stops the command.
func TestCancelTaskStopsTheShellAndStays(t *testing.T) {
	m, stopped := shellFS(t, &stubAgent{mode: "accept-edits"})
	m, msgs := choose(t, fsKey(t, m, ctrlC), tea.KeyPressMsg{Code: tea.KeyEnter})
	if !*stopped || m.quitting || quits(msgs) {
		t.Errorf("stopped %v, quitting %v; want the command stopped and the window kept", *stopped, m.quitting)
	}
	requirePhase(t, m, phaseIdle)
}

// Run in background moves a running `!` to the background shells and leaves once its run lands; one that hasn't started keeps the window.
func TestRunInBackgroundMovesAShellBeforeLeaving(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", shellDetaches: true}
	m, stopped := shellFS(t, stub)
	run := m.cur().shell
	m, msgs := choose(t, fsKey(t, m, ctrlC), tea.KeyPressMsg{Code: '2', Text: "2"})
	if stub.shellsDetached != 1 || m.quitting || quits(msgs) {
		t.Fatalf("detached %d times, quitting %v; want the command moved and the window waiting for it", stub.shellsDetached, m.quitting)
	}
	next, cmd := m.Update(shellResultMsg{from: m.cur(), run: run, output: "Command was moved to the background", recorded: true})
	if m = next.(FSModel); !m.quitting || !quits(collectCmdMsgs(cmd)) || m.ExitMovedShell() != "sleep 30" || *stopped {
		t.Errorf("quitting %v, moved %q, stopped %v; want to leave naming the command, still running", m.quitting, m.ExitMovedShell(), *stopped)
	}

	m, _ = shellFS(t, &stubAgent{mode: "accept-edits"})
	m, msgs = choose(t, fsKey(t, m, ctrlC), tea.KeyPressMsg{Code: '2', Text: "2"})
	if m.quitting || quits(msgs) || !hasNotice(m.cur().items, "Could not move the command to the background: it is still waiting for the turn ahead of it") {
		t.Errorf("with nothing moved: quitting %v; want the window kept, saying why:\n%s", m.quitting, itemTexts(m, m.cur()))
	}
}

// Exit stops every running `!` before leaving, so none that finishes in the moment before gets a reply.
func TestExitStopsAShellThenLeaves(t *testing.T) {
	m, stopped := shellFS(t, &stubAgent{mode: "accept-edits"})
	m, msgs := choose(t, fsKey(t, m, ctrlC), tea.KeyPressMsg{Code: '3', Text: "3"})
	if !*stopped || !quits(msgs) || m.ExitMovedShell() != "" {
		t.Errorf("stopped %v, quits %v, moved %q; want the command stopped and the window gone", *stopped, quits(msgs), m.ExitMovedShell())
	}
}

func TestRunInBackgroundIsNotOfferedWhenLeavingLosesWork(t *testing.T) {
	m := fsKey(t, submitFS(t, workingFS(t, &stubAgent{mode: "accept-edits"}), "/compact"), ctrlC)

	footer := footerText(m)
	if strings.Contains(footer, "Run in background") || !strings.Contains(footer, "2. Exit") {
		t.Fatalf("the prompt offers to leave the queue behind:\n%s", footer)
	}
	if m = fsKey(t, m, tea.KeyPressMsg{Code: '3', Text: "3"}); m.host.owner() == nil {
		t.Fatal("3 chose an option the prompt doesn't have")
	}
}

// What waited behind the turn would run with nobody there.
func TestExitSendsNothingQueued(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := fsKey(t, submitFS(t, workingFS(t, stub), "also fix the docs"), ctrlC)

	m, msgs := choose(t, m, tea.KeyPressMsg{Code: '2', Text: "2"})
	if !m.quitting || !quits(msgs) {
		t.Fatalf("Exit never left: %v", msgs)
	}
	next, cmd := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	collectCmdMsgs(cmd)
	if !slices.Equal(stub.turnPrompts, []string{"refactor the parser"}) {
		t.Errorf("sent %q, want only the stopped turn's prompt", stub.turnPrompts)
	}
	requirePhase(t, next.(FSModel), phaseIdle)
}

// The exit message speaks for main, which keeps working when a child's turn is the one stopped.
func TestExitFromAChildWindowLeavesMainToTheExitMessage(t *testing.T) {
	m, child := childWindowFS(t, Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}, func(m FSModel) FSModel { return m })
	m = fsKey(t, beginTurn(t, m, "check the config"), ctrlC)

	m, msgs := choose(t, m, tea.KeyPressMsg{Code: '3', Text: "3"})
	if child.turnCtxs[0].Err() == nil {
		t.Fatal("Exit left the child's turn running")
	}
	if !m.quitting || !quits(msgs) {
		t.Fatalf("Exit never left: %v", msgs)
	}
	if m.ExitStoppedTurn() {
		t.Error("the exit message would say main's turn was stopped")
	}
}

func TestTheRunningTaskPromptClosesWithoutStopping(t *testing.T) {
	for name, k := range map[string]tea.KeyPressMsg{"esc": {Code: tea.KeyEscape}, "ctrl+c": ctrlC} {
		stub := &stubAgent{mode: "accept-edits"}
		m, msgs := choose(t, askAboutTurn(t, stub), k)

		if m.host.owner() != nil || m.quitting || quits(msgs) {
			t.Errorf("%s: owner %T, quitting %v; want the prompt closed", name, m.host.owner(), m.quitting)
		}
		requireTurnRunning(t, stub, m)
	}
}

func TestCancelTaskAfterTheTurnEndedStopsNothing(t *testing.T) {
	m := askAboutTurn(t, &stubAgent{mode: "accept-edits"})
	next, _ := m.Update(agentTurnDoneMsg{Content: "done", Session: rootSessionID})

	m, _ = choose(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyEnter})
	if hasNotice(m.cur().items, interruptedNotice) || hasNotice(m.cur().items, unrecordedInterruptNotice) {
		t.Error("a finished turn was reported interrupted")
	}
	if m.host.owner() != nil || !m.composer.textarea.Focused() {
		t.Errorf("input did not come back: owner %T, composer focused %v", m.host.owner(), m.composer.textarea.Focused())
	}
}

func TestExitAfterTheTurnEndedJustLeaves(t *testing.T) {
	m := askAboutTurn(t, &stubAgent{mode: "accept-edits"})
	next, _ := m.Update(agentTurnDoneMsg{Content: "done", Session: rootSessionID})

	m, msgs := choose(t, next.(FSModel), tea.KeyPressMsg{Code: '3', Text: "3"})
	if !m.quitting || !quits(msgs) || m.ExitStoppedTurn() {
		t.Fatalf("quitting %v, stopped %v; want a plain exit", m.quitting, m.ExitStoppedTurn())
	}
}

func TestExitDuringARoundTripCommandStopsNoTurn(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", slashResult: "the answer", slashWait: release}}), 80, 24)
	m.composer.textarea.SetValue("/recap")
	m = fsKey(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}), ctrlC)
	requireSurface[*runningTaskSurface](t, m)

	m, msgs := choose(t, m, tea.KeyPressMsg{Code: '3', Text: "3"})
	if !m.quitting || !quits(msgs) || m.ExitStoppedTurn() {
		t.Fatalf("quitting %v, stopped %v; want an exit that stopped no turn", m.quitting, m.ExitStoppedTurn())
	}
}

// A goal checked between turns would start the next one once pw code is gone.
func TestExitAfterTheTurnEndedPausesAnActiveGoal(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "c"}
	next, _ := askAboutTurn(t, stub).Update(agentTurnDoneMsg{Content: "done", Session: rootSessionID})

	m, msgs := choose(t, next.(FSModel), tea.KeyPressMsg{Code: '3', Text: "3"})
	if !slices.Equal(stub.goalCommands, []string{"pause"}) {
		t.Fatalf("goal commands %v; want the pause", stub.goalCommands)
	}
	next, cmd := m.Update(stoppedForExit(t, msgs))
	if m = next.(FSModel); !m.quitting || !quits(collectCmdMsgs(cmd)) || m.ExitStoppedTurn() {
		t.Fatalf("quitting %v, stopped %v; want an exit that stopped no turn", m.quitting, m.ExitStoppedTurn())
	}
}

func TestRunInBackgroundLeavesAWaitingApprovalUnanswered(t *testing.T) {
	m := askAboutTurn(t, &stubAgent{mode: "accept-edits"})
	ch := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf build", Session: rootSessionID, Result: ch})

	m, msgs := choose(t, next.(FSModel), tea.KeyPressMsg{Code: '2', Text: "2"})
	if !m.quitting || !quits(msgs) {
		t.Fatal("Run in background did not leave")
	}
	select {
	case r := <-ch:
		t.Fatalf("leaving answered the waiting approval: %+v", r)
	default:
	}
}

// Under a surface, ctrl+c is the only key that reaches the turn, and the surface stays.
func TestCtrlCUnderASurfaceAsksOverIt(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := fsKey(t, submitFS(t, workingFS(t, stub), "/mcp"), ctrlC)
	requireSurface[*runningTaskSurface](t, m)

	m, _ = choose(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*mcpSurface](t, m)
	requirePhase(t, m, phaseIdle)
	if m.exitArmed {
		t.Error("the ctrl+c that stopped the turn also armed exit")
	}
}
