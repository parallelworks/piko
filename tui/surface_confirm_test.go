package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

func confirmOnScreen(t *testing.T, m FSModel, req ConfirmRequestMsg) FSModel {
	t.Helper()
	if req.Result == nil {
		req.Result = make(chan ConfirmResult, 1)
	}
	next, _ := m.Update(req)
	m = next.(FSModel)
	requireSurface[*confirmPrompt](t, m)
	return m
}

func confirmShown(m FSModel) *confirmPrompt {
	c, _ := m.host.owner().(*confirmPrompt)
	return c
}

func testConfirm(req ConfirmRequestMsg) (*confirmPrompt, chan ConfirmResult) {
	result := make(chan ConfirmResult, 1)
	req.Result = result
	return newConfirmPrompt(req, "audit", &stubAgent{mode: "accept-edits"}), result
}

func pressConfirm(c *confirmPrompt, codes ...rune) (surfaceResult, tea.Cmd) {
	var res surfaceResult
	var cmd tea.Cmd
	for _, code := range codes {
		res, cmd = c.update(tea.KeyPressMsg{Code: code})
	}
	return res, cmd
}

func TestConfirmPromptAnswersWithTheRowUnderTheCursor(t *testing.T) {
	for _, tc := range []struct {
		name    string
		keys    []rune
		allowed bool
	}{
		{"allow", []rune{tea.KeyEnter}, true},
		{"deny", []rune{tea.KeyDown, tea.KeyEnter}, false},
		{"esc", []rune{tea.KeyEscape}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, result := testConfirm(ConfirmRequestMsg{Command: "rm -rf build", Reason: "recursive/force delete", Session: "task-1"})
			res, _ := pressConfirm(c, tc.keys...)
			if r := <-result; r.Allowed != tc.allowed {
				t.Errorf("answered %+v, want allowed=%v", r, tc.allowed)
			}
			d, ok := res.intent.(confirmDecisionMsg)
			if !res.close || !ok || d.approved != tc.allowed || d.command != "rm -rf build" || d.session != "task-1" {
				t.Errorf("result = %+v, want the prompt closed with its decision for the root to note", res)
			}
		})
	}
}

// ctrl+c stops whoever asked, which may not be the window on screen.
func TestConfirmPromptCtrlCStopsTheAsker(t *testing.T) {
	c, result := testConfirm(ConfirmRequestMsg{Command: "rm -rf build", Session: "task-1"})
	res, _ := c.interrupt()
	if r := <-result; r.Allowed {
		t.Errorf("ctrl+c answered %+v, want a denial", r)
	}
	if stop, ok := res.intent.(stopPromptOwnerMsg); !res.close || !ok || stop.session != "task-1" {
		t.Errorf("result = %+v, want the prompt closed and task-1 stopped", res)
	}
}

func TestConfirmPromptLeavesPageKeysToTheTranscript(t *testing.T) {
	c, result := testConfirm(ConfirmRequestMsg{Command: "rm -rf build"})
	pressConfirm(c, tea.KeyDown)
	res, _ := c.update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if res.page != "pgup" || c.picker.cursor != 1 || len(result) != 0 {
		t.Errorf("pgup: page %q, cursor %d, answered %d; want the transcript paged and the prompt untouched", res.page, c.picker.cursor, len(result))
	}
}

// A paste lands in the row being typed, so a stray one on an option answers nothing.
func TestConfirmPromptPastesIntoItsTypedRows(t *testing.T) {
	c, result := testConfirm(ConfirmRequestMsg{Command: "rm -rf build"})
	c.paste("keep the build dir")
	if c.feedback.value() != "" || len(result) != 0 {
		t.Fatalf("a paste on an option reached the feedback row (%q) or answered", c.feedback.value())
	}
	pressConfirm(c, tea.KeyDown, tea.KeyDown)
	c.paste("keep the build dir\nand the cache")
	if got := c.feedback.value(); got != "keep the build dir\nand the cache" {
		t.Errorf("feedback row = %q, want the paste with its newline", got)
	}

	rules, _ := testConfirm(ConfirmRequestMsg{Command: "pnpm --version", Reason: permissions.ShellConfirmReason})
	pressConfirm(rules, tea.KeyDown)
	rules.paste(" run lint")
	if got := rules.rules.Value(); got != "pnpm * run lint" {
		t.Errorf("rule row = %q, want the paste appended", got)
	}
}

// The asker is named where the user is, not in its own window.
func TestConfirmPromptNamesTheAskerAwayFromItsWindow(t *testing.T) {
	for _, tc := range []struct{ viewed, want string }{{"task-1", ""}, {rootSessionID, "audit"}} {
		c, _ := testConfirm(ConfirmRequestMsg{Command: "rm -rf build", Session: "task-1"})
		c.update(promptShownMsg{viewed: tc.viewed})
		if c.agent != tc.want {
			t.Errorf("shown in %s's window: agent %q, want %q", tc.viewed, c.agent, tc.want)
		}
	}
}

func TestConfirmPromptCountsTheRequestsBehindIt(t *testing.T) {
	c, _ := testConfirm(ConfirmRequestMsg{Command: "rm -rf build"})
	c.update(promptsWaitingMsg{n: 2})
	if view := ansi.Strip(c.view(80, 22)); !strings.Contains(view, "(2 more request(s) waiting)") {
		t.Errorf("view does not count the requests behind it:\n%s", view)
	}
}

func TestConfirmPromptAnswerKeys(t *testing.T) {
	c, _ := testConfirm(ConfirmRequestMsg{Command: "rm -rf build"})
	for code, want := range map[rune]bool{tea.KeyEnter: true, tea.KeyEscape: true, tea.KeyDown: false, 'y': false} {
		if got := c.answerKey(tea.KeyPressMsg{Code: code}); got != want {
			t.Errorf("answerKey(%q) = %v, want %v", code, got, want)
		}
	}
}

// Only a request that rode a turn's stream holds that stream up while it waits.
func TestConfirmPromptChain(t *testing.T) {
	inBand, _ := testConfirm(ConfirmRequestMsg{Command: "ls", Session: rootSessionID})
	outOfBand, _ := testConfirm(ConfirmRequestMsg{Command: "ls", Session: "task-1", Agent: "audit"})
	if inBand.chain() != rootSessionID || outOfBand.chain() != "" {
		t.Errorf("chain = %q and %q, want the in-band request's session and none", inBand.chain(), outOfBand.chain())
	}
}

// The viewed `!` keeps the screen until it ends, so a prompt waits for it.
func TestFSConfirmWaitsForTheViewedShell(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	run := m.cur().beginShell("make test", func() {})
	next, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf build", Agent: "bg", Session: "task-1", Result: make(chan ConfirmResult, 1)})
	if m = next.(FSModel); m.host.owner() != nil {
		t.Fatalf("%T took the screen from the running `!`", m.host.owner())
	}
	next, _ = m.Update(shellResultMsg{from: m.cur(), run: run, output: "ok\n"})
	requireSurface[*confirmPrompt](t, next.(FSModel))
}

// Stopping every session takes their prompts with it, on screen or waiting, and hands input back.
func TestFSStopAllTakesThePromptsWithIt(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	child := &agentSession{id: "task-1", name: "worker", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID[child.id] = child
	// The root's on screen, so only the stop-all, not a child row's dismissal, can take it.
	shown, queued := make(chan ConfirmResult, 1), make(chan ConfirmResult, 1)
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "a", Session: rootSessionID, Result: shown})
	next, _ := m.Update(ConfirmRequestMsg{Command: "b", Agent: "worker", Session: "task-1", Result: queued})
	m = next.(FSModel)

	m.stopAllSessions(true)
	for name, ch := range map[string]chan ConfirmResult{"shown": shown, "queued": queued} {
		if len(ch) != 1 || (<-ch).Allowed {
			t.Errorf("the %s prompt was not denied", name)
		}
	}
	if m.host.prompting() || !m.textarea.Focused() {
		t.Errorf("prompting %v, composer focused %v; want the prompts gone and input handed back", m.host.prompting(), m.textarea.Focused())
	}
}

// A queued request answered elsewhere leaves at once, and the turn stream it held up moves on.
func TestFSQueuedConfirmAnsweredElsewhereLeavesAtOnce(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	child := &agentSession{id: "task-1", name: "worker", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
	stream := make(chan any, 1)
	child.openTurn(stream)
	m.sessions = append(m.sessions, child)
	m.sessionByID[child.id] = child
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "a", Agent: "other", Session: "task-2"})
	done, result := make(chan struct{}), make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "b", Session: "task-1", Result: result, Done: done})
	if m = next.(FSModel); waitingRequests(m) != 1 {
		t.Fatalf("the prompt on screen counts %d waiting, want the queued request", waitingRequests(m))
	}

	close(done)
	stream <- ConfirmRequestMsg{Command: "next"}
	next, cmd := m.Update(approvalResolvedMsg{done: done})
	if m = next.(FSModel); waitingRequests(m) != 0 || len(result) != 0 {
		t.Errorf("waiting %d, answered %d; want the request gone without an answer from here", waitingRequests(m), len(result))
	}
	requireConfirm(t, m, "a")
	if !slices.ContainsFunc(collectCmdMsgs(cmd), func(msg tea.Msg) bool {
		next, ok := msg.(ConfirmRequestMsg)
		return ok && next.Command == "next"
	}) {
		t.Error("the turn stream the request rode in on stayed parked")
	}
}

// A pasted image has no place in a prompt's typed row, and the composer behind it isn't taking input.
func TestFSImagePasteUnderAPromptReachesNothing(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "rm -rf build"})
	for range 2 {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	next, _ := m.Update(tea.PasteMsg{Content: imagePasteMarkerPrefix + "/tmp/shot.png"})
	if got := confirmShown(next.(FSModel)).feedback.value(); got != "" {
		t.Errorf("the image marker landed in the feedback row as %q", got)
	}
}

// A root interrupt takes its inline children's prompts; a background child runs on with its own.
func TestFSRootInterruptTakesItsInlineChildsPrompts(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m = beginTurn(t, m, "audit the repo")
	for _, s := range []*agentSession{
		{id: "task-1", name: "inline", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true},
		{id: "task-2", name: "bg", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true, background: true},
	} {
		m.sessions = append(m.sessions, s)
		m.sessionByID[s.id] = s
	}
	m.host.open(&fakeSurface{name: "panel"})
	inline, background := make(chan ConfirmResult, 1), make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "a", Agent: "inline", Session: "task-1", Result: inline})
	next, _ = next.(FSModel).Update(ConfirmRequestMsg{Command: "b", Agent: "bg", Session: "task-2", Result: background})
	m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})

	if len(inline) != 1 || (<-inline).Allowed {
		t.Error("the inline child's prompt outlived the interrupt that stopped it")
	}
	if len(background) != 0 {
		t.Error("the root interrupt answered the background child's prompt")
	}
	if p := m.host.waitingPrompt(); p == nil || p.session() != "task-2" {
		t.Errorf("waiting prompt = %v, want the background child's", p)
	}
}

// A request holds its turn's stream until it shows, or until it's dropped as resolved before it could.
func TestFSRequestMovesItsTurnStreamOn(t *testing.T) {
	dead := make(chan struct{})
	close(dead)
	for _, tc := range []struct {
		name  string
		done  <-chan struct{}
		shown bool
	}{
		{"shown", nil, true},
		{"resolved before it showed", dead, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
			stream := make(chan any, 1)
			m.cur().beginTurn(func() {})
			m.cur().openTurn(stream)
			stream <- ConfirmRequestMsg{Command: "next"}
			next, cmd := m.Update(ConfirmRequestMsg{Command: "go vet ./...", Session: rootSessionID, Result: make(chan ConfirmResult, 1), Done: tc.done})
			if got := confirmShown(next.(FSModel)) != nil; got != tc.shown {
				t.Fatalf("shown = %v, want %v", got, tc.shown)
			}
			if !slices.ContainsFunc(collectCmdMsgs(cmd), func(msg tea.Msg) bool {
				next, ok := msg.(ConfirmRequestMsg)
				return ok && next.Command == "next"
			}) {
				t.Error("the turn stream the request rode in on stayed parked")
			}
		})
	}
}

// Permission requests waiting in the queue go before a question deferred behind them.
func TestFSQueuedConfirmsShowBeforeADeferredQuestion(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m = beginTurn(t, m, "deploy it")
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "make deploy", Session: rootSessionID})
	next, _ := m.Update(ConfirmRequestMsg{Command: "go vet ./...", Agent: "audit", Session: "task-1", Result: make(chan ConfirmResult, 1)})
	next, _ = next.(FSModel).Update(AskUserRequestMsg{Question: "which?", Response: make(chan AskAnswer, 1)})
	m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyEnter})
	requireConfirm(t, m, "go vet ./...")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(footerText(m), "which?") {
		t.Fatalf("the question did not follow the last request; footer:\n%s", footerText(m))
	}
}

// ctrl+c reaches the prompt, not the exit, so an exit armed just before it appeared isn't offered.
func TestFSPromptHidesAnExitArmedBeforeIt(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if !m.exitArmed {
		t.Fatal("ctrl+c on an idle, empty composer did not arm exit")
	}
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "rm -rf build", Agent: "bg", Session: "task-1"})
	if h := m.statusHint(); h != "" {
		t.Errorf("status hint under the prompt = %q, want none", h)
	}
}

// A waiting request answered elsewhere, its resolution not yet in, doesn't hold back what follows
// the prompt on screen: answering that one shows the question deferred behind both at once.
func TestFSRequestAnsweredElsewhereBeforeItsTurnHoldsNothingBack(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m = beginTurn(t, m, "deploy it")
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "make deploy", Session: rootSessionID})
	done, result := make(chan struct{}), make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "go vet ./...", Agent: "audit", Session: "task-1", Result: result, Done: done})
	next, _ = next.(FSModel).Update(AskUserRequestMsg{Question: "which?", Response: make(chan AskAnswer, 1)})
	close(done)

	m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(footerText(m), "which?") {
		t.Fatalf("the question waited behind a request already answered elsewhere; footer:\n%s", footerText(m))
	}
	if m.host.prompting() {
		t.Error("the request answered elsewhere is still queued")
	}
	if len(result) != 0 {
		t.Error("this window answered a request another window had already answered")
	}
}
