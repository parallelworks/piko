package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

// stubAgent is a no-op AgentRunner for exercising the TUI's view/update layer.
type stubAgent struct {
	mode        string
	sessions    []SessionInfo
	files       []string
	history     []string          // returned by LoadInputHistory
	appended    []string          // captures AppendInputHistory calls
	savedImages []ImageAttachment // captures SaveImageAttachment calls
	inTok       int64
	outTok      int64
	emptyModel  bool // Model() returns "" (unselected)
}

func (s *stubAgent) RunTurnStreaming(context.Context, string, ...ImageAttachment) <-chan any {
	ch := make(chan any)
	close(ch)
	return ch
}

func (s *stubAgent) SaveImageAttachment(seq int, data []byte, mime string) (string, error) {
	path := fmt.Sprintf("/tmp/stub/image-%d.png", seq)
	s.savedImages = append(s.savedImages, ImageAttachment{Path: path, Mime: mime, Data: data})
	return path, nil
}
func (s *stubAgent) Model() string {
	if s.emptyModel {
		return ""
	}
	return "me:test/model"
}
func (s *stubAgent) SetModel(string)                 {}
func (s *stubAgent) Allocation() string              { return "" }
func (s *stubAgent) SetAllocation(string)            {}
func (s *stubAgent) UsageStatusLine() string         { return "0 tokens" }
func (s *stubAgent) UsageTokens() (int64, int64)     { return s.inTok, s.outTok }
func (s *stubAgent) SaveModelPreference(string)      {}
func (s *stubAgent) SaveAllocationPreference(string) {}
func (s *stubAgent) PermissionModeString() string    { return s.mode }
func (s *stubAgent) CyclePermissionMode() string {
	m, _ := permissions.ParseMode(s.mode)
	s.mode = m.Cycle().String()
	return s.mode
}
func (s *stubAgent) HandleSlashCommand(context.Context, string, string) (string, error) {
	return "ok", nil
}
func (s *stubAgent) ResolveCustomCommand(string, string) (string, bool) { return "", false }
func (s *stubAgent) ResumableSessions() []SessionInfo                   { return s.sessions }
func (s *stubAgent) ResumeSession(string) error                         { return nil }
func (s *stubAgent) ConversationHistory() []HistoryItem {
	return []HistoryItem{{Kind: "user", Text: "prior question"}}
}
func (s *stubAgent) LoadInputHistory() []string  { return s.history }
func (s *stubAgent) AppendInputHistory(t string) { s.appended = append(s.appended, t) }
func (s *stubAgent) SearchFiles(query string) []string {
	var out []string
	for _, f := range s.files {
		if query == "" || strings.Contains(f, query) {
			out = append(out, f)
		}
	}
	return out
}

func sized(t *testing.T, m Model, w, h int) Model {
	t.Helper()
	updated, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return updated.(Model)
}

func TestViewDoesNotPanicAcrossStates(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	for _, st := range []agentState{
		stateReady, stateStreaming, stateToolExec, stateAskUser,
		stateConfirm, stateLoadingAllocations,
	} {
		m.state = st
		if out := m.View().Content; out == "" {
			t.Errorf("View() empty in state %d", st)
		}
	}
}

func TestViewReadyShowsInputAndStatus(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	m.state = stateReady
	out := m.View().Content

	if !strings.Contains(out, "accept edits on") {
		t.Errorf("ready view missing permission badge:\n%s", out)
	}
	if !strings.Contains(out, "me:test/model") {
		t.Errorf("ready view missing model in status bar:\n%s", out)
	}
	stripped := ansi.Strip(out)
	if !strings.Contains(stripped, strings.Repeat("─", 40)) {
		t.Errorf("ready view missing input rules:\n%s", out)
	}
	if !strings.Contains(stripped, "> Type a message") {
		t.Errorf("ready view missing input prompt:\n%s", out)
	}
}

func TestQuestionMarkTogglesShortcuts(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	m.state = stateReady

	q := tea.KeyPressMsg{Code: '?', Text: "?"}

	// ? on an empty prompt opens the grid instead of typing a literal character.
	updated, _ := m.handleKey(q)
	m = updated.(Model)
	if !m.showShortcuts {
		t.Fatal("? at an empty prompt should open the shortcuts grid")
	}
	if m.textarea.Value() != "" {
		t.Errorf("? should not be typed while opening the grid, got %q", m.textarea.Value())
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "to cycle mode") {
		t.Errorf("open grid missing shortcut rows:\n%s", m.View().Content)
	}

	// ? again collapses it.
	updated, _ = m.handleKey(q)
	m = updated.(Model)
	if m.showShortcuts {
		t.Fatal("second ? should collapse the shortcuts grid")
	}

	// With text in the input, ? is a literal character and never opens the grid.
	m.textarea.SetValue("what is this")
	updated, _ = m.handleKey(q)
	m = updated.(Model)
	if m.showShortcuts {
		t.Fatal("? with text in the input must not open the grid")
	}
	if !strings.HasSuffix(m.textarea.Value(), "?") {
		t.Errorf("? should be typed into a non-empty input, got %q", m.textarea.Value())
	}
}

func TestShortcutsGridClosesOnEscAndTyping(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	m.state = stateReady

	m.showShortcuts = true
	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = updated.(Model)
	if m.showShortcuts {
		t.Fatal("esc should close the shortcuts grid")
	}

	m.showShortcuts = true
	updated, _ = m.handleKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m = updated.(Model)
	if m.showShortcuts {
		t.Fatal("typing should dismiss the shortcuts grid")
	}
}

func TestSlashPalette(t *testing.T) {
	cmds := []SlashCommandInfo{
		{Name: "clear", Description: "Clear"},
		{Name: "compact", Description: "Compact"},
		{Name: "cost", Description: "Cost"},
		{Name: "help", Description: "Help"},
	}
	m := NewModel(Config{Agent: &stubAgent{mode: "read-only"}, Commands: cmds})
	m = sized(t, m, 80, 24)

	m.textarea.SetValue("hello")
	if m.paletteActive() {
		t.Error("palette should be inactive for normal text")
	}

	m.textarea.SetValue("/co")
	got := m.filteredCommands()
	if len(got) != 2 || got[0].Name != "compact" || got[1].Name != "cost" {
		t.Errorf("filteredCommands(/co) = %+v, want [compact cost]", got)
	}
	if !m.paletteActive() {
		t.Error("palette should be active while typing /co")
	}
	if !strings.Contains(m.View().Content, "compact") {
		t.Errorf("palette not rendered in view:\n%s", m.View().Content)
	}

	m.textarea.SetValue("/co ")
	if m.paletteActive() {
		t.Error("palette should deactivate once a space is typed")
	}
}

func TestResumePicker(t *testing.T) {
	sessions := []SessionInfo{
		{Id: "s1", Title: "fix the parser", Subtitle: "me:test/model · 12 msgs · Jun 1 10:00"},
		{Id: "s2", Title: "add tests", Subtitle: "me:test/model · 4 msgs · May 31 09:00"},
	}
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits", sessions: sessions}, ResumePicker: true})
	m = sized(t, m, 100, 30)

	if m.state != stateSessionSelect {
		t.Fatalf("ResumePicker should start in session-select, got state %d", m.state)
	}
	if len(m.sessionList) != 2 {
		t.Fatalf("session list not loaded: %+v", m.sessionList)
	}
	out := m.View().Content
	if !strings.Contains(out, "Resume a session") || !strings.Contains(out, "fix the parser") {
		t.Errorf("session picker not rendered:\n%s", out)
	}
	// No line may reach the terminal width in the picker either.
	for ln := range strings.SplitSeq(out, "\n") {
		if ansi.StringWidth(ln) >= 100 {
			t.Errorf("session picker line too wide: %q", ln)
		}
	}
}

func TestFilePicker(t *testing.T) {
	files := []string{"cmd/cli/main.go", "packages/web/index.tsx", "README.md"}
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits", files: files}})
	m = sized(t, m, 100, 30)

	if q, ok := atQuery("explain @web"); !ok || q != "web" {
		t.Fatalf("atQuery = (%q,%v), want (web,true)", q, ok)
	}
	if _, ok := atQuery("email a@b done"); ok {
		t.Error("atQuery should be false when the @token is not at the end")
	}

	m.textarea.SetValue("explain @web")
	m.refreshFileMatches()
	if !m.filePickerActive() {
		t.Fatalf("file picker should be active, matches=%v", m.fileMatches)
	}
	if len(m.fileMatches) != 1 || m.fileMatches[0] != "packages/web/index.tsx" {
		t.Errorf("matches = %v, want [packages/web/index.tsx]", m.fileMatches)
	}
	if !strings.Contains(m.View().Content, "packages/web/index.tsx") {
		t.Errorf("file picker not rendered:\n%s", m.View().Content)
	}

	m.insertFileSelection()
	if got := m.textarea.Value(); got != "explain @packages/web/index.tsx " {
		t.Errorf("after select value = %q", got)
	}
}

func TestRenderEditDiff(t *testing.T) {
	edit := renderEditDiff("EditFile", `{"path":"a.go","old_string":"foo\nbar","new_string":"baz"}`, 80, 0)
	plain := ansi.Strip(edit)
	if !strings.Contains(plain, "- foo") || !strings.Contains(plain, "- bar") || !strings.Contains(plain, "+ baz") {
		t.Errorf("edit diff missing +/- lines:\n%s", plain)
	}

	// A new file renders line-numbered content with no +/- markers.
	write := ansi.Strip(renderEditDiff("WriteFile", `{"path":"new.txt","content":"line1\nline2"}`, 80, 0))
	if !strings.Contains(write, "1  line1") || !strings.Contains(write, "2  line2") {
		t.Errorf("write diff should be line-numbered content:\n%s", write)
	}
	if strings.Contains(write, "+ ") || strings.Contains(write, "- ") {
		t.Errorf("new file should have no +/- markers:\n%s", write)
	}

	if d := renderEditDiff("ReadFile", `{"path":"x"}`, 80, 0); d != "" {
		t.Errorf("non-edit tool should produce no diff, got %q", d)
	}
	if d := renderEditDiff("EditFile", "not json", 80, 0); d != "" {
		t.Errorf("unparseable args should produce no diff, got %q", d)
	}
}

func TestRenderHistory(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	out := ansi.Strip(m.renderHistory([]HistoryItem{
		{Kind: "user", Text: "hello"},
		{Kind: "assistant", Text: "## Heading\n\nworld"},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"a.go"}`},
		{Kind: "tool_result", Text: "file contents"},
	}))
	for _, want := range []string{"hello", "world", "ReadFile"} {
		if !strings.Contains(out, want) {
			t.Errorf("history render missing %q:\n%s", want, out)
		}
	}
}

func TestRenderHistorySpacing(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	out := ansi.Strip(m.renderHistory([]HistoryItem{
		{Kind: "user", Text: "first"},
		{Kind: "assistant", Text: "second"},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"a.go"}`},
		{Kind: "tool_result", Text: "third"},
	}))

	if !strings.Contains(out, "first\n\n") {
		t.Errorf("expected a blank line between the user and assistant messages:\n%q", out)
	}
	if !strings.Contains(out, "second\n\n") {
		t.Errorf("expected a blank line between the assistant message and the tool call:\n%q", out)
	}
	if !strings.Contains(out, "\n    ⎿ third") {
		t.Errorf("tool result should directly follow its tool call:\n%q", out)
	}
	if strings.Contains(out, "\n\n    ⎿ third") {
		t.Errorf("there should be no blank line between a tool call and its result:\n%q", out)
	}
}

func TestResumeHistoryRendersOnStartup(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}, ResumeHistory: true})
	if !m.resumePending {
		t.Fatal("resumePending should be set when ResumeHistory is true")
	}
	updated, cmd := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	mm := updated.(Model)
	if mm.resumePending {
		t.Error("resumePending should clear after the first resize")
	}
	if cmd == nil {
		t.Error("expected a command to print the resumed history")
	}
}

func TestAskModalSingleSelect(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	ch := make(chan AskAnswer, 1)

	m.agentEvents = make(chan any) // a live turn is waiting on the answer
	updated, _ := m.Update(AskUserRequestMsg{
		Question: "Pick one",
		Header:   "Choice",
		Options:  []AskOption{{Label: "Alpha"}, {Label: "Beta"}},
		Response: ch,
	})
	m = updated.(Model)
	if m.state != stateAskUser {
		t.Fatalf("expected ask state, got %d", m.state)
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "Alpha") {
		t.Errorf("option not rendered:\n%s", ansi.Strip(m.View().Content))
	}

	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyDown}, {Code: tea.KeyEnter}} {
		u, _ := m.handleKey(k)
		m = u.(Model)
	}
	select {
	case ans := <-ch:
		if ans.Text != "Beta" {
			t.Errorf("answer = %q, want Beta", ans.Text)
		}
	default:
		t.Error("no answer sent")
	}
}

func TestAskModalDigitJump(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	ch := make(chan AskAnswer, 1)

	m.agentEvents = make(chan any) // a live turn is waiting on the answer
	updated, _ := m.Update(AskUserRequestMsg{
		Question: "Pick one",
		Header:   "Choice",
		Options:  []AskOption{{Label: "Alpha"}, {Label: "Beta"}},
		Response: ch,
	})
	m = updated.(Model)

	for _, k := range []tea.KeyPressMsg{{Code: '2'}, {Code: tea.KeyEnter}} {
		u, _ := m.handleKey(k)
		m = u.(Model)
	}
	select {
	case ans := <-ch:
		if ans.Text != "Beta" {
			t.Errorf("answer = %q, want Beta", ans.Text)
		}
	default:
		t.Error("no answer sent")
	}
}

func TestAskModalChatAboutThis(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	ch := make(chan AskAnswer, 1)

	m.agentEvents = make(chan any) // a live turn is waiting on the answer
	updated, _ := m.Update(AskUserRequestMsg{
		Question: "Pick one",
		Header:   "Choice",
		Options:  []AskOption{{Label: "Alpha"}, {Label: "Beta"}},
		Response: ch,
	})
	m = updated.(Model)
	if !strings.Contains(ansi.Strip(m.View().Content), "Chat about this") {
		t.Fatalf("chat row not rendered:\n%s", ansi.Strip(m.View().Content))
	}

	// "4" jumps to the chat row (options are 1-2, write-my-own is 3), enter opens
	// free text, and the typed message comes back flagged as chat.
	for _, k := range []tea.KeyPressMsg{{Code: '4'}, {Code: tea.KeyEnter}} {
		u, _ := m.handleKey(k)
		m = u.(Model)
	}
	if !m.askOther || !m.askChat {
		t.Fatalf("expected chat free-text mode, askOther=%v askChat=%v", m.askOther, m.askChat)
	}
	m.textarea.SetValue("why do you need this?")
	u, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = u.(Model)

	select {
	case ans := <-ch:
		if !ans.Chat || ans.Text != "why do you need this?" {
			t.Errorf("answer = %+v, want chat with message", ans)
		}
	default:
		t.Error("no answer sent")
	}
}

func TestAskModalEscInterruptsTurn(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	ch := make(chan AskAnswer, 1)

	ctx, cancel := context.WithCancel(t.Context())
	m.cancelTurn = cancel

	m.agentEvents = make(chan any) // a live turn is waiting on the answer
	updated, _ := m.Update(AskUserRequestMsg{
		Question: "Pick one",
		Header:   "Choice",
		Options:  []AskOption{{Label: "Alpha"}, {Label: "Beta"}},
		Response: ch,
	})
	m = updated.(Model)

	u, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = u.(Model)

	select {
	case <-ctx.Done():
	default:
		t.Error("esc on a question should cancel the turn context")
	}
	select {
	case ans := <-ch:
		t.Errorf("esc should not answer the question, got %+v", ans)
	default:
	}
	if m.state != stateReady {
		t.Errorf("state = %d, want ready after esc interrupt", m.state)
	}
	if m.askResponseCh != nil || m.askOptions != nil {
		t.Error("ask state not cleared after esc interrupt")
	}
}

func TestAskModalCtrlCInterruptsTurn(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	ch := make(chan AskAnswer, 1)

	ctx, cancel := context.WithCancel(t.Context())
	m.cancelTurn = cancel

	m.agentEvents = make(chan any)
	updated, _ := m.Update(AskUserRequestMsg{
		Question: "Pick one",
		Options:  []AskOption{{Label: "Alpha"}},
		Response: ch,
	})
	m = updated.(Model)

	u, _ := m.handleKey(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = u.(Model)

	if m.state != stateReady {
		t.Errorf("state = %d, want ready — ctrl+c on a question must stop the turn, not exit the session", m.state)
	}
	select {
	case <-ctx.Done():
	default:
		t.Error("ctrl+c on a question should cancel the turn context")
	}
}

func TestAskRequestAfterInterruptAutoDismissed(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	ch := make(chan AskAnswer, 1)

	// agentEvents is nil: the turn was already interrupted.
	updated, _ := m.Update(AskUserRequestMsg{Question: "Pick one", Response: ch})
	m = updated.(Model)

	if m.state == stateAskUser {
		t.Error("question for a dead turn should not open the modal")
	}
	select {
	case <-ch:
	default:
		t.Error("question for a dead turn should be answered immediately so nothing is left waiting")
	}
}

func TestAskModalEscKeepsMidTurnDraft(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	ch := make(chan AskAnswer, 1)
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.cancelTurn = cancel
	m.lastSent = "fix the login test"
	m.textarea.SetValue("also update the docs")

	m.agentEvents = make(chan any)
	updated, _ := m.Update(AskUserRequestMsg{
		Question: "Pick one",
		Options:  []AskOption{{Label: "Alpha"}},
		Response: ch,
	})
	m = updated.(Model)

	u, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = u.(Model)
	if got := m.textarea.Value(); got != "also update the docs" {
		t.Errorf("input after esc = %q, want the mid-turn draft kept (not the previous message restored)", got)
	}
}

func TestAskModalMultiSelect(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	ch := make(chan AskAnswer, 1)

	m.agentEvents = make(chan any) // a live turn is waiting on the answer
	updated, _ := m.Update(AskUserRequestMsg{
		Question:    "Pick many",
		MultiSelect: true,
		Options:     []AskOption{{Label: "A"}, {Label: "B"}, {Label: "C"}},
		Response:    ch,
	})
	m = updated.(Model)

	space := tea.KeyPressMsg{Code: tea.KeySpace}
	for _, k := range []tea.KeyPressMsg{space, {Code: tea.KeyDown}, {Code: tea.KeyDown}, space, {Code: tea.KeyEnter}} {
		u, _ := m.handleKey(k)
		m = u.(Model)
	}
	select {
	case ans := <-ch:
		if ans.Text != "A, C" {
			t.Errorf("answer = %q, want %q", ans.Text, "A, C")
		}
	default:
		t.Error("no answer sent")
	}
}

func TestInterruptCancelsTurn(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	ctx, cancel := context.WithCancel(t.Context())
	m.cancelTurn = cancel
	m.state = stateStreaming

	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	mm := updated.(Model)

	select {
	case <-ctx.Done():
	default:
		t.Error("turn context should be cancelled after Esc interrupt")
	}
	if mm.cancelTurn != nil {
		t.Error("cancelTurn should be cleared after interrupt")
	}
	if mm.state != stateReady {
		t.Errorf("state should be ready after interrupt, got %d", mm.state)
	}
}

func TestInterruptRestoresLastSent(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.cancelTurn = cancel
	m.state = stateStreaming
	m.lastSent = "fix the flaky login test"

	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	mm := updated.(Model)
	if got := mm.textarea.Value(); got != "fix the flaky login test" {
		t.Errorf("input after interrupt = %q, want the interrupted message", got)
	}
}

func TestInterruptKeepsTypedDraft(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.cancelTurn = cancel
	m.state = stateStreaming
	m.lastSent = "fix the flaky login test"
	m.textarea.SetValue("actually try this instead")

	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	mm := updated.(Model)
	if got := mm.textarea.Value(); got != "actually try this instead" {
		t.Errorf("input after interrupt = %q, want the in-progress draft kept", got)
	}
}

func TestViewHasNoFullWidthSeparators(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "read-only"}})
	m = sized(t, m, 80, 24)
	m.state = stateToolExec
	// A long run of ─ outside the input box would indicate the old separator
	// bleed source returned. The input box's edge-to-edge rules are lines of
	// nothing but ─, so skip those.
	for ln := range strings.SplitSeq(m.View().Content, "\n") {
		plain := ansi.Strip(ln)
		if plain != "" && strings.TrimRight(plain, "─") == "" {
			continue
		}
		if strings.Contains(plain, strings.Repeat("─", 40)) {
			t.Errorf("tool-exec view contains a full-width ─ separator:\n%q", ln)
		}
	}
}

// TestViewNeverWraps guards the resize invariant: no live-region line may reach
// the terminal width, or the inline renderer miscounts rows and corrupts on
// resize. Checked across several widths and states, including a long streaming
// buffer and a wide tool name.
func TestViewNeverWraps(t *testing.T) {
	for _, w := range []int{40, 80, 120, 200} {
		m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
		m = sized(t, m, w, 30)
		m.streamBuf = strings.Repeat("word ", 200)
		m.queued = []string{strings.Repeat("queued ", 100)}
		for _, st := range []agentState{stateReady, stateStreaming, stateToolExec, stateConfirm} {
			m.state = st
			m.currentTool = strings.Repeat("ToolName", 40)
			for ln := range strings.SplitSeq(m.View().Content, "\n") {
				if vw := ansi.StringWidth(ln); vw >= w {
					t.Errorf("width=%d state=%d: line width %d >= terminal width\n%q", w, st, vw, ln)
				}
			}
		}
	}
}

func TestConfirmPromptSurvivesLateToolStart(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	updated, _ := m.Update(agentStartedMsg{events: make(chan any, 4)})
	m = updated.(Model)

	resp := make(chan ConfirmResult, 1)
	updated, _ = m.Update(ConfirmRequestMsg{Command: "gh pr list", Reason: "shell command", Result: resp})
	m = updated.(Model)
	if m.state != stateConfirm {
		t.Fatalf("state = %d, want stateConfirm", m.state)
	}

	// A buffered tool_start arriving after the prompt must not clobber the menu.
	updated, _ = m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"gh pr list"}`})
	m = updated.(Model)
	if m.state != stateConfirm {
		t.Fatalf("late tool_start clobbered the confirm prompt: state = %d", m.state)
	}
	if !strings.Contains(m.View().Content, "Yes, allow this command") {
		t.Error("confirm menu no longer rendered")
	}

	// The prompt must still be answerable.
	updated, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(Model)
	select {
	case r := <-resp:
		if !r.Allowed {
			t.Error("enter on first option should approve")
		}
	default:
		t.Error("no confirm result sent after answering")
	}
	if m.state != stateToolExec {
		t.Errorf("state after approval = %d, want stateToolExec", m.state)
	}
}

func TestConfirmPromptSurvivesLateChunk(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	updated, _ := m.Update(agentStartedMsg{events: make(chan any, 4)})
	m = updated.(Model)

	resp := make(chan ConfirmResult, 1)
	updated, _ = m.Update(ConfirmRequestMsg{Command: "ls", Reason: "shell command", Result: resp})
	m = updated.(Model)

	updated, _ = m.Update(agentStreamChunkMsg{Content: "late text"})
	m = updated.(Model)
	if m.state != stateConfirm {
		t.Errorf("late chunk clobbered the confirm prompt: state = %d", m.state)
	}
	if m.streamBuf != "late text" {
		t.Errorf("streamBuf = %q, want late chunk buffered", m.streamBuf)
	}
}

func TestStaleConfirmAfterInterruptIsDenied(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	// No active turn (agentEvents nil), as after an Esc interrupt.
	resp := make(chan ConfirmResult, 1)
	updated, _ := m.Update(ConfirmRequestMsg{Command: "ls", Reason: "shell command", Result: resp})
	m = updated.(Model)
	if m.state == stateConfirm {
		t.Error("stale confirm should not open a prompt")
	}
	select {
	case r := <-resp:
		if r.Allowed {
			t.Error("stale confirm must be denied")
		}
	default:
		t.Error("stale confirm left the agent waiting (no denial sent)")
	}
}

func TestCtrlCArmsThenQuitsOnEmptyPrompt(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	m.state = stateReady

	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

	updated, _ := m.handleKey(ctrlC)
	m = updated.(Model)
	if m.quitting {
		t.Fatal("first ctrl+c on an empty prompt must not quit")
	}
	if !m.exitArmed {
		t.Fatal("first ctrl+c should arm exit")
	}
	if !strings.Contains(m.View().Content, "press ctrl+c again to exit") {
		t.Errorf("armed status hint missing:\n%s", m.View().Content)
	}

	updated, _ = m.handleKey(ctrlC)
	m = updated.(Model)
	if !m.quitting {
		t.Error("second ctrl+c should quit")
	}
}

func TestCtrlCClearsNonEmptyInput(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	m.state = stateReady
	m.textarea.SetValue("half-written prompt")

	updated, _ := m.handleKey(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = updated.(Model)
	if m.quitting {
		t.Error("ctrl+c with text in the input must clear it, not quit")
	}
	if strings.TrimSpace(m.textarea.Value()) != "" {
		t.Errorf("input not cleared, got %q", m.textarea.Value())
	}
	if m.exitArmed {
		t.Error("clearing input should not arm exit")
	}
}

func TestCtrlCExitGuardDisarmedByOtherKey(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	m.state = stateReady

	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

	updated, _ := m.handleKey(ctrlC)
	m = updated.(Model)
	if !m.exitArmed {
		t.Fatal("first ctrl+c should arm exit")
	}

	// A stray keystroke must reset the guard so it can't accumulate into a quit.
	updated, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = updated.(Model)
	if m.exitArmed {
		t.Fatal("a non-ctrl+c key should disarm exit")
	}

	updated, _ = m.handleKey(ctrlC)
	m = updated.(Model)
	if m.quitting {
		t.Error("ctrl+c after the guard was reset should re-arm, not quit")
	}
	if !m.exitArmed {
		t.Error("ctrl+c after a reset should re-arm exit")
	}
}

func TestCtrlCInterruptsTurnWithoutQuitting(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	updated, _ := m.Update(agentStartedMsg{events: make(chan any, 4)})
	m = updated.(Model)
	if m.state != stateStreaming {
		t.Fatalf("state = %d, want stateStreaming", m.state)
	}

	updated, _ = m.handleKey(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = updated.(Model)
	if m.quitting {
		t.Error("ctrl+c during a turn should interrupt it, not quit")
	}
	if m.state != stateReady {
		t.Errorf("state after interrupt = %d, want stateReady", m.state)
	}
}

func TestStreamedTextCommittedOnToolStart(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	updated, _ := m.Update(agentStartedMsg{events: make(chan any, 4)})
	m = updated.(Model)

	updated, _ = m.Update(agentStreamChunkMsg{Content: "let me check the router config"})
	m = updated.(Model)

	updated, cmd := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"ls"}`})
	m = updated.(Model)
	if m.streamBuf != "" {
		t.Errorf("streamBuf should be flushed to the transcript on tool start, got %q", m.streamBuf)
	}
	if !m.turnTextCommitted {
		t.Error("turnTextCommitted should be set after flushing streamed text")
	}
	if m.state != stateToolExec {
		t.Errorf("state = %d, want stateToolExec", m.state)
	}
	if cmd == nil {
		t.Error("expected commands to print the flushed text and tool header")
	}
}

func TestQueueMessageWhileStreaming(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	updated, _ := m.Update(agentStartedMsg{events: make(chan any, 4)})
	m = updated.(Model)
	if m.state != stateStreaming {
		t.Fatalf("state = %d, want stateStreaming", m.state)
	}

	m.textarea.SetValue("do this next")
	updated, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(Model)

	if len(m.queued) != 1 || m.queued[0] != "do this next" {
		t.Fatalf("queued = %v, want [do this next]", m.queued)
	}
	if strings.TrimSpace(m.textarea.Value()) != "" {
		t.Errorf("textarea should clear after queueing, got %q", m.textarea.Value())
	}
	if m.state != stateStreaming {
		t.Errorf("queueing must not change the turn state, got %d", m.state)
	}
}

func TestQueuedMessageFlushesOnTurnDone(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	updated, _ := m.Update(agentStartedMsg{events: make(chan any, 4)})
	m = updated.(Model)
	m.queued = []string{"second task", "third task"}

	updated, cmd := m.Update(agentTurnDoneMsg{Content: "done"})
	m = updated.(Model)

	if m.state != stateStreaming {
		t.Fatalf("a queued message should start a fresh turn; state = %d", m.state)
	}
	if len(m.queued) != 1 || m.queued[0] != "third task" {
		t.Fatalf("queue should drain exactly one message, got %v", m.queued)
	}
	if cmd == nil {
		t.Error("expected commands to print the response and start the next turn")
	}
}

func TestQueuedSlashCommandFlushes(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	updated, _ := m.Update(agentStartedMsg{events: make(chan any, 4)})
	m = updated.(Model)
	m.queued = []string{"/model"}

	updated, _ = m.Update(agentTurnDoneMsg{Content: "done"})
	m = updated.(Model)

	// "/model" routes through the same path as a typed command, opening the picker.
	if m.state != stateLoadingModels {
		t.Errorf("queued /model should open the model picker; state = %d", m.state)
	}
	if len(m.queued) != 0 {
		t.Errorf("queue should be drained, got %v", m.queued)
	}
}

// A queued slash command that completes synchronously (e.g. /help) must not
// strand the messages queued behind it — the drain keeps going to the next one.
func TestQueuedNonTurnSlashCommandDrainsRest(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	updated, _ := m.Update(agentStartedMsg{events: make(chan any, 4)})
	m = updated.(Model)
	m.queued = []string{"/help", "do this"}

	updated, _ = m.Update(agentTurnDoneMsg{Content: "done"})
	m = updated.(Model)

	if m.state != stateStreaming {
		t.Fatalf("drain should run /help then start a turn for the next message; state = %d", m.state)
	}
	if len(m.queued) != 0 {
		t.Fatalf("queue should be fully drained, got %v", m.queued)
	}
}

// A queued slash command that opens a picker holds the rest of the queue until
// the picker closes, then drains it rather than stranding it.
func TestQueuedPickerCommandDrainsAfterClose(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	updated, _ := m.Update(agentStartedMsg{events: make(chan any, 4)})
	m = updated.(Model)
	m.queued = []string{"/model", "do this"}

	updated, _ = m.Update(agentTurnDoneMsg{Content: "done"})
	m = updated.(Model)
	updated, _ = m.Update(modelsLoadedMsg{})
	m = updated.(Model)

	if m.state != stateModelSelect {
		t.Fatalf("queued /model should open the model picker; state = %d", m.state)
	}
	if len(m.queued) != 1 || m.queued[0] != "do this" {
		t.Fatalf("the rest of the queue should wait behind the picker, got %v", m.queued)
	}

	updated, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = updated.(Model)

	if m.state != stateStreaming {
		t.Fatalf("closing the picker should drain the waiting message into a turn; state = %d", m.state)
	}
	if len(m.queued) != 0 {
		t.Fatalf("queue should be drained after the picker closes, got %v", m.queued)
	}
}

func TestInterruptDiscardsQueue(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	_, cancel := context.WithCancel(t.Context())
	m.cancelTurn = cancel
	m.state = stateStreaming
	m.queued = []string{"queued one", "queued two"}

	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = updated.(Model)

	if len(m.queued) != 0 {
		t.Errorf("interrupt should discard queued messages, got %v", m.queued)
	}
	if m.state != stateReady {
		t.Errorf("state after interrupt = %d, want stateReady", m.state)
	}
}

func TestErrorDiscardsQueue(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	updated, _ := m.Update(agentStartedMsg{events: make(chan any, 4)})
	m = updated.(Model)
	m.queued = []string{"queued one"}

	updated, _ = m.Update(agentErrorMsg{Err: context.DeadlineExceeded})
	m = updated.(Model)

	if len(m.queued) != 0 {
		t.Errorf("an errored turn should discard queued messages, got %v", m.queued)
	}
	if m.state != stateReady {
		t.Errorf("state after error = %d, want stateReady", m.state)
	}
}

func TestUpArrowRecallsMostRecentQueued(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	m.state = stateStreaming
	m.queued = []string{"first", "second"}

	// Empty input → up pulls the last queued message back into the box.
	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyUp})
	m = updated.(Model)
	if len(m.queued) != 1 || m.queued[0] != "first" {
		t.Fatalf("up on empty input should pop the last queued, got %v", m.queued)
	}
	if got := m.textarea.Value(); got != "second" {
		t.Fatalf("recalled message should populate the input, got %q", got)
	}

	// With text present, up edits the textarea and leaves the queue alone.
	m.textarea.SetValue("abc")
	updated, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyUp})
	m = updated.(Model)
	if len(m.queued) != 1 {
		t.Errorf("up with text present must not touch the queue, got %v", m.queued)
	}
}

func TestQueuedMessagesRenderInStreamingView(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	m.state = stateStreaming
	m.queued = []string{"render me please"}

	out := ansi.Strip(m.View().Content)
	if !strings.Contains(out, "render me please") {
		t.Errorf("queued message not shown in the streaming view:\n%s", out)
	}
	if !strings.Contains(out, "1 queued") {
		t.Errorf("status bar should reflect the queued count:\n%s", out)
	}
}

func TestEmptyFinalResponseAfterMidTurnCommit(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)

	updated, _ := m.Update(agentStartedMsg{events: make(chan any, 4)})
	m = updated.(Model)
	m.turnTextCommitted = true // text was flushed at a tool boundary this turn

	updated, _ = m.Update(agentTurnDoneMsg{Content: ""})
	m = updated.(Model)
	if m.state != stateReady {
		t.Errorf("state = %d, want stateReady", m.state)
	}
	if m.turnTextCommitted {
		t.Error("turnTextCommitted should reset at turn end")
	}
}

func pressKey(t *testing.T, m Model, k tea.KeyPressMsg) Model {
	t.Helper()
	u, _ := m.handleKey(k)
	return u.(Model)
}

func TestShiftTabCyclesPermissionMidTurn(t *testing.T) {
	shiftTab := tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	if shiftTab.String() != "shift+tab" {
		t.Fatalf("shift+tab constructs as %q, want shift+tab", shiftTab.String())
	}

	stub := &stubAgent{mode: "read-only"}
	m := NewModel(Config{Agent: stub})
	m = sized(t, m, 80, 24)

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
		m = pressKey(t, m, shiftTab)
		if stub.mode != tc.want {
			t.Errorf("shift+tab in state %d: mode = %q, want %q", tc.state, stub.mode, tc.want)
		}
	}

	// A modal picker owns its keys — shift+tab must not cycle there.
	stub.mode = "read-only"
	m.state = stateModelSelect
	m = pressKey(t, m, shiftTab)
	if stub.mode != "read-only" {
		t.Errorf("shift+tab in model-select should not cycle, mode = %q", stub.mode)
	}
}

func TestInputHistoryRecall(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewModel(Config{Agent: stub})
	m = sized(t, m, 80, 24)

	m.recordHistory("first")
	m.recordHistory("second")
	if len(stub.appended) != 2 || stub.appended[1] != "second" {
		t.Fatalf("recordHistory should persist each new prompt, got %v", stub.appended)
	}

	m.textarea.SetValue("draft") // half-typed input, preserved across recall
	up := tea.KeyPressMsg{Code: tea.KeyUp}
	down := tea.KeyPressMsg{Code: tea.KeyDown}

	steps := []struct {
		key  tea.KeyPressMsg
		want string
	}{
		{up, "second"},
		{up, "first"},
		{up, "first"}, // clamps at the oldest entry
		{down, "second"},
		{down, "draft"}, // restores the draft past the newest entry
	}
	for i, s := range steps {
		m = pressKey(t, m, s.key)
		if got := m.textarea.Value(); got != s.want {
			t.Fatalf("step %d: textarea = %q, want %q", i, got, s.want)
		}
	}
}

func TestInputHistoryDedup(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", history: []string{"old"}}
	m := NewModel(Config{Agent: stub})
	m = sized(t, m, 80, 24)
	if len(m.inputHistory) != 1 || m.inputHistory[0] != "old" {
		t.Fatalf("NewModel should load persisted history, got %v", m.inputHistory)
	}

	m.recordHistory("same")
	m.recordHistory("same") // consecutive duplicate
	if got := m.inputHistory; len(got) != 2 {
		t.Fatalf("consecutive dup should not grow history, got %v", got)
	}
	if len(stub.appended) != 1 {
		t.Errorf("dup should not be persisted twice, got %v", stub.appended)
	}
}

func TestInputHistorySeedsFromResume(t *testing.T) {
	// stubAgent.ConversationHistory returns one user message ("prior question").
	stub := &stubAgent{mode: "accept-edits", history: []string{"old"}}
	m := NewModel(Config{Agent: stub, ResumeHistory: true})

	want := []string{"old", "prior question"}
	if len(m.inputHistory) != len(want) {
		t.Fatalf("seeded history = %v, want %v", m.inputHistory, want)
	}
	for i := range want {
		if m.inputHistory[i] != want[i] {
			t.Errorf("history[%d] = %q, want %q", i, m.inputHistory[i], want[i])
		}
	}
	if m.historyIdx != len(want) {
		t.Errorf("historyIdx = %d, want %d (resting on the draft)", m.historyIdx, len(want))
	}
}

func TestInputHistoryNavPastSlashCommand(t *testing.T) {
	// A recalled "/command" must not trap navigation in the slash palette.
	stub := &stubAgent{mode: "accept-edits", history: []string{"alpha", "/model"}}
	m := NewModel(Config{Agent: stub, Commands: []SlashCommandInfo{{Name: "model"}, {Name: "clear"}}})
	m = sized(t, m, 80, 24)

	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if m.textarea.Value() != "/model" {
		t.Fatalf("Up should recall /model, got %q", m.textarea.Value())
	}
	if m.paletteActive() {
		t.Error("palette must stay dormant while browsing a recalled slash command")
	}

	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if m.textarea.Value() != "alpha" {
		t.Fatalf("second Up should reach alpha, not stay trapped on /model, got %q", m.textarea.Value())
	}

	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if m.textarea.Value() != "/model" {
		t.Fatalf("Down should walk forward to /model, got %q", m.textarea.Value())
	}

	// Editing the recalled command exits browsing and re-enables the palette.
	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if m.browsingHistory() {
		t.Error("editing a recalled entry should exit history browsing")
	}
	if !m.paletteActive() {
		t.Errorf("palette should reactivate after editing the recalled command; value=%q", m.textarea.Value())
	}
}

func TestInputHistoryEscExitsBrowsing(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", history: []string{"alpha", "beta"}}
	m := NewModel(Config{Agent: stub})
	m = sized(t, m, 80, 24)

	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if !m.browsingHistory() {
		t.Fatal("should be browsing history after Up")
	}

	// First esc arms the clear (input untouched); the second clears it.
	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if !m.clearArmed {
		t.Fatal("first Esc on a non-empty input should arm the clear, not clear it")
	}
	if m.textarea.Value() != "beta" {
		t.Errorf("first Esc should leave the input intact, got %q", m.textarea.Value())
	}

	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.textarea.Value() != "" {
		t.Errorf("second Esc should clear the input, got %q", m.textarea.Value())
	}
	if m.browsingHistory() {
		t.Error("second Esc should exit history browsing, leaving the cursor on the draft")
	}

	// Up after Esc re-recalls the newest entry rather than skipping it.
	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if m.textarea.Value() != "beta" {
		t.Errorf("Up after Esc should recall the newest entry, got %q", m.textarea.Value())
	}
}

func TestEscArmsThenClearsInput(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	m.state = stateReady
	m.textarea.SetValue("half-written prompt")

	// First esc arms the clear and shows the hint, but keeps the input.
	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if !m.clearArmed {
		t.Fatal("first esc should arm the clear")
	}
	if m.textarea.Value() != "half-written prompt" {
		t.Errorf("first esc should not clear the input, got %q", m.textarea.Value())
	}
	if !strings.Contains(ansi.Strip(m.View().Content), clearHint) {
		t.Errorf("armed hint missing:\n%s", m.View().Content)
	}

	// Second esc clears the input and disarms.
	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.clearArmed {
		t.Error("second esc should disarm")
	}
	if strings.TrimSpace(m.textarea.Value()) != "" {
		t.Errorf("second esc should clear the input, got %q", m.textarea.Value())
	}
}

func TestEscArmDisarmedByOtherKey(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	m.state = stateReady
	m.textarea.SetValue("keep me")

	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if !m.clearArmed {
		t.Fatal("first esc should arm the clear")
	}

	// Any other key disarms, so a later lone esc re-arms instead of clearing.
	m = pressKey(t, m, tea.KeyPressMsg{Code: 'x', Text: "x"})
	if m.clearArmed {
		t.Fatal("a non-esc key should disarm the clear")
	}
	if !strings.Contains(m.textarea.Value(), "keep me") {
		t.Errorf("input should be intact after disarm, got %q", m.textarea.Value())
	}
}

func TestInputHistoryMultilineRecall(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", history: []string{"older", "line1\nline2"}}
	m := NewModel(Config{Agent: stub})
	m = sized(t, m, 80, 24)

	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if m.textarea.Value() != "line1\nline2" {
		t.Fatalf("Up should recall the multi-line entry, got %q", m.textarea.Value())
	}
	// Cursor lands on the last line, so the next Up moves within the entry, not to older.
	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if m.textarea.Value() != "line1\nline2" {
		t.Errorf("Up on the last line should move the cursor, not recall; got %q", m.textarea.Value())
	}
	// Now on the first line, Up recalls the older entry.
	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if m.textarea.Value() != "older" {
		t.Errorf("Up on the first line should recall the older entry, got %q", m.textarea.Value())
	}
}

func TestInputHistoryUpIgnoredMidText(t *testing.T) {
	m := NewModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sized(t, m, 80, 24)
	m.recordHistory("recalled")

	m.textarea.SetValue("line one\nline two") // cursor rests on the last line
	if m.textarea.Line() == 0 {
		t.Fatal("precondition: cursor should be below the first line")
	}

	idxBefore := m.historyIdx
	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if got := m.textarea.Value(); got != "line one\nline two" {
		t.Errorf("Up below the first line should move the cursor, not recall; value = %q", got)
	}
	if m.historyIdx != idxBefore {
		t.Errorf("historyIdx changed on a no-op Up: %d -> %d", idxBefore, m.historyIdx)
	}
}
