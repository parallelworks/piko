package tui

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func sizedFS(t *testing.T, m FSModel, w, h int) FSModel {
	t.Helper()
	updated, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return updated.(FSModel)
}

func TestFSViewDoesNotPanicAcrossStates(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	for _, st := range []agentState{
		stateReady, stateStreaming, stateToolExec, stateShellExec, stateAskUser,
		stateConfirm, stateLoadingAllocations, stateModelSelect, stateSessionSelect,
		stateMCPSelect,
		stateSettings,
	} {
		m.state = st
		v := m.View()
		if v.Content == "" {
			t.Errorf("View() empty in state %d", st)
		}
		if !v.AltScreen {
			t.Errorf("View() not alt-screen in state %d", st)
		}
	}
}

func TestFSViewSetsWindowTitle(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})

	if got := m.View().WindowTitle; got != "pw code" {
		t.Fatalf("window title = %q, want pw code", got)
	}
}

func TestFSMouseModeGatedByModal(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)

	m.state = stateStreaming
	if got := m.View().MouseMode; got != tea.MouseModeAllMotion {
		t.Errorf("streaming MouseMode = %v, want AllMotion", got)
	}

	// Overlays (prompts, the settings menu, and the pickers) report the wheel so it
	// scrolls the transcript behind them, but not drag motion.
	for _, st := range []agentState{
		stateConfirm, stateAskUser,
		stateSettings, stateModelSelect, stateAllocationSelect, stateSessionSelect, stateMCPSelect,
	} {
		m.state = st
		if got := m.View().MouseMode; got != tea.MouseModeCellMotion {
			t.Errorf("overlay state %d MouseMode = %v, want CellMotion", st, got)
		}
	}

	// A transient loading spinner has no list to navigate, so the mouse stays off.
	m.state = stateLoadingModels
	if got := m.View().MouseMode; got != tea.MouseModeNone {
		t.Errorf("loading MouseMode = %v, want None", got)
	}
}

// TestFSViewNeverExceedsBounds is the full-screen analog of the inline
// TestViewNeverWraps: no line may exceed the width and the frame may not exceed
// the height.
func TestFSViewNeverExceedsBounds(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	for _, dim := range [][2]int{{80, 24}, {40, 12}, {120, 40}, {30, 8}} {
		w, h := dim[0], dim[1]
		m = sizedFS(t, m, w, h)
		m.state = stateReady
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) > h {
			t.Errorf("%dx%d: view has %d lines, exceeds height", w, h, len(lines))
		}
		for i, ln := range lines {
			if got := ansi.StringWidth(ln); got > w {
				t.Errorf("%dx%d: line %d width %d exceeds %d: %q", w, h, i, got, w, ansi.Strip(ln))
			}
		}
	}
}

func TestFSIncrementalMarkdown(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	for _, chunk := range []string{"# Title\n\n", "**bold** ", "text"} {
		next, _ := m.Update(agentStreamChunkMsg{Content: chunk})
		m = next.(FSModel)
	}
	// Before the batch tick, nothing is re-rendered yet.
	ticked, _ := m.Update(fsBatchTickMsg{})
	m = ticked.(FSModel)

	if m.streaming == nil {
		t.Fatal("streaming item missing after chunks")
	}
	plain := ansi.Strip(m.streaming.rendered)
	if !strings.Contains(plain, "Title") || !strings.Contains(plain, "bold") {
		t.Errorf("streaming markdown not rendered: %q", plain)
	}
}

func TestFSFencedCodeGuard(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	// An unterminated code fence must not panic and must keep the code text.
	next, _ := m.Update(agentStreamChunkMsg{Content: "```go\nfmt.Println(1)"})
	m = next.(FSModel)
	ticked, _ := m.Update(fsBatchTickMsg{})
	m = ticked.(FSModel)

	if m.streaming == nil || !strings.Contains(ansi.Strip(m.streaming.rendered), "Println") {
		t.Errorf("fenced-code guard dropped content: %+v", m.streaming)
	}
}

func TestFSCollapseToggle(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	var big strings.Builder
	for range 30 {
		big.WriteString("line\n")
	}
	args := `{"content":"` + strings.ReplaceAll(big.String(), "\n", `\n`) + `"}`
	s, _ := m.Update(agentToolStartMsg{Name: "WriteFile", Args: args})
	m = s.(FSModel)
	e, _ := m.Update(agentToolEndMsg{Name: "WriteFile", Result: "ok"})
	m = e.(FSModel)

	if m.lastTool == nil || !m.lastTool.collapsed {
		t.Fatalf("large tool block should start collapsed: %+v", m.lastTool)
	}
	collapsedLines := len(m.lastTool.render(m.contentWidth()))

	k, _ := m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	m = k.(FSModel)
	if m.lastTool.collapsed {
		t.Error("ctrl+o did not expand the tool block")
	}
	if got := len(m.lastTool.render(m.contentWidth())); got <= collapsedLines {
		t.Errorf("expanded block (%d lines) not larger than collapsed (%d)", got, collapsedLines)
	}
}

func TestRepaintStrayWritesGating(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})

	cmd := m.repaintStrayWrites()
	if cmd == nil || cmd() != tea.ClearScreen() {
		t.Fatal("first repaint of a turn should force a ClearScreen")
	}
	if !m.repaintedThisTurn {
		t.Fatal("repaintedThisTurn should be set after repainting")
	}
	if m.repaintStrayWrites() != nil {
		t.Error("a second repaint in the same turn should be a no-op")
	}

	m.repaintedThisTurn = false // a new turn re-arms it
	if m.repaintStrayWrites() == nil {
		t.Error("repaint should re-arm on a new turn")
	}
}

// A subprocess can print straight to the terminal (e.g. macOS malloc
// diagnostics); the first tool result of a turn forces a full repaint to clear
// them, and a new turn re-arms that.
func TestFSToolEndForcesRepaintOncePerTurn(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)
	if m.repaintedThisTurn {
		t.Fatal("turn start should clear repaintedThisTurn")
	}

	s, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"echo hi"}`})
	m = s.(FSModel)
	e, _ := m.Update(agentToolEndMsg{Name: "Bash", Result: "hi"})
	m = e.(FSModel)
	if !m.repaintedThisTurn {
		t.Error("first tool end of a turn should force a stray-write repaint")
	}
}

func TestFSJumpToBottom(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	for range 40 {
		m.items = append(m.items, &noticeItem{text: "filler line", style: lipgloss.NewStyle()})
	}
	m.rebuild()

	up, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m = up.(FSModel)
	if !m.scrolledUp() {
		t.Fatal("pgup did not leave the tail")
	}
	pill := strings.TrimSpace(jumpPillLabel)
	if !strings.Contains(ansi.Strip(m.View().Content), pill) {
		t.Error("jump pill not shown while scrolled up")
	}

	k, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
	m = k.(FSModel)
	if !m.follow || !m.vp.AtBottom() {
		t.Errorf("ctrl+end did not re-follow the tail: follow=%v atBottom=%v", m.follow, m.vp.AtBottom())
	}
	if strings.Contains(ansi.Strip(m.View().Content), pill) {
		t.Error("jump pill still shown after ctrl+end")
	}

	up2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m = up2.(FSModel)
	click, _ := m.Update(tea.MouseClickMsg{X: m.jumpPillPad() + 1, Y: m.vp.Height(), Button: tea.MouseLeft})
	m = click.(FSModel)
	if !m.follow || !m.vp.AtBottom() {
		t.Error("clicking the pill did not re-follow the tail")
	}
}

func TestFSJumpToTop(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	for range 40 {
		m.items = append(m.items, &noticeItem{text: "filler line", style: lipgloss.NewStyle()})
	}
	m.rebuild()

	k, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyHome, Mod: tea.ModCtrl})
	m = k.(FSModel)
	if m.follow || !m.vp.AtTop() {
		t.Errorf("ctrl+home did not jump to the top: follow=%v atTop=%v", m.follow, m.vp.AtTop())
	}
	if !strings.Contains(ansi.Strip(m.View().Content), strings.TrimSpace(jumpPillLabel)) {
		t.Error("jump pill not shown after ctrl+home")
	}

	k2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
	m = k2.(FSModel)
	if !m.follow || !m.vp.AtBottom() {
		t.Errorf("ctrl+end after ctrl+home did not re-follow: follow=%v atBottom=%v", m.follow, m.vp.AtBottom())
	}
}

func TestFSDragSelectCopy(t *testing.T) {
	var captured string
	orig := setClipboard
	setClipboard = func(s string) tea.Cmd { captured = s; return orig(s) }
	defer func() { setClipboard = orig }()

	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.items = []transcriptItem{&noticeItem{text: "hello world", style: lipgloss.NewStyle()}}
	m.follow = true
	m.rebuild()

	click, _ := m.Update(tea.MouseClickMsg{X: 0, Y: 0, Button: tea.MouseLeft})
	m = click.(FSModel)
	motion, _ := m.Update(tea.MouseMotionMsg{X: 5, Y: 0, Button: tea.MouseLeft})
	m = motion.(FSModel)
	// The selection is visibly highlighted during the drag.
	if !strings.Contains(m.View().Content, reverseOn) {
		t.Error("drag selection not highlighted")
	}
	rel, cmd := m.Update(tea.MouseReleaseMsg{X: 5, Y: 0, Button: tea.MouseLeft})
	m = rel.(FSModel)
	if cmd == nil {
		t.Fatal("release produced no copy command")
	}

	if captured != "hello" {
		t.Errorf("copied %q, want %q", captured, "hello")
	}
	if m.copyNote != "copied 5 chars" {
		t.Errorf("copyNote = %q, want %q", m.copyNote, "copied 5 chars")
	}
}

func TestFSSearchHighlight(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.items = []transcriptItem{&noticeItem{text: "the quick brown fox", style: lipgloss.NewStyle()}}
	m.follow = true
	m.rebuild()

	k, _ := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = k.(FSModel)
	for _, r := range "brown" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r})
		m = u.(FSModel)
	}
	if !strings.Contains(m.View().Content, reverseOn) {
		t.Errorf("search did not highlight the match:\n%q", m.View().Content)
	}

	// Escape clears the highlight.
	esc, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = esc.(FSModel)
	if strings.Contains(m.View().Content, reverseOn) {
		t.Error("search highlight not cleared on esc")
	}
}

func TestFSLinkExtraction(t *testing.T) {
	styled := "see " + ansi.SetHyperlink("https://example.com/x") + "link" + ansi.ResetHyperlink() + " end"
	spans := extractLinkSpans(styled)
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1", len(spans))
	}
	if spans[0].url != "https://example.com/x" {
		t.Errorf("url = %q", spans[0].url)
	}
	// "see " is 4 columns, "link" is 4 wide.
	if spans[0].start != 4 || spans[0].end != 8 {
		t.Errorf("span cols = [%d,%d), want [4,8)", spans[0].start, spans[0].end)
	}
}

func TestFSActivityIndicator(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits", inTok: 2300, outTok: 850}})
	m = sizedFS(t, m, 80, 24)

	// Idle: no activity line.
	if strings.Contains(m.View().Content, "esc to interrupt") {
		t.Error("activity line shown while idle")
	}

	ch := make(chan any)
	m.cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	out := m.View().Content
	if !strings.Contains(out, "esc to interrupt") {
		t.Errorf("activity line missing while streaming:\n%s", out)
	}
	if !strings.Contains(out, "↑2.3k ↓850 tokens") {
		t.Errorf("activity line missing token counts:\n%s", out)
	}
	// The rotating word should be one of the whimsical set.
	found := false
	for _, w := range activityWords {
		if strings.Contains(out, w) {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("activity line missing a status word:\n%s", out)
	}
}

func TestInlineCodeIsForegroundOnly(t *testing.T) {
	DetectColorScheme()
	out := RenderMarkdown("use `TodoWrite` now", 40)
	// glamour's default inline-code background block (236) must be gone.
	if strings.Contains(out, "48;5;236") {
		t.Errorf("inline code still renders a background block:\n%q", out)
	}
	if !strings.Contains(ansi.Strip(out), "TodoWrite") {
		t.Errorf("inline code word missing: %q", ansi.Strip(out))
	}
}

func TestFSHighlightUniformOverStyledSpan(t *testing.T) {
	// A line with an inline-code span (its own fg color) fully highlighted.
	code := "\x1b[38;5;117m"
	line := "call " + code + "TodoWrite" + sgrReset + " now"
	out := highlightRanges(line, [][2]int{{0, ansi.StringWidth(ansi.Strip(line))}}, reverseOn)

	if !strings.Contains(out, reverseOn) {
		t.Error("expected reverse-video highlight")
	}
	// The span's own color must be suppressed inside the highlight so the whole
	// selection inverts uniformly instead of showing a mismatched block.
	if strings.Contains(out, code) {
		t.Errorf("styled span's color leaked into a full highlight:\n%q", out)
	}
	// The visible text must survive intact.
	if got := ansi.Strip(out); got != "call TodoWrite now" {
		t.Errorf("highlight altered text: %q", got)
	}
}

func TestFSHighlightRestoresStyleAfterRange(t *testing.T) {
	// Highlight only the first word; the colored span after must keep its color.
	code := "\x1b[38;5;117m"
	line := "hi " + code + "code" + sgrReset
	out := highlightRanges(line, [][2]int{{0, 2}}, reverseOn)
	if !strings.Contains(out, code) {
		t.Errorf("color outside the highlight was dropped:\n%q", out)
	}
	if got := ansi.Strip(out); got != "hi code" {
		t.Errorf("text altered: %q", got)
	}
}

func fsMaxWidth(lines []string) int {
	w := 0
	for _, l := range lines {
		if x := ansi.StringWidth(l); x > w {
			w = x
		}
	}
	return w
}

func TestFSReflowOnResize(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m.items = []transcriptItem{&assistantItem{model: "m", raw: strings.Repeat("word ", 50)}}

	m = sizedFS(t, m, 40, 20)
	narrow := fsMaxWidth(m.plainLines)
	m = sizedFS(t, m, 120, 20)
	// The resize reflow is debounced; fire its timer.
	r, _ := m.Update(fsReflowMsg{gen: m.reflowGen})
	m = r.(FSModel)
	wide := fsMaxWidth(m.plainLines)

	if wide <= narrow {
		t.Errorf("markdown did not reflow wider on resize: narrow=%d wide=%d", narrow, wide)
	}
	if wide <= 76 {
		t.Errorf("wide render still capped near the fallback width: %d", wide)
	}
}

func TestFSExitDisarm(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)

	k, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = k.(FSModel)
	if !m.exitArmed {
		t.Fatal("first ctrl+c did not arm exit")
	}
	if cmd == nil {
		t.Error("arming exit did not schedule an auto-disarm timer")
	}

	// A stale timer (older generation) must not disarm a fresh arming.
	s, _ := m.Update(exitDisarmMsg{gen: m.exitArmGen - 1})
	m = s.(FSModel)
	if !m.exitArmed {
		t.Error("stale disarm cleared the exit prompt")
	}

	d, _ := m.Update(exitDisarmMsg{gen: m.exitArmGen})
	m = d.(FSModel)
	if m.exitArmed {
		t.Error("matching disarm did not clear the exit prompt")
	}
}

func TestSliceColsWideRunes(t *testing.T) {
	// 你好 is 2 runes but 4 display columns; world is 5.
	if got := sliceCols("你好world", 0, 4); got != "你好" {
		t.Errorf("sliceCols [0,4) = %q, want 你好", got)
	}
	if got := sliceCols("你好world", 4, 9); got != "world" {
		t.Errorf("sliceCols [4,9) = %q, want world", got)
	}
	if got := sliceCols("abc", 1, -1); got != "bc" {
		t.Errorf("sliceCols end<0 = %q, want bc", got)
	}
}

func TestFSCollapsedKeepsResult(t *testing.T) {
	tl := &toolItem{
		name:      "WriteFile",
		args:      `{"content":"` + strings.Repeat("x\\n", 30) + `"}`,
		result:    "wrote the file",
		done:      true,
		collapsed: true,
	}
	joined := strings.Join(tl.render(80), "\n")
	if !strings.Contains(joined, "wrote the file") {
		t.Errorf("collapsed block dropped the result line:\n%s", ansi.Strip(joined))
	}
	if !strings.Contains(joined, "more lines (ctrl+o)") {
		t.Error("collapsed block missing the +N more note")
	}
}

func TestFSEmptyResponseNotice(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)
	done, _ := m.Update(agentTurnDoneMsg{Content: "", Iterations: 1})
	m = done.(FSModel)
	if !strings.Contains(m.View().Content, "empty response") {
		t.Errorf("turn with no output showed no empty-response notice:\n%s", ansi.Strip(m.View().Content))
	}
}

func TestFSSearchCurrentMatchDistinct(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.items = []transcriptItem{
		&noticeItem{text: "alpha match one", style: lipgloss.NewStyle()},
		&noticeItem{text: "beta match two", style: lipgloss.NewStyle()},
	}
	m.rebuild()

	k, _ := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = k.(FSModel)
	for _, r := range "match" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r})
		m = u.(FSModel)
	}
	content := m.View().Content
	if !strings.Contains(content, reverseOn) {
		t.Error("current match should be reverse-highlighted")
	}
	if !strings.Contains(content, underlineOn) {
		t.Error("other matches should be underlined, distinct from the current one")
	}
}

func TestFSSelectionSurvivesStreamButClearsOnResize(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.items = []transcriptItem{&noticeItem{text: "select me please", style: lipgloss.NewStyle()}}
	m.rebuild()

	c, _ := m.Update(tea.MouseClickMsg{X: 0, Y: 0, Button: tea.MouseLeft})
	m = c.(FSModel)
	mo, _ := m.Update(tea.MouseMotionMsg{X: 6, Y: 0, Button: tea.MouseLeft})
	m = mo.(FSModel)
	rel, _ := m.Update(tea.MouseReleaseMsg{X: 6, Y: 0, Button: tea.MouseLeft})
	m = rel.(FSModel)
	if !m.selShown {
		t.Fatal("drag did not produce a shown selection")
	}

	// Streaming appends below, so a selection of prior content must survive — you
	// can select/copy while the agent streams.
	m.cancelTurn = func() {}
	s, _ := m.Update(agentStartedMsg{events: make(chan any)})
	m = s.(FSModel)
	ch, _ := m.Update(agentStreamChunkMsg{Content: "new streamed text"})
	m = ch.(FSModel)
	if !m.selShown {
		t.Error("selection was wrongly cleared by streaming (should survive an append)")
	}

	// A resize rewraps every line, so the selection's stored rows are invalid.
	r, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = r.(FSModel)
	if m.selShown {
		t.Error("selection was not cleared on resize")
	}
}

func firstReverseLine(content string) int {
	for i, ln := range strings.Split(content, "\n") {
		if strings.Contains(ln, reverseOn) {
			return i
		}
	}
	return -1
}

func TestFSSearchNavMovesCurrentMatch(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.items = []transcriptItem{
		&noticeItem{text: "aaa match", style: lipgloss.NewStyle()},
		&noticeItem{text: "bbb match", style: lipgloss.NewStyle()},
	}
	m.rebuild()
	k, _ := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = k.(FSModel)
	for _, r := range "match" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r})
		m = u.(FSModel)
	}
	before := firstReverseLine(m.vp.GetContent())

	e, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = e.(FSModel)
	after := firstReverseLine(m.vp.GetContent())

	if after < 0 || after == before {
		t.Errorf("current-match highlight did not move on next: was line %d, now %d", before, after)
	}
}

func TestFSClickInBlankPaddingIsNoop(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 40)
	var big strings.Builder
	for range 30 {
		big.WriteString("x\\n")
	}
	tl := &toolItem{name: "WriteFile", args: `{"content":"` + big.String() + `"}`, result: "ok", done: true, collapsed: true}
	m.items = []transcriptItem{tl}
	m.rebuild()

	pad := len(m.plainLines) + 1 // a blank row below the transcript, still above the footer
	if pad >= m.vp.Height() {
		t.Skip("no blank padding at this size")
	}
	c, _ := m.Update(tea.MouseClickMsg{X: 2, Y: pad, Button: tea.MouseLeft})
	m = c.(FSModel)
	rel, _ := m.Update(tea.MouseReleaseMsg{X: 2, Y: pad, Button: tea.MouseLeft})
	_ = rel.(FSModel)
	if !tl.collapsed {
		t.Error("clicking blank padding toggled the last tool block")
	}
}

func TestFSClickTogglesToolBlock(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	var big strings.Builder
	for range 30 {
		big.WriteString("x\\n")
	}
	tl := &toolItem{name: "WriteFile", args: `{"content":"` + big.String() + `"}`, result: "ok", done: true, collapsed: true}
	m.items = []transcriptItem{tl}
	m.rebuild()

	// A click (no drag) on the tool block's header row toggles it open.
	c, _ := m.Update(tea.MouseClickMsg{X: 2, Y: 0, Button: tea.MouseLeft})
	m = c.(FSModel)
	rel, _ := m.Update(tea.MouseReleaseMsg{X: 2, Y: 0, Button: tea.MouseLeft})
	_ = rel.(FSModel)
	if tl.collapsed {
		t.Error("clicking the tool block did not expand it")
	}
}

func TestFSSelectionClearsWhenTextChanges(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	note := &noticeItem{text: "hello world", style: lipgloss.NewStyle()}
	m.items = []transcriptItem{note}
	m.rebuild()

	c, _ := m.Update(tea.MouseClickMsg{X: 0, Y: 0, Button: tea.MouseLeft})
	m = c.(FSModel)
	mo, _ := m.Update(tea.MouseMotionMsg{X: 5, Y: 0, Button: tea.MouseLeft})
	m = mo.(FSModel)
	rel, _ := m.Update(tea.MouseReleaseMsg{X: 5, Y: 0, Button: tea.MouseLeft})
	m = rel.(FSModel)
	if !m.selShown {
		t.Fatal("no selection after drag")
	}

	// The selected line's content changes (a re-wrap analog); the highlight must
	// not repaint onto the now-different text.
	note.text = "goodbye world"
	m.rebuild()
	if m.selShown {
		t.Error("selection was not cleared after the text under it changed")
	}
}

func TestFSDragClearedOnModalEntry(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.items = []transcriptItem{&noticeItem{text: "drag me", style: lipgloss.NewStyle()}}
	m.rebuild()

	c, _ := m.Update(tea.MouseClickMsg{X: 0, Y: 0, Button: tea.MouseLeft})
	m = c.(FSModel)
	mo, _ := m.Update(tea.MouseMotionMsg{X: 4, Y: 0, Button: tea.MouseLeft})
	m = mo.(FSModel)
	if !m.selecting {
		t.Fatal("not in a drag after click+motion")
	}

	ch := make(chan AskAnswer, 1)
	m.agentEvents = make(chan any)
	a, _ := m.Update(AskUserRequestMsg{Question: "?", Response: ch})
	m = a.(FSModel)
	if m.selecting {
		t.Error("drag state not cleared when a modal took over the mouse")
	}
}

func toolItemCount(items []transcriptItem) int {
	n := 0
	for _, it := range items {
		if _, ok := it.(*toolItem); ok {
			n++
		}
	}
	return n
}

func findAskAnswer(items []transcriptItem) *askAnswerItem {
	for _, it := range items {
		if a, ok := it.(*askAnswerItem); ok {
			return a
		}
	}
	return nil
}

func TestFSHidesAskUserQuestionToolCall(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	s, _ := m.Update(agentToolStartMsg{Name: "AskUserQuestion", Args: `{"question":"Which auth method?"}`})
	m = s.(FSModel)
	if n := toolItemCount(m.items); n != 0 {
		t.Fatalf("AskUserQuestion should not append a tool block; got %d", n)
	}
	if m.lastTool != nil {
		t.Fatal("lastTool should be cleared for a hidden tool")
	}

	respCh := make(chan AskAnswer, 1)
	a, _ := m.Update(AskUserRequestMsg{Question: "Which auth method?", Header: "Auth", Response: respCh, Options: []AskOption{{Label: "OAuth"}, {Label: "JWT"}}})
	m = a.(FSModel)
	m.submitAsk(AskAnswer{Text: "OAuth"})

	// A late tool_end must not resurrect a tool block.
	e, _ := m.Update(agentToolEndMsg{Name: "AskUserQuestion", Result: "OAuth"})
	m = e.(FSModel)

	if n := toolItemCount(m.items); n != 0 {
		t.Fatalf("no tool block should exist after the answer; got %d", n)
	}
	ans := findAskAnswer(m.items)
	if ans == nil {
		t.Fatal("expected an askAnswerItem for the answered question")
	}
	if ans.question != "Which auth method?" || ans.answer != "OAuth" {
		t.Fatalf("unexpected answer block: %+v", ans)
	}
}

func TestFSSeedHistoryRendersAnsweredQuestion(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.seedHistory([]HistoryItem{
		{Kind: "assistant", Text: "Let me confirm."},
		{Kind: "tool_call", ToolName: "AskUserQuestion", ToolArgs: `{"question":"Which auth method?","header":"Auth"}`},
		{Kind: "tool_result", Text: "OAuth"},
	})

	if n := toolItemCount(m.items); n != 0 {
		t.Fatalf("resumed AskUserQuestion should not render a tool block; got %d", n)
	}
	ans := findAskAnswer(m.items)
	if ans == nil {
		t.Fatal("expected an askAnswerItem on resume")
	}
	if ans.question != "Which auth method?" || ans.answer != "OAuth" {
		t.Fatalf("unexpected resumed answer block: %+v", ans)
	}
}

func TestFSSearchAcceptsMultibyte(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.items = []transcriptItem{&noticeItem{text: "visit the café now", style: lipgloss.NewStyle()}}
	m.rebuild()

	k, _ := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = k.(FSModel)
	// The "é" arrives via Key.Text (a multibyte character).
	for _, kp := range []tea.KeyPressMsg{{Code: 'c'}, {Code: 'a'}, {Code: 'f'}, {Text: "é"}} {
		u, _ := m.Update(kp)
		m = u.(FSModel)
	}
	if m.searchQuery != "café" {
		t.Errorf("searchQuery = %q, want café", m.searchQuery)
	}
	if len(m.searchMatches) == 0 {
		t.Error("multibyte query matched nothing in a line that contains it")
	}
}

func TestFSSearchBackspaceMultibyte(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	k, _ := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = k.(FSModel)
	for _, kp := range []tea.KeyPressMsg{{Code: 'c'}, {Code: 'a'}, {Code: 'f'}, {Text: "é"}} {
		u, _ := m.Update(kp)
		m = u.(FSModel)
	}
	b, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	m = b.(FSModel)
	if m.searchQuery != "caf" {
		t.Errorf("backspace over multibyte gave %q, want caf", m.searchQuery)
	}
	if !utf8.ValidString(m.searchQuery) {
		t.Errorf("backspace left invalid UTF-8: %q", m.searchQuery)
	}
}

func TestFSResumePickerNoModelFetchesModels(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits", emptyModel: true}, ResumePicker: true})
	m = sizedFS(t, m, 80, 24)
	if m.state != stateSessionSelect {
		t.Fatalf("expected the session picker, got state %d", m.state)
	}
	esc, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = esc.(FSModel)
	if m.state != stateLoadingModels {
		t.Errorf("escaping the resume picker with no model should fetch models, got state %d", m.state)
	}
}

func TestFSPickerEntryClearsDrag(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.items = []transcriptItem{&noticeItem{text: "drag me", style: lipgloss.NewStyle()}}
	m.rebuild()
	c, _ := m.Update(tea.MouseClickMsg{X: 0, Y: 0, Button: tea.MouseLeft})
	m = c.(FSModel)
	mo, _ := m.Update(tea.MouseMotionMsg{X: 4, Y: 0, Button: tea.MouseLeft})
	m = mo.(FSModel)
	if !m.selecting {
		t.Fatal("not in a drag")
	}
	// A keyboard-triggered model picker opens; mouse reporting goes off.
	u, _ := m.Update(modelsLoadedMsg{Models: nil})
	m = u.(FSModel)
	if m.selecting {
		t.Error("drag state not cleared entering the model picker")
	}
}

func TestFSResumeSeedsTranscript(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}, ResumeHistory: true})
	m = sizedFS(t, m, 80, 24)
	if !strings.Contains(m.View().Content, "prior question") {
		t.Errorf("resumed history not seeded into transcript:\n%s", m.View().Content)
	}
}

// TestFSResumeTranscriptOmitsRecordedBlocks covers the transcript render path:
// recorded command/shell blocks must not appear as raw message bubbles in a
// resumed session, while real prompts still do.
func TestFSResumeTranscriptOmitsRecordedBlocks(t *testing.T) {
	agent := &stubAgent{
		mode: "accept-edits",
		convHistory: []HistoryItem{
			{Kind: "user", Text: "real prompt"},
			{Kind: "user", Text: "<command-input>/cost</command-input>\n<command-stdout>Token Usage: 0</command-stdout>"},
			{Kind: "user", Text: "<shell-input>ls</shell-input>\n<shell-stdout>file.txt</shell-stdout>"},
		},
	}
	m := NewFullscreenModel(Config{Agent: agent, ResumeHistory: true})
	m = sizedFS(t, m, 80, 24)

	view := m.View().Content
	if !strings.Contains(view, "real prompt") {
		t.Errorf("real prompt missing from resumed transcript:\n%s", view)
	}
	for _, marker := range []string{"command-input", "command-stdout", "shell-input", "Token Usage"} {
		if strings.Contains(view, marker) {
			t.Errorf("recorded block leaked into resumed transcript (%q):\n%s", marker, view)
		}
	}
}

func TestFSShiftTabCyclesPermissionMidTurn(t *testing.T) {
	shiftTab := tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	if shiftTab.String() != "shift+tab" {
		t.Fatalf("shift+tab constructs as %q, want shift+tab", shiftTab.String())
	}

	stub := &stubAgent{mode: "read-only"}
	m := NewFullscreenModel(Config{Agent: stub})
	m = sizedFS(t, m, 80, 24)

	for _, tc := range []struct {
		state agentState
		want  string
	}{
		{stateReady, "accept-edits"},
		{stateStreaming, "bypass-permissions"},
		{stateToolExec, "plan"},
		{stateReady, "read-only"},
	} {
		m.state = tc.state
		u, _ := m.Update(shiftTab)
		m = u.(FSModel)
		if stub.mode != tc.want {
			t.Errorf("shift+tab in state %d: mode = %q, want %q", tc.state, stub.mode, tc.want)
		}
	}

	// A modal picker owns its keys — shift+tab must not cycle there.
	stub.mode = "read-only"
	m.state = stateModelSelect
	u, _ := m.Update(shiftTab)
	m = u.(FSModel)
	if stub.mode != "read-only" {
		t.Errorf("shift+tab in model-select should not cycle, mode = %q", stub.mode)
	}
}

func TestFSSettingsMenu(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", attribution: true}
	m := NewFullscreenModel(Config{Agent: agent})
	m = sizedFS(t, m, 100, 30)

	// Drive through Update (not submitMessage directly) so relayout refreshes the
	// cached footer the full-screen View reuses.
	m.textarea.SetValue("/settings")
	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(FSModel)
	if m.state != stateSettings {
		t.Fatalf("expected stateSettings, got %d", m.state)
	}
	out := ansi.Strip(m.View().Content)
	for _, want := range []string{"Settings", "Search", "Permission mode", "Co-authored-by trailer", "Auto-scroll", "Reduce motion", "Model", "Allocation"} {
		if !strings.Contains(out, want) {
			t.Errorf("settings view missing %q:\n%s", want, out)
		}
	}

	// The search box owns focus on open.
	if !m.searchFocused {
		t.Fatalf("search box should be focused when settings opens")
	}

	// Auto-scroll (full-screen only) defaults on; filter to it, drop into the list,
	// toggle it off, and confirm both the persisted setting and live follow flip.
	if !m.follow {
		t.Fatalf("follow should start enabled")
	}
	m = fsType(t, m, "auto")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if agent.AutoScrollEnabled() {
		t.Errorf("auto-scroll toggle did not persist off")
	}
	if m.follow {
		t.Errorf("auto-scroll toggle did not update the live follow flag")
	}

	// First esc clears the filter and stays open; second esc returns to ready.
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.state != stateSettings {
		t.Fatalf("first esc should clear the filter, not close; state=%d", m.state)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.state != stateReady {
		t.Errorf("expected stateReady after esc, got %d", m.state)
	}

	// A picker launched from settings returns to the menu on esc, not the prompt.
	m.textarea.SetValue("/settings")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m = fsType(t, m, "model")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.pickerReturn != stateSettings {
		t.Errorf("launching a picker from settings should set pickerReturn=stateSettings")
	}
	m.state = stateModelSelect
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.state != stateSettings {
		t.Errorf("esc from a settings-launched picker should return to settings, got %d", m.state)
	}
}

// fsKey drives one key press through the full-screen model's Update loop.
func fsKey(t *testing.T, m FSModel, k tea.KeyPressMsg) FSModel {
	t.Helper()
	u, _ := m.Update(k)
	return u.(FSModel)
}

// fsType feeds each rune of s through Update (e.g. into the settings filter).
func fsType(t *testing.T, m FSModel, s string) FSModel {
	t.Helper()
	for _, r := range s {
		m = fsKey(t, m, tea.KeyPressMsg{Code: r})
	}
	return m
}

// TestFSSettingsFreezesTranscript verifies opening a footer overlay does not
// scroll the transcript: the top stays fixed while the growing banner covers the
// bottom rows.
func TestFSSettingsFreezesTranscript(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent})
	m = sizedFS(t, m, 80, 20)
	for i := range 40 {
		m.addNotice(fmt.Sprintf("line %d", i), dimStyle)
	}
	m.follow = true
	m.rebuild()
	m.relayout()
	before := m.vp.YOffset()
	if before == 0 {
		t.Fatalf("test needs a scrolled transcript; YOffset is 0")
	}

	m.textarea.SetValue("/settings")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.state != stateSettings {
		t.Fatalf("expected stateSettings, got %d", m.state)
	}
	if got := m.vp.YOffset(); got != before {
		t.Errorf("opening settings scrolled the transcript: YOffset %d → %d", before, got)
	}
}

// TestFSPaletteFreezesTranscript verifies the slash palette does not scroll the
// transcript up: the footer grows over the bottom rows while the top stays fixed.
func TestFSPaletteFreezesTranscript(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent, Commands: []SlashCommandInfo{{Name: "model"}, {Name: "clear"}}})
	m = sizedFS(t, m, 80, 20)
	for i := range 40 {
		m.addNotice(fmt.Sprintf("line %d", i), dimStyle)
	}
	m.follow = true
	m.rebuild()
	m.relayout()
	before := m.vp.YOffset()
	if before == 0 {
		t.Fatalf("test needs a scrolled transcript; YOffset is 0")
	}

	m.textarea.SetValue("/")
	if !m.paletteActive() {
		t.Fatalf("typing / should activate the slash palette")
	}
	m.relayout()
	if got := m.vp.YOffset(); got != before {
		t.Errorf("opening the slash palette scrolled the transcript: YOffset %d → %d", before, got)
	}
}

// TestFSConfirmPromptIsSelfContained verifies the permission prompt renders as one
// footer panel: its details never leak into the transcript, and the command and
// options show in the panel.
func TestFSConfirmPromptIsSelfContained(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	resp := make(chan ConfirmResult, 1)
	updated, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell command", Result: resp})
	m = updated.(FSModel)

	if m.state != stateConfirm {
		t.Fatalf("state = %d, want stateConfirm", m.state)
	}
	if transcript := strings.Join(m.plainFull, "\n"); strings.Contains(transcript, "Permission approval required") {
		t.Errorf("permission prompt leaked into the transcript scrollback:\n%s", transcript)
	}
	view := ansi.Strip(m.View().Content)
	for _, want := range []string{"Permission approval required", "rm -rf build", "Yes, allow this command"} {
		if !strings.Contains(view, want) {
			t.Errorf("confirm panel missing %q", want)
		}
	}
}

// TestFSPromptPageKeysScrollTranscript verifies pgup/pgdn scroll the transcript
// behind an agent-driven prompt instead of moving its option cursor.
func TestFSPromptPageKeysScrollTranscript(t *testing.T) {
	for _, st := range []agentState{stateConfirm, stateAskUser} {
		m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
		m = sizedFS(t, m, 80, 20)
		for i := range 40 {
			m.addNotice(fmt.Sprintf("line %d", i), dimStyle)
		}
		m.state = st
		m.confirmCursor = 1
		m.askCursor = 1
		m.follow = true
		m.rebuild()
		m.relayout()
		bottom := m.vp.YOffset()
		if bottom == 0 {
			t.Fatalf("state %d: need a scrolled transcript; YOffset is 0", st)
		}

		up := fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp})
		if up.vp.YOffset() >= bottom {
			t.Errorf("state %d: pgup did not scroll the transcript up (%d → %d)", st, bottom, up.vp.YOffset())
		}
		if up.follow {
			t.Errorf("state %d: pgup left follow enabled", st)
		}
		if up.confirmCursor != 1 || up.askCursor != 1 {
			t.Errorf("state %d: pgup moved an option cursor (confirm=%d ask=%d)", st, up.confirmCursor, up.askCursor)
		}

		down := up
		for range 10 {
			if down.vp.AtBottom() {
				break
			}
			down = fsKey(t, down, tea.KeyPressMsg{Code: tea.KeyPgDown})
		}
		if !down.vp.AtBottom() || !down.follow {
			t.Errorf("state %d: paging back to the tail did not re-follow: atBottom=%v follow=%v", st, down.vp.AtBottom(), down.follow)
		}
	}
}

// TestFSPromptWheelScrollsTranscript verifies the wheel scrolls the transcript
// behind a prompt while clicks stay inert (no accidental selection).
func TestFSPromptWheelScrollsTranscript(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)
	for i := range 40 {
		m.addNotice(fmt.Sprintf("line %d", i), dimStyle)
	}
	m.state = stateConfirm
	m.confirmCursor = 2
	m.follow = true
	m.rebuild()
	m.relayout()
	bottom := m.vp.YOffset()
	if bottom == 0 {
		t.Fatal("need a scrolled transcript; YOffset is 0")
	}

	up, _ := m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	m = up.(FSModel)
	if m.vp.YOffset() >= bottom {
		t.Errorf("wheel-up did not scroll the transcript (%d → %d)", bottom, m.vp.YOffset())
	}
	if m.confirmCursor != 2 {
		t.Errorf("wheel-up moved the option cursor to %d", m.confirmCursor)
	}

	click, _ := m.Update(tea.MouseClickMsg{X: 2, Y: 0, Button: tea.MouseLeft})
	m = click.(FSModel)
	if m.selecting {
		t.Error("clicking during a prompt started a transcript selection")
	}
}

// TestFSModelPickerPageKeysScrollTranscript verifies pgup/pgdn scroll the
// transcript behind the model picker instead of paging the option cursor, while
// the arrows still drive the list.
func TestFSModelPickerPageKeysScrollTranscript(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)
	for i := range 40 {
		m.addNotice(fmt.Sprintf("line %d", i), dimStyle)
	}
	m.state = stateModelSelect
	m.modelListAll = make([]parallelworks.ModelEntry, 30)
	for i := range m.modelListAll {
		m.modelListAll[i] = parallelworks.ModelEntry{ID: fmt.Sprintf("model-%d", i)}
	}
	m.modelList = m.modelListAll
	m.modelCursor = 10
	m.follow = true
	m.rebuild()
	m.relayout()
	bottom := m.vp.YOffset()
	if bottom == 0 {
		t.Fatal("need a scrolled transcript; YOffset is 0")
	}

	up := fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	if up.vp.YOffset() >= bottom {
		t.Errorf("pgup did not scroll the transcript up (%d → %d)", bottom, up.vp.YOffset())
	}
	if up.modelCursor != 10 {
		t.Errorf("pgup paged the model cursor to %d, want 10 (arrows-only)", up.modelCursor)
	}
	down := fsKey(t, up, tea.KeyPressMsg{Code: tea.KeyDown})
	if down.modelCursor != 11 {
		t.Errorf("down arrow did not move the model cursor: got %d, want 11", down.modelCursor)
	}
}

// TestFSSessionPickerPageKeysScrollTranscript verifies pgup/pgdn scroll the
// transcript behind the resume-session picker without moving its cursor.
func TestFSSessionPickerPageKeysScrollTranscript(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)
	for i := range 40 {
		m.addNotice(fmt.Sprintf("line %d", i), dimStyle)
	}
	m.state = stateSessionSelect
	m.sessionList = []SessionInfo{{Id: "a", Title: "one"}, {Id: "b", Title: "two"}}
	m.sessionCursor = 1
	m.follow = true
	m.rebuild()
	m.relayout()
	bottom := m.vp.YOffset()
	if bottom == 0 {
		t.Fatal("need a scrolled transcript; YOffset is 0")
	}

	up := fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	if up.vp.YOffset() >= bottom {
		t.Errorf("pgup did not scroll the transcript up (%d → %d)", bottom, up.vp.YOffset())
	}
	if up.sessionCursor != 1 {
		t.Errorf("pgup moved the session cursor to %d, want 1", up.sessionCursor)
	}
}

func TestTrimLastRune(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"ab", "a"},
		{"café", "caf"},
		{"日本", "日"},
		{"🎉", ""},
	} {
		if got := trimLastRune(tc.in); got != tc.want {
			t.Errorf("trimLastRune(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func withInlineAuthPrompt(t *testing.T) {
	t.Helper()
	orig := authPromptCmd
	authPromptCmd = func(agent AgentRunner) tea.Cmd {
		return func() tea.Msg {
			result, err := agent.ReauthenticateWithCredential("stub-secret")
			return authResultMsg{result: result, err: err}
		}
	}
	t.Cleanup(func() { authPromptCmd = orig })
}

// TestFSAuthUsesSecurePrompt verifies /auth invokes the shared auth prompt path
// instead of opening a TUI-owned credential input.
func TestFSAuthUsesSecurePrompt(t *testing.T) {
	withInlineAuthPrompt(t)
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent})
	m = sizedFS(t, m, 80, 24)

	mm, cmd := m.submitMessage("/auth")
	m = mm.(FSModel)
	if cmd == nil {
		t.Fatal("expected /auth to return a secure prompt command")
	}
	if m.state != stateReady {
		t.Fatalf("expected stateReady while external prompt runs, got %v", m.state)
	}

	u, _ := m.Update(cmd())
	m = u.(FSModel)
	if agent.reauthCount != 1 {
		t.Fatalf("expected one re-authentication, got %d", agent.reauthCount)
	}
	if agent.reauthCred != "stub-secret" {
		t.Fatalf("expected secure prompt credential to be used, got %q", agent.reauthCred)
	}
	if len(agent.appended) != 0 {
		t.Fatalf("/auth should not be persisted to input history, got %v", agent.appended)
	}
}

// TestFSAuthInlineCredentialNotStored verifies inline credentials are ignored
// and not persisted through the normal prompt history path.
func TestFSAuthInlineCredentialNotStored(t *testing.T) {
	withInlineAuthPrompt(t)
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent})
	m = sizedFS(t, m, 80, 24)

	secret := "my-secret-token"
	m.textarea.SetValue("/auth " + secret)
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = u.(FSModel)
	if cmd == nil {
		t.Fatal("expected /auth with inline args to still open secure prompt")
	}
	if len(agent.appended) != 0 {
		t.Fatalf("inline /auth should not be persisted to input history, got %v", agent.appended)
	}
	view := m.View().Content
	if strings.Contains(view, secret) {
		t.Errorf("inline /auth leaked plaintext in view:\n%s", view)
	}
}

// TestFSAuthPasteInlineCredentialNotStored verifies a pasted inline credential
// is wiped and routed to the secure prompt before it can be submitted.
func TestFSAuthPasteInlineCredentialNotStored(t *testing.T) {
	withInlineAuthPrompt(t)
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent})
	m = sizedFS(t, m, 80, 24)

	secret := "tok_pasted_secret_value"
	u, cmd := m.Update(tea.PasteMsg{Content: "/auth " + secret})
	m = u.(FSModel)
	if cmd == nil {
		t.Fatal("expected pasted inline /auth to open secure prompt")
	}
	if len(agent.appended) != 0 {
		t.Fatalf("pasted inline /auth should not be persisted to input history, got %v", agent.appended)
	}
	view := m.View().Content
	if strings.Contains(view, secret) {
		t.Errorf("pasted credential leaked plaintext:\n%s", view)
	}
	if m.textarea.Value() != "" {
		t.Fatalf("expected pasted inline credential to be cleared, got %q", m.textarea.Value())
	}
}

func TestSeedFromConversationSkipsRecordedBlocks(t *testing.T) {
	items := []HistoryItem{
		{Kind: "user", Text: "real prompt"},
		{Kind: "user", Text: "<command-input>/cost</command-input>\n<command-stdout>Token Usage: 0</command-stdout>"},
		{Kind: "user", Text: "<shell-input>ls</shell-input>\n<shell-stdout>file.txt</shell-stdout>"},
		{Kind: "assistant", Text: "an answer"},
		{Kind: "user", Text: "another prompt"},
	}
	got := seedFromConversation(nil, items)
	want := []string{"real prompt", "another prompt"}
	if len(got) != len(want) {
		t.Fatalf("seedFromConversation = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("seedFromConversation[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestFSResumeSkipsRecordedBlocksFromHistory covers the resume path: recorded
// command/shell blocks stored as user messages must not resurface in up-arrow
// recall, while real typed prompts still do.
func TestFSResumeSkipsRecordedBlocksFromHistory(t *testing.T) {
	agent := &stubAgent{
		mode: "accept-edits",
		convHistory: []HistoryItem{
			{Kind: "user", Text: "real prompt"},
			{Kind: "user", Text: "<command-input>/cost</command-input>\n<command-stdout>Token Usage: 0</command-stdout>"},
			{Kind: "user", Text: "<shell-input>ls</shell-input>\n<shell-stdout>file.txt</shell-stdout>"},
		},
	}
	m := NewFullscreenModel(Config{Agent: agent, ResumeHistory: true})
	m = sizedFS(t, m, 80, 24)

	for _, h := range m.inputHistory {
		if strings.HasPrefix(h, "<command-input>") || strings.HasPrefix(h, "<shell-input>") {
			t.Errorf("recorded block leaked into recall history: %q (all: %v)", h, m.inputHistory)
		}
	}
	found := false
	for _, h := range m.inputHistory {
		if h == "real prompt" {
			found = true
		}
	}
	if !found {
		t.Errorf("real prompt missing from recall history, got %v", m.inputHistory)
	}
}
