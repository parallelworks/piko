package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// requireSurface fails the test unless a T owns the footer, and returns it.
func requireSurface[T surface](t *testing.T, m FSModel) T {
	t.Helper()
	s, ok := m.host.owner().(T)
	if !ok {
		t.Fatalf("footer owner = %T, want %T", m.host.owner(), s)
	}
	return s
}

// requirePhase fails the test unless no prompt holds the footer and the viewed turn is in phase want.
func requirePhase(t *testing.T, m FSModel, want turnPhase) {
	t.Helper()
	if p := m.host.shownPrompt(); p != nil || m.cur().phase() != want {
		t.Fatalf("prompt %T on screen, turn phase %d; want none and phase %d", p, m.cur().phase(), want)
	}
}

// fakeSurface records every message it gets and answers each with result.
type fakeSurface struct {
	name   string
	result surfaceResult
	got    []tea.Msg
}

func (f *fakeSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	f.got = append(f.got, msg)
	return f.result, nil
}

func (f *fakeSurface) view(width, maxHeight int) string {
	return fmt.Sprintf("%s %dx%d", f.name, width, maxHeight)
}

type namedSurface struct{ fakeSurface }

func (n *namedSurface) id() string { return n.name }

type asyncTickMsg struct{}

func TestSurfaceHostEmptyHasNoOwner(t *testing.T) {
	var h surfaceHost
	if h.owner() != nil {
		t.Fatalf("owner = %T, want none", h.owner())
	}
	if cmd := h.broadcast(asyncTickMsg{}); cmd != nil {
		t.Error("broadcast over an empty host returned a command")
	}
}

func TestSurfaceHostOwnerIsTheLastOpened(t *testing.T) {
	var h surfaceHost
	below, top := &fakeSurface{name: "below"}, &fakeSurface{name: "top"}
	h.open(below)
	h.open(top)
	if h.owner() != top {
		t.Fatalf("owner = %v, want top", h.owner())
	}
}

func TestSurfaceHostReopenBringsTheOpenInstanceToFront(t *testing.T) {
	var h surfaceHost
	first := &namedSurface{fakeSurface{name: "mcp"}}
	h.open(first)
	h.open(&fakeSurface{name: "other"})
	h.open(&namedSurface{fakeSurface{name: "mcp"}})
	if len(h.stack) != 2 {
		t.Fatalf("stack holds %d surfaces, want 2", len(h.stack))
	}
	if h.owner() != first {
		t.Fatalf("owner = %v, want the instance already open", h.owner())
	}
}

func TestSurfaceHostCloseReturnsToTheSurfaceBelow(t *testing.T) {
	var h surfaceHost
	below := &fakeSurface{name: "below"}
	h.open(below)
	h.open(&fakeSurface{name: "top", result: surfaceResult{close: true}})
	h.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if h.owner() != below {
		t.Fatalf("owner = %v, want below", h.owner())
	}
}

func TestSurfaceHostPushOpensOnTop(t *testing.T) {
	var h surfaceHost
	picker := &fakeSurface{name: "picker"}
	h.open(&fakeSurface{name: "settings", result: surfaceResult{push: picker}})
	h.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if h.owner() != picker || len(h.stack) != 2 {
		t.Fatalf("stack = %v, want settings under picker", h.stack)
	}
}

func TestSurfaceHostBroadcastReachesEverySurface(t *testing.T) {
	var h surfaceHost
	below, top := &fakeSurface{name: "below"}, &fakeSurface{name: "top"}
	h.open(below)
	h.open(top)
	h.broadcast(asyncTickMsg{})
	for _, s := range []*fakeSurface{below, top} {
		if len(s.got) != 1 {
			t.Errorf("%s got %d messages, want 1", s.name, len(s.got))
		}
	}
}

// FSModel is copied by value, so a copy's stack changes must not reach the original.
func TestSurfaceHostCopyKeepsItsOwnStack(t *testing.T) {
	var h surfaceHost
	top := &fakeSurface{name: "top", result: surfaceResult{close: true}}
	h.open(&fakeSurface{name: "below"})
	h.open(top)
	c := h
	c.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	c.open(&fakeSurface{name: "other"})
	if len(h.stack) != 2 || h.owner() != top {
		t.Fatalf("original stack = %v, want below under top", h.stack)
	}
}

func TestSurfaceHostBudgetKeepsThreeRows(t *testing.T) {
	var h surfaceHost
	for _, tc := range []struct{ height, want int }{{24, 17}, {10, 3}, {0, 3}} {
		if got := h.budget(tc.height); got != tc.want {
			t.Errorf("budget(%d) = %d, want %d", tc.height, got, tc.want)
		}
	}
}

// fakePrompt is a prompt asked by session that answers on enter.
type fakePrompt struct {
	fakeSurface
	done      chan struct{}
	asker     string
	waiting   int
	cancelled bool
}

func newFakePrompt(name, session string) *fakePrompt {
	return &fakePrompt{name: name, done: make(chan struct{}), asker: session}
}

func (p *fakePrompt) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case promptsWaitingMsg:
		p.waiting = msg.n
		return surfaceResult{}, nil
	case promptShownMsg:
		return surfaceResult{}, nil
	}
	return p.fakeSurface.update(msg)
}

func (p *fakePrompt) resolved() <-chan struct{}          { return p.done }
func (p *fakePrompt) session() string                    { return p.asker }
func (p *fakePrompt) chain() string                      { return "" }
func (p *fakePrompt) answerKey(msg tea.KeyPressMsg) bool { return msg.Code == tea.KeyEnter }
func (p *fakePrompt) cancel()                            { p.cancelled = true }

func TestSurfaceHostPromptsShowFirstInFirstOut(t *testing.T) {
	var h surfaceHost
	first, second := newFakePrompt("first", rootSessionID), newFakePrompt("second", "task-1")
	h.enqueue(first)
	h.enqueue(second)
	if h.owner() != nil {
		t.Fatalf("owner = %v before the root showed a prompt", h.owner())
	}
	h.show(time.Now())
	if h.owner() != first {
		t.Fatalf("owner = %v, want the first prompt", h.owner())
	}
	if first.waiting != 1 {
		t.Errorf("the prompt on screen counts %d waiting behind it, want 1", first.waiting)
	}
	h.apply(first, surfaceResult{close: true})
	if h.owner() != nil || h.waitingPrompt() != second {
		t.Fatalf("after the first closed: owner %v, waiting %v; want the second waiting to be shown", h.owner(), h.waitingPrompt())
	}
	h.show(time.Now())
	if h.owner() != second || second.waiting != 0 {
		t.Fatalf("owner = %v counting %d waiting, want the second alone", h.owner(), second.waiting)
	}
}

func TestSurfaceHostPromptWaitsBehindAnOpenSurface(t *testing.T) {
	var h surfaceHost
	panel, p := &fakeSurface{name: "panel"}, newFakePrompt("confirm", rootSessionID)
	h.enqueue(p)
	h.show(time.Now())
	h.open(panel)
	if h.owner() != panel {
		t.Fatalf("owner = %v, want the surface over the prompt", h.owner())
	}
	h.apply(panel, surfaceResult{close: true})
	if h.owner() != p {
		t.Fatalf("owner = %v, want the prompt back once the surface closed", h.owner())
	}
}

func TestSurfaceHostDismissRemovesAQueuedPrompt(t *testing.T) {
	var h surfaceHost
	shown, queued := newFakePrompt("shown", rootSessionID), newFakePrompt("queued", "task-1")
	h.enqueue(shown)
	h.enqueue(queued)
	h.show(time.Now())
	if p, onScreen := h.dismiss(queued.done); p != queued || onScreen {
		t.Fatalf("dismiss = %v, %v; want the queued prompt, not on screen", p, onScreen)
	}
	if h.owner() != shown || len(h.prompts) != 1 || shown.waiting != 0 {
		t.Fatalf("owner %v with %d prompts, %d counted waiting; want the shown one alone", h.owner(), len(h.prompts), shown.waiting)
	}
	if queued.cancelled {
		t.Error("a prompt answered elsewhere was answered again here")
	}
}

func TestSurfaceHostDismissTheShownPromptLeavesTheNextWaiting(t *testing.T) {
	var h surfaceHost
	shown, next := newFakePrompt("shown", rootSessionID), newFakePrompt("next", "task-1")
	h.enqueue(shown)
	h.enqueue(next)
	h.show(time.Now())
	if p, onScreen := h.dismiss(shown.done); p != shown || !onScreen {
		t.Fatalf("dismiss = %v, %v; want the prompt on screen", p, onScreen)
	}
	if h.owner() != nil || h.waitingPrompt() != next {
		t.Fatalf("owner %v, waiting %v; want the next prompt waiting to be shown", h.owner(), h.waitingPrompt())
	}
	if p, _ := h.dismiss(nil); p != nil {
		t.Errorf("dismiss(nil) removed %v; a prompt nothing else can answer has no resolution", p)
	}
}

func TestSurfaceHostDismissWhereRemovesTheSessionsPrompts(t *testing.T) {
	var h surfaceHost
	root, child, other := newFakePrompt("root", rootSessionID), newFakePrompt("child", "task-1"), newFakePrompt("child again", "task-1")
	h.enqueue(root)
	h.enqueue(child)
	h.enqueue(other)
	h.show(time.Now())
	gone := h.dismissWhere(func(p prompt) bool { return p.session() == "task-1" })
	if len(gone) != 2 || gone[0] != child || gone[1] != other {
		t.Fatalf("gone %v, want both child prompts in queue order", gone)
	}
	if child.cancelled || other.cancelled || root.cancelled {
		t.Error("dismissWhere answered a prompt; whether one is denied is its caller's call")
	}
	if h.owner() != root || root.waiting != 0 {
		t.Fatalf("owner %v counting %d waiting, want the root's prompt alone", h.owner(), root.waiting)
	}
	h.dismissWhere(func(p prompt) bool { return p == root })
	if h.owner() != nil {
		t.Fatalf("dismissing the prompt on screen left owner %v", h.owner())
	}
	h.enqueue(newFakePrompt("next", rootSessionID))
	if p := h.shownPrompt(); p != nil {
		t.Fatalf("%v counts as shown before the root shows it", p)
	}
}

// The grace holds back only the keys that answer; moving or typing decides nothing.
func TestSurfaceHostKeyGraceHoldsBackAnswerKeys(t *testing.T) {
	advance := holdGrace(t)
	var h surfaceHost
	p := newFakePrompt("confirm", rootSessionID)
	h.enqueue(p)
	h.show(graceNow())
	h.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	h.update(tea.KeyPressMsg{Code: tea.KeyDown})
	if len(p.got) != 1 || p.got[0].(tea.KeyPressMsg).Code != tea.KeyDown {
		t.Fatalf("prompt got %v in its grace, want only the down key", p.got)
	}
	advance(time.Second)
	h.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(p.got) != 2 {
		t.Fatalf("prompt got %v after the grace, want the enter too", p.got)
	}
}

func TestSurfaceHostPromptGetsAllButTwoRows(t *testing.T) {
	var h surfaceHost
	h.enqueue(newFakePrompt("confirm", rootSessionID))
	h.show(time.Now())
	if got := h.budget(24); got != 22 {
		t.Errorf("prompt budget(24) = %d, want 22: the screen less the status line and one transcript line", got)
	}
}

func surfaceFS(t *testing.T, s surface) FSModel {
	t.Helper()
	m := goldenFS(t)
	m.host.open(s)
	return m
}

func TestFSSurfaceTakesKeysBeforeTheComposer(t *testing.T) {
	m := surfaceFS(t, &fakeSurface{name: "fake"})
	next, _ := m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m = next.(FSModel)
	if got := requireSurface[*fakeSurface](t, m).got; len(got) != 1 {
		t.Fatalf("surface got %d messages, want the key", len(got))
	}
	if v := m.composer.textarea.Value(); v != "" {
		t.Errorf("composer took %q under a surface", v)
	}
}

// A surface's own binding for a key the root also binds wins while it owns the footer.
func TestFSSurfaceKeepsKeysTheRootBinds(t *testing.T) {
	s := &fakeSurface{name: "fake"}
	m := surfaceFS(t, s)
	next, _ := m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if len(s.got) != 1 {
		t.Fatalf("surface got %d messages, want ctrl+o", len(s.got))
	}
	if next.(FSModel).transcript.verbose {
		t.Error("the root toggled verbose under a surface")
	}
}

func TestFSSurfaceEscLeavesTheTurnRunning(t *testing.T) {
	m := surfaceFS(t, &fakeSurface{name: "fake"})
	m.cur().beginTurn(func() {})
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	requirePhase(t, next.(FSModel), phaseTurn)
}

// ctrl+c passes over a surface to the root, which arms exit and says so in the status line.
func TestFSCtrlCPassesOverASurface(t *testing.T) {
	s := &fakeSurface{name: "fake"}
	m := surfaceFS(t, s)
	if h := m.statusHint(); h != "" {
		t.Errorf("status hint = %q under a surface, want none: it renders its own", h)
	}
	next, _ := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = next.(FSModel)
	if len(s.got) != 0 {
		t.Errorf("surface got %v", s.got)
	}
	if !m.exitArmed {
		t.Error("ctrl+c over a surface should arm exit")
	}
	if h := m.statusHint(); h != exitArmedHint {
		t.Errorf("status hint = %q, want %q", h, exitArmedHint)
	}
}

func TestFSCtrlCOverASurfaceKeepsTheDraft(t *testing.T) {
	m := surfaceFS(t, &fakeSurface{name: "fake"})
	m.composer.textarea.SetValue("half a thought")
	next, _ := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = next.(FSModel)
	if v := m.composer.textarea.Value(); v != "half a thought" {
		t.Errorf("draft = %q, want it kept under the surface", v)
	}
	if !m.exitArmed {
		t.Error("ctrl+c over a surface should arm exit")
	}
}

func TestFSSurfaceViewReplacesTheInputBox(t *testing.T) {
	m := surfaceFS(t, &fakeSurface{name: "fake"})
	m.relayout()
	if want := panelRule(80) + "\n  fake 76x16\n"; !strings.HasPrefix(m.footerCache, want) {
		t.Errorf("footer starts %q, want the rule, then the surface inset in the host's budget less the rule", m.footerCache)
	}
	if m.inputBoxTop != -1 {
		t.Error("the input box is drawn under a surface")
	}
}

func TestFSPasteSkipsTheComposerUnderASurface(t *testing.T) {
	m := surfaceFS(t, &fakeSurface{name: "fake"})
	next, _ := m.Update(tea.PasteMsg{Content: "hello"})
	if v := next.(FSModel).composer.textarea.Value(); v != "" {
		t.Errorf("composer took paste %q under a surface", v)
	}
}

// withLongTranscript fills the transcript past the viewport and pins it to the tail.
func withLongTranscript(m FSModel) FSModel {
	for i := range 30 {
		m.cur().items = append(m.cur().items, &noticeItem{text: fmt.Sprintf("log line %d", i+1), style: dimStyle})
	}
	m.transcript.follow = true
	m.rebuild()
	return m
}

func TestFSWheelScrollsTheTranscriptUnderASurface(t *testing.T) {
	s := &fakeSurface{name: "fake"}
	m := withLongTranscript(surfaceFS(t, s))
	next, _ := m.Update(tea.MouseWheelMsg{Y: m.transcript.vp.Height() + 1, Button: tea.MouseWheelUp})
	if next.(FSModel).transcript.follow {
		t.Error("the wheel under a surface did not scroll the transcript")
	}
	if len(s.got) != 0 {
		t.Errorf("surface got %v", s.got)
	}
}

// Under a surface the transcript takes no hover or drag-select, as under the old overlays.
func TestFSSurfaceLeavesClicksInert(t *testing.T) {
	m := surfaceFS(t, &fakeSurface{name: "fake"})
	m.mouseClicks = true
	if mode := m.View().MouseMode; mode != tea.MouseModeCellMotion {
		t.Errorf("mouse mode = %v, want cell motion under a surface", mode)
	}
	next, _ := m.Update(tea.MouseClickMsg{X: 2, Y: 1, Button: tea.MouseLeft})
	if next.(FSModel).transcript.sel.dragging {
		t.Error("a click under a surface started a transcript selection")
	}
}

func TestFSAsyncResultsReachEverySurface(t *testing.T) {
	below, top := &fakeSurface{name: "below"}, &fakeSurface{name: "top"}
	m := surfaceFS(t, below)
	m.host.open(top)
	m.Update(asyncTickMsg{})
	for _, s := range []*fakeSurface{below, top} {
		if len(s.got) != 1 {
			t.Errorf("%s got %d messages, want the async result", s.name, len(s.got))
		}
	}
}

func TestFSAgentEventsNeverReachASurface(t *testing.T) {
	s := &fakeSurface{name: "fake"}
	m := surfaceFS(t, s)
	for _, msg := range []tea.Msg{
		agentStreamChunkMsg{Content: "hi", Session: rootSessionID},
		HookStatusMsg{Text: "Running Stop hook…"},
		StateRefreshMsg{},
	} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	if len(s.got) != 0 {
		t.Errorf("surface got agent events %v", s.got)
	}
}

func TestFSSurfacePageIntentScrollsTheTranscript(t *testing.T) {
	m := withLongTranscript(surfaceFS(t, &fakeSurface{name: "fake", result: surfaceResult{page: "pgup"}}))
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m = next.(FSModel)
	if m.transcript.follow {
		t.Error("the page intent did not scroll the transcript")
	}
	requireSurface[*fakeSurface](t, m)
}

// Closing the last surface hands input back to the composer and runs what queued behind it.
func TestFSClosingTheLastSurfaceHandsBackTheComposer(t *testing.T) {
	m := sizedFS(t, surfaceFS(t, &fakeSurface{name: "fake", result: surfaceResult{close: true}}), 80, 24)
	if m.composer.textarea.Focused() {
		t.Fatal("the composer is focused under the surface")
	}
	m.cur().queued = []string{"run the tests"}
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(FSModel)
	if m.host.owner() != nil {
		t.Fatalf("%T still owns the footer", m.host.owner())
	}
	if !m.composer.textarea.Focused() {
		t.Error("the composer is not focused after the surface closed")
	}
	if len(m.cur().queued) != 0 {
		t.Errorf("queued input %v did not run once the surface closed", m.cur().queued)
	}
}

// A queued command that opens a surface holds the rest of the queue until it closes.
func TestFSQueueWaitsBehindASurfaceItOpens(t *testing.T) {
	m := goldenFS(t)
	m.cur().queued = []string{"/mcp", "!echo hi"}
	next, _ := m.drainQueue(nil)
	m = next.(FSModel)
	requireSurface[*mcpSurface](t, m)
	requirePhase(t, m, phaseIdle)
	if q := m.cur().queued; len(q) != 1 || q[0] != "!echo hi" {
		t.Fatalf("queued = %q, want the shell command waiting behind /mcp", q)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	requirePhase(t, m, phaseShell)
}

func TestFSIdleNotifyWaitsForAnOpenSurface(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.host.open(&fakeSurface{name: "fake"})
	m.Update(idleNotifyMsg{Gen: m.idleGen})
	if stub.idleNotified != 0 {
		t.Fatal("idle notification fired while a surface was open")
	}
}

// A peer's draft waits until the composer is back rather than landing under a surface.
func TestFSPeerDraftWaitsForTheComposer(t *testing.T) {
	m := surfaceFS(t, &fakeSurface{name: "fake"})
	next, _ := m.Update(PeerDraftMsg{Text: "from the other window"})
	if v := next.(FSModel).composer.textarea.Value(); v != "" {
		t.Errorf("peer draft %q landed in the composer under a surface", v)
	}
}

func TestFSSurfaceFreezesTheTranscript(t *testing.T) {
	if !surfaceFS(t, &fakeSurface{name: "fake"}).transcriptFrozen() {
		t.Error("the transcript follows new output under a surface")
	}
}

// A surface never delivers the release that ends a drag, so a drag in progress is dropped.
func TestFSSurfaceDropsADragInProgress(t *testing.T) {
	m := surfaceFS(t, &fakeSurface{name: "fake"})
	m.transcript.sel.dragging, m.transcript.sel.shown = true, true
	next, _ := m.Update(asyncTickMsg{})
	if m = next.(FSModel); m.transcript.sel.dragging || m.transcript.sel.shown {
		t.Error("a transcript drag survived a surface taking the footer")
	}
}

func workingFS(t *testing.T, agent *stubAgent) FSModel {
	t.Helper()
	return beginTurn(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24), "refactor the parser")
}

// These overlays open at once over a running turn; the turn and the queue are left alone.
func TestFSOverlayCommandsOpenMidTurn(t *testing.T) {
	for cmd, want := range map[string]struct{ surface, tab string }{
		"/model":       {surface: "*tui.modelPickerSurface"},
		"/allocation":  {surface: "*tui.allocationPickerSurface"},
		"/effort":      {surface: "*tui.effortSurface"},
		"/settings":    {"*tui.settingsSurface", "Settings"},
		"/status":      {"*tui.settingsSurface", "Status"},
		"/usage":       {"*tui.settingsSurface", "Usage"},
		"/usage now":   {"*tui.settingsSurface", "Usage"},
		"/cost":        {"*tui.settingsSurface", "Usage"},
		"/permissions": {"*tui.permissionsSurface", "Allow"},
		"/mcp":         {surface: "*tui.mcpSurface"},
		"/hooks":       {surface: "*tui.hooksSurface"},
		"/diff":        {surface: "*tui.diffSurface"},
	} {
		agent := &stubAgent{mode: "accept-edits"}
		m := workingFS(t, agent)
		agent.model = "org:test/model"
		m = submitFS(t, m, cmd)
		if got := fmt.Sprintf("%T", m.host.owner()); got != want.surface {
			t.Errorf("%s mid-turn: owner = %s, want %s", cmd, got, want.surface)
		}
		var panel *tabbedPanel
		switch s := m.host.owner().(type) {
		case *settingsSurface:
			panel = &s.tabbedPanel
		case *permissionsSurface:
			panel = &s.tabbedPanel
		}
		if panel != nil && panel.tabs[panel.active].title() != want.tab {
			t.Errorf("%s opened on its %s tab, want %s", cmd, panel.tabs[panel.active].title(), want.tab)
		}
		if q := m.cur().queued; len(q) != 0 {
			t.Errorf("%s mid-turn queued %v", cmd, q)
		}
		requirePhase(t, m, phaseTurn)
	}
}

// An open surface keeps the footer, and its own state, through every event of the turn under it.
func TestFSOpenSurfaceSurvivesAWholeTurn(t *testing.T) {
	m := workingFS(t, &stubAgent{mode: "accept-edits"})
	m.catalog.models = []parallelworks.ModelEntry{{ID: "me:openai/gpt-5"}, {ID: "me:anthropic/claude-sonnet-5"}, {ID: "me:zai/glm-5"}}
	m = submitFS(t, m, "/model")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	picker := requireSurface[*modelPickerSurface](t, m)
	before := picker.view(m.width, m.host.budget(m.height))

	for _, msg := range []tea.Msg{
		agentStreamChunkMsg{Content: "Reading the parser.", Session: rootSessionID},
		agentToolStartMsg{Name: "Read", Args: `{"path":"parser.go"}`, Session: rootSessionID},
		agentToolEndMsg{Name: "Read", Result: "package parser", Session: rootSessionID},
		agentStreamChunkMsg{Content: " Done.", Session: rootSessionID},
		agentTurnDoneMsg{Content: "Reading the parser. Done.", Iterations: 2, Session: rootSessionID},
	} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
		if got := requireSurface[*modelPickerSurface](t, m); got != picker {
			t.Fatalf("after %T a different picker owns the footer", msg)
		}
		if after := picker.view(m.width, m.host.budget(m.height)); after != before {
			t.Fatalf("after %T the picker changed:\n%s\nwant:\n%s", msg, after, before)
		}
	}
	requirePhase(t, m, phaseIdle)
	for _, want := range []string{"Reading the parser.", "Done."} {
		if !transcriptHas(m.cur().items, want) {
			t.Errorf("the turn's %q did not reach the transcript behind the picker", want)
		}
	}
}

// A model, effort or allocation picked mid-turn waits for the next turn, and the notice says so.
func TestFSSettingPickedMidTurnSaysItWaits(t *testing.T) {
	for name, tc := range map[string]struct {
		working, limited bool
		want             string
	}{
		"mid-turn":         {true, false, "Model: me:zai/glm-5 (applies to the next turn)"},
		"at a usage limit": {true, true, "Model: me:zai/glm-5 (applies now)"},
		"idle":             {false, false, "Model: me:zai/glm-5"},
	} {
		agent := &stubAgent{mode: "accept-edits"}
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
		if tc.working {
			m = beginTurn(t, m, "refactor the parser")
		}
		if tc.limited {
			next, _ := m.Update(agentUsageLimitWaitMsg{Session: rootSessionID, Waiting: true})
			m = next.(FSModel)
		}
		m.catalog.models = []parallelworks.ModelEntry{{ID: "me:zai/glm-5"}}
		m = fsKey(t, submitFS(t, m, "/model"), tea.KeyPressMsg{Code: tea.KeyEnter})
		if agent.setModel != "me:zai/glm-5" {
			t.Errorf("%s: model set = %q, want the pick sent to the session", name, agent.setModel)
		}
		if !strings.Contains(ansi.Strip(m.View().Content), tc.want) {
			t.Errorf("%s: no %q notice", name, tc.want)
		}
	}
}

func typeFS(t *testing.T, m FSModel, text string) FSModel {
	t.Helper()
	for _, r := range text {
		m = fsKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return m
}

// The slash palette works mid-turn as it does idle, and picking an overlay opens it over the turn.
func TestFSPaletteWorksMidTurn(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"},
		Commands: []SlashCommandInfo{{Name: "model", Description: "pick a model"}}}), 80, 24)
	m = typeFS(t, beginTurn(t, m, "refactor the parser"), "/mo")
	if footer := footerText(m); !strings.Contains(footer, "/model  pick a model") {
		t.Fatalf("no palette mid-turn; footer:\n%s", footer)
	}
	if line := ansi.Strip(m.activityView()); strings.Contains(line, "to interrupt") {
		t.Errorf("activity line = %q, want no key: the palette takes esc, and ctrl+c clears what was typed", line)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*modelPickerSurface](t, m)
	requirePhase(t, m, phaseTurn)
}

// The @ picker offers files mid-turn too, so a steering message can name one.
func TestFSAtPickerWorksMidTurn(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", files: []string{"cmd/parser.go"}}
	m := typeFS(t, workingFS(t, agent), "check @pars")
	if !strings.Contains(footerText(m), "cmd/parser.go") {
		t.Fatalf("no @ picker mid-turn; footer:\n%s", footerText(m))
	}
}

// Under a surface nothing stops a child's delegated task, so its activity line names no key.
func TestFSActivityLineUnderASurfaceNamesNoKeyForAChildsTask(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}, taskRunning: true, started: time.Now()}
	m.sessions = append(m.sessions, child)
	m.sessionByID[child.id] = child
	m.switchSession(1)
	m = submitFS(t, m, "/mcp")
	requireSurface[*mcpSurface](t, m)
	if line := ansi.Strip(m.activityView()); strings.Contains(line, "to interrupt") {
		t.Errorf("activity line = %q, want no interrupt key", line)
	}
}

// The agents list takes the whole screen, so the badge takes its last row rather than adding one.
func TestPromptsWaitingBehindTheAgentsListAreCounted(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	next, _ := m.openAgentCenter()
	m = next.(FSModel)
	for _, msg := range []tea.Msg{
		ConfirmRequestMsg{Command: "go vet ./...", Agent: "audit", Session: "task-1", Result: make(chan ConfirmResult, 1)},
		AskUserRequestMsg{Questions: oneQuestion("which?"), Response: make(chan AskAnswer, 1)},
	} {
		next, _ = m.Update(msg)
		m = next.(FSModel)
	}
	requireSurface[*agentCenterSurface](t, m)
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	if len(lines) != 24 {
		t.Errorf("the frame is %d lines in a 24-line terminal", len(lines))
	}
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "2 requests waiting while this panel is open" {
		t.Errorf("the last row is %q, want the waiting badge", last)
	}
}
