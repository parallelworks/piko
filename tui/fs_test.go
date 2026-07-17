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

// pickerRowY is the absolute screen row of a footer picker's row at the given
// item offset, mirroring the click mapping (the "↑ more" hint shifts rows down).
func pickerRowY(m FSModel, moreAbove, offset int) int {
	y := m.pickerFirstRowY()
	if moreAbove > 0 {
		y++
	}
	return y + offset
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

	// Every overlay picker enables click/wheel/hover selection (AllMotion so hover
	// motion is reported without a button held).
	for _, st := range []agentState{
		stateModelSelect, stateConfirm, stateAskUser,
		stateSettings, stateAllocationSelect, stateSessionSelect,
	} {
		m.state = st
		if got := m.View().MouseMode; got != tea.MouseModeAllMotion {
			t.Errorf("picker state %d MouseMode = %v, want AllMotion", st, got)
		}
	}

	// A loading spinner takes no input, so mouse reporting stays off.
	m.state = stateLoadingModels
	if got := m.View().MouseMode; got != tea.MouseModeNone {
		t.Errorf("loading MouseMode = %v, want None", got)
	}
}

func fsPickerWithModels(t *testing.T, agent *stubAgent, models []parallelworks.ModelEntry) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Agent: agent})
	m = sizedFS(t, m, 80, 24)
	u, _ := m.Update(modelsLoadedMsg{Models: models})
	m = u.(FSModel)
	if m.state != stateModelSelect {
		t.Fatalf("state = %v, want model select", m.state)
	}
	if len(m.modelPicker.rows) == 0 {
		t.Fatal("modelRows not built when the picker opened")
	}
	return m
}

func TestFSModelPickerFilterNarrows(t *testing.T) {
	openai, zai := "OpenAI", "Z.ai"
	m := fsPickerWithModels(t, &stubAgent{mode: "accept-edits"}, []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5", Provider: &openai},
		{ID: "org:OpenAI/gpt-5-codex", Provider: &openai},
		{ID: "org:Z.ai/glm-5", Provider: &zai},
	})
	for _, r := range "glm" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r})
		m = u.(FSModel)
	}
	if len(m.modelList) != 1 || m.modelList[0].ID != "org:Z.ai/glm-5" {
		t.Fatalf("filter %q narrowed to %d models, want just glm-5", m.modelPicker.filter, len(m.modelList))
	}
	if m.modelPicker.cursor != 0 || m.modelPicker.scroll != 0 {
		t.Errorf("filter should reset to top: cursor=%d scroll=%d", m.modelPicker.cursor, m.modelPicker.scroll)
	}
}

// A filter that matches nothing keeps the picker and its search box in place
// and shows a no-results message rather than collapsing to a blank area.
func TestFSModelPickerNoResultsMessage(t *testing.T) {
	openai := "OpenAI"
	m := fsPickerWithModels(t, &stubAgent{mode: "accept-edits"}, []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5", Provider: &openai},
	})
	for _, r := range "zzz" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r})
		m = u.(FSModel)
	}
	if len(m.modelList) != 0 {
		t.Fatalf("filter should match nothing, got %d models", len(m.modelList))
	}
	out := ansi.Strip(m.View().Content)
	if !strings.Contains(out, "⌕") || !strings.Contains(out, "zzz") {
		t.Errorf("search box should stay in place:\n%s", out)
	}
	if !strings.Contains(out, "No models match") {
		t.Errorf("no-results message should show:\n%s", out)
	}
}

func TestFSModelPickerHoverAndClick(t *testing.T) {
	openai := "OpenAI"
	agent := &stubAgent{mode: "accept-edits"}
	m := fsPickerWithModels(t, agent, []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5", Provider: &openai},
		{ID: "org:OpenAI/gpt-5-codex", Provider: &openai},
	})
	// Rows drawn: [OpenAI header][gpt-5][gpt-5-codex]. Offset 2 is gpt-5-codex.
	_, _, moreAbove := m.modelPicker.layout(m.fsPickerRows())
	y := pickerRowY(m, moreAbove, 2)

	mv, _ := m.Update(tea.MouseMotionMsg{Y: y})
	m = mv.(FSModel)
	if m.modelPicker.cursor != 1 {
		t.Errorf("hover set cursor = %d, want 1 (gpt-5-codex)", m.modelPicker.cursor)
	}
	// click returns a cmd only incidentally; the observable effect is SetModel
	_, _ = m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	if agent.setModel != "org:OpenAI/gpt-5-codex" {
		t.Errorf("click set model = %q, want gpt-5-codex", agent.setModel)
	}
}

func TestFSAllocationPickerHoverAndClick(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent})
	m = sizedFS(t, m, 80, 24)
	u, _ := m.Update(allocationsLoadedMsg{Allocations: []parallelworks.Allocation{
		{Name: "alloc-a"}, {Name: "alloc-b"},
	}})
	m = u.(FSModel)
	if m.state != stateAllocationSelect {
		t.Fatalf("state = %v, want allocation select", m.state)
	}
	y := pickerRowY(m, 0, 1) // second allocation (flat list, no header)
	mv, _ := m.Update(tea.MouseMotionMsg{Y: y})
	m = mv.(FSModel)
	if m.allocationPicker.cursor != 1 {
		t.Errorf("hover set cursor = %d, want 1", m.allocationPicker.cursor)
	}
	_, _ = m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	if agent.setAllocation != "alloc-b" {
		t.Errorf("click set allocation = %q, want alloc-b", agent.setAllocation)
	}
}

func TestFSAllocationPickerFilter(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	u, _ := m.Update(allocationsLoadedMsg{Allocations: []parallelworks.Allocation{
		{Name: "prod-east"}, {Name: "prod-west"}, {Name: "staging"},
	}})
	m = u.(FSModel)
	for _, r := range "stag" {
		k, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = k.(FSModel)
	}
	if len(m.allocationList) != 1 || m.allocationList[0].Name != "staging" {
		t.Fatalf("filter narrowed to %d, want just staging", len(m.allocationList))
	}
}

func TestFSSessionPickerHoverAndClick(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent})
	m = sizedFS(t, m, 80, 24)
	m.state = stateSessionSelect
	m.sessionPicker = newSessionPicker([]SessionInfo{
		{Id: "sess-a", Preview: "one"}, {Id: "sess-b", Preview: "two"},
	}, "")
	m.agentEvents = nil
	m.relayout()
	y := m.sessionPickerFirstRowY() + 1 // second session (compact = one line each)
	mv, _ := m.Update(tea.MouseMotionMsg{Y: y})
	m = mv.(FSModel)
	if m.sessionPicker.cursor != 1 {
		t.Errorf("hover set cursor = %d, want 1", m.sessionPicker.cursor)
	}
	_, _ = m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	if agent.resumedSession != "sess-b" {
		t.Errorf("click resumed session = %q, want sess-b", agent.resumedSession)
	}
}

// A session preview built from a multi-line message must still render as one
// screen row, or every row below it shifts and hover/click land on the wrong
// item. This measures the second session's real rendered row rather than
// deriving it from the first-row offset, so a wrapped first row is caught.
func TestFSSessionPickerMultilineTitleRowMapping(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateSessionSelect
	m.sessionPicker = newSessionPicker([]SessionInfo{
		{Id: "sess-a", Preview: "spawning here means opening a fresh session\nArgument: ``"},
		{Id: "sess-b", Preview: "TARGET"},
	}, "")
	m.agentEvents = nil
	m.relayout()

	row := -1
	for i, ln := range strings.Split(m.vp.View()+"\n"+m.footerCache, "\n") {
		if strings.Contains(ansi.Strip(ln), "TARGET") {
			row = i
			break
		}
	}
	if row < 0 {
		t.Fatal("TARGET row not rendered")
	}
	mv, _ := m.Update(tea.MouseMotionMsg{Y: row})
	if got := mv.(FSModel).sessionPicker.cursor; got != 1 {
		t.Errorf("hover at rendered row %d set cursor = %d, want 1 (a wrapped first row shifts it)", row, got)
	}
}

func TestFSSessionPickerFilter(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateSessionSelect
	m.sessionPicker = newSessionPicker([]SessionInfo{
		{Id: "a", Preview: "fix login"},
		{Id: "b", Preview: "add tests"},
	}, "")
	for _, r := range "login" {
		k, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = k.(FSModel)
	}
	if got := m.sessionPicker.filtered; len(got) != 1 || got[0].Id != "a" {
		t.Fatalf("filter narrowed to %d, want just session a", len(got))
	}
}

func TestFSSettingsPickerClick(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent})
	m = sizedFS(t, m, 80, 24)
	m.enterSettings()
	m.relayout()
	// Rows: [Permission mode][Co-authored-by trailer][Auto-scroll]...
	// Clicking the "Co-authored-by trailer" row (offset 1) toggles attribution.
	before := agent.attribution
	y := m.settingsFirstRowY() + 1
	_, _ = m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	if agent.attribution == before {
		t.Errorf("clicking the attribution row did not toggle it (still %v)", agent.attribution)
	}
}

func TestFSConfirmPickerClick(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.agentEvents = make(chan any, 1)
	result := make(chan ConfirmResult, 1)
	u, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Result: result})
	m = u.(FSModel)
	if m.state != stateConfirm {
		t.Fatalf("state = %v, want confirm", m.state)
	}
	// Option index 2 = "No, deny this command".
	y := m.confirmFirstRowY() + 2
	hv, _ := m.Update(tea.MouseMotionMsg{Y: y})
	m = hv.(FSModel)
	if m.confirmPicker.cursor != 2 {
		t.Errorf("hover set confirm cursor = %d, want 2", m.confirmPicker.cursor)
	}
	_, _ = m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	select {
	case r := <-result:
		if r.Allowed {
			t.Errorf("clicking deny returned Allowed=true")
		}
	default:
		t.Error("clicking a confirm option produced no result")
	}
}

func TestFSAskPickerClick(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.agentEvents = make(chan any, 1)
	resp := make(chan AskAnswer, 1)
	u, _ := m.Update(AskUserRequestMsg{
		Question: "Which auth method?",
		Options:  []AskOption{{Label: "OAuth", Description: "delegate"}, {Label: "JWT"}},
		Response: resp,
	})
	m = u.(FSModel)
	if m.state != stateAskUser || m.askOther {
		t.Fatalf("state = %v askOther = %v, want ask list", m.state, m.askOther)
	}
	m.relayout()
	// Rows: option 0 (OAuth) + its description line, then option 1 (JWT).
	// The description line maps back to option 0.
	descY := m.askFirstRowY() + 1
	hv, _ := m.Update(tea.MouseMotionMsg{Y: descY})
	m = hv.(FSModel)
	if m.askPicker.cursor != 0 {
		t.Errorf("hover on the description line set cursor = %d, want 0", m.askPicker.cursor)
	}
	jwtY := m.askFirstRowY() + 2 // OAuth, its desc, then JWT
	_, _ = m.Update(tea.MouseClickMsg{Y: jwtY, Button: tea.MouseLeft})
	select {
	case a := <-resp:
		if a.Text != "JWT" {
			t.Errorf("clicking JWT returned %q, want JWT", a.Text)
		}
	default:
		t.Error("clicking an ask option produced no answer")
	}
}

// A long option whose label and description wrap past a single line pushes every
// following row down. Hover/click must map from the real rendered rows, so this
// measures them rather than deriving from a fixed per-option line count.
func TestFSAskPickerWrappedRowMapping(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 40, 24)
	m.agentEvents = make(chan any, 1)
	resp := make(chan AskAnswer, 1)
	u, _ := m.Update(AskUserRequestMsg{
		Question: "Which authentication strategy should we adopt for this deployment?",
		Options: []AskOption{
			{Label: "Delegate every request to the upstream identity provider over OAuth", Description: "Slower but avoids storing any long-lived credentials on our side"},
			{Label: "ZEBRA"},
		},
		Response: resp,
	})
	m = u.(FSModel)
	if m.state != stateAskUser || m.askOther {
		t.Fatalf("state = %v askOther = %v, want ask list", m.state, m.askOther)
	}
	m.relayout()

	rowOf := func(needle string) int {
		for i, ln := range strings.Split(m.vp.View()+"\n"+m.footerCache, "\n") {
			if strings.Contains(ansi.Strip(ln), needle) {
				return i
			}
		}
		return -1
	}

	// A wrapped continuation line of the first option still belongs to option 0.
	if idx, ok := m.askRowAtY(m.askFirstRowY() + 1); !ok || idx != 0 {
		t.Errorf("wrapped line of first option mapped to (%d,%v), want (0,true)", idx, ok)
	}

	zebraRow := rowOf("ZEBRA")
	if zebraRow < 0 {
		t.Fatal("second option not rendered")
	}
	if zebraRow <= m.askFirstRowY()+1 {
		t.Fatalf("test setup: second option at row %d is not below the wrapped first option (firstRowY %d)", zebraRow, m.askFirstRowY())
	}
	hv, _ := m.Update(tea.MouseMotionMsg{Y: zebraRow})
	m = hv.(FSModel)
	if m.askPicker.cursor != 1 {
		t.Errorf("hover on wrapped second option at row %d set cursor = %d, want 1", zebraRow, m.askPicker.cursor)
	}
	_, _ = m.Update(tea.MouseClickMsg{Y: zebraRow, Button: tea.MouseLeft})
	select {
	case a := <-resp:
		if a.Text != "ZEBRA" {
			t.Errorf("clicking the second option returned %q, want ZEBRA", a.Text)
		}
	default:
		t.Error("clicking the wrapped ask option produced no answer")
	}
}

// TestFSModelPickerPinnedHeaderClick scrolls the window mid-group so the
// provider header is pinned to the top, then verifies a click still maps to the
// right model: the pinned header occupies the first drawn row, and both the
// render and the click hit-test run against the same drawn slice.
func TestFSModelPickerPinnedHeaderClick(t *testing.T) {
	openai := "OpenAI"
	agent := &stubAgent{mode: "accept-edits"}
	models := make([]parallelworks.ModelEntry, 30)
	for i := range models {
		id := fmt.Sprintf("org:OpenAI/gpt-%d", i)
		models[i] = parallelworks.ModelEntry{ID: id, Provider: &openai}
	}
	m := fsPickerWithModels(t, agent, models)

	// Scroll five rows down (wheel over the footer list) so the window opens on
	// rows[5] (a model, mid-group).
	listY := m.vp.Height() + 3
	for range 5 {
		u, _ := m.Update(tea.MouseWheelMsg{Y: listY, Button: tea.MouseWheelDown})
		m = u.(FSModel)
	}
	start, _, moreAbove := m.modelPicker.layout(m.fsPickerRows())
	if start != 5 {
		t.Fatalf("scroll start = %d, want 5", start)
	}
	if m.modelPicker.rows[start].header != "" {
		t.Fatalf("window should start mid-group (a model), got header %q", m.modelPicker.rows[start].header)
	}

	// Drawn rows: [pinned OpenAI header][rows[5]=gpt-4][rows[6]=gpt-5]...
	// Offset 2 from the first drawn row is gpt-5.
	y := pickerRowY(m, moreAbove, 2)
	_, _ = m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	if agent.setModel != "org:OpenAI/gpt-5" {
		t.Errorf("click set model = %q, want org:OpenAI/gpt-5", agent.setModel)
	}
}

func TestRowAtClick(t *testing.T) {
	visible := []pickerRow{
		{header: "OpenAI"},
		{itemIdx: 3},
		{itemIdx: 4},
		{header: "Anthropic"},
		{itemIdx: 7},
	}
	const firstRowY = 5

	// Header row → not selectable.
	if _, ok := rowAtClick(firstRowY, firstRowY, visible); ok {
		t.Error("click on a header row should not select")
	}
	// First model row.
	if idx, ok := rowAtClick(firstRowY+1, firstRowY, visible); !ok || idx != 3 {
		t.Errorf("rowAtClick(model row) = (%d,%v), want (3,true)", idx, ok)
	}
	// Model row after a second header.
	if idx, ok := rowAtClick(firstRowY+4, firstRowY, visible); !ok || idx != 7 {
		t.Errorf("rowAtClick(second group model) = (%d,%v), want (7,true)", idx, ok)
	}
	// Above the window (e.g. the "↑ more" hint line).
	if _, ok := rowAtClick(firstRowY-1, firstRowY, visible); ok {
		t.Error("click above the window should not select")
	}
	// Below the window.
	if _, ok := rowAtClick(firstRowY+len(visible), firstRowY, visible); ok {
		t.Error("click below the window should not select")
	}
}

func TestFSModelPickerStickyScroll(t *testing.T) {
	openai := "OpenAI"
	models := make([]parallelworks.ModelEntry, 40)
	for i := range models {
		id := "org:OpenAI/m" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		models[i] = parallelworks.ModelEntry{ID: id, Provider: &openai}
	}
	m := fsPickerWithModels(t, &stubAgent{mode: "accept-edits"}, models)
	if m.modelPicker.scroll != 0 {
		t.Fatalf("initial scroll = %d, want 0", m.modelPicker.scroll)
	}
	// Walking down never scrolls by more than one row per step and always keeps
	// the cursor within the visible window.
	prev := m.modelPicker.scroll
	for range len(models) - 1 {
		u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		m = u.(FSModel)
		if m.modelPicker.scroll-prev > 1 {
			t.Fatalf("scroll jumped from %d to %d (not sticky)", prev, m.modelPicker.scroll)
		}
		prev = m.modelPicker.scroll
		start, end, _ := m.modelPicker.layout(m.fsPickerRows())
		row := cursorDisplayRow(m.modelPicker.rows, m.modelPicker.cursor)
		if row < start || row >= end {
			t.Fatalf("cursor row %d outside window [%d,%d)", row, start, end)
		}
	}
}

// While the picker is open the wheel routes by cursor position: over the footer
// list it moves the selection; over the transcript it scrolls the chat.
func TestFSModelPickerWheelRoutesByRegion(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)
	for i := range 40 {
		m.addNotice(fmt.Sprintf("line %d", i), dimStyle)
	}
	openai := "OpenAI"
	models := make([]parallelworks.ModelEntry, 30)
	for i := range models {
		models[i] = parallelworks.ModelEntry{ID: fmt.Sprintf("org:OpenAI/m%d", i), Provider: &openai}
	}
	u, _ := m.Update(modelsLoadedMsg{Models: models})
	m = u.(FSModel)
	m.follow = true
	m.rebuild()
	m.relayout()
	bottom := m.vp.YOffset()
	if bottom == 0 {
		t.Fatal("need a scrolled transcript; YOffset is 0")
	}

	// Wheel over the footer list scrolls the list window, leaving the transcript put.
	list, _ := m.Update(tea.MouseWheelMsg{Y: m.vp.Height() + 3, Button: tea.MouseWheelDown})
	m = list.(FSModel)
	if m.modelPicker.scroll == 0 {
		t.Error("wheel over list did not scroll the list window")
	}
	if m.vp.YOffset() != bottom {
		t.Errorf("wheel over list scrolled the transcript (%d → %d)", bottom, m.vp.YOffset())
	}

	// Wheel over the transcript scrolls the chat, leaving the list window put.
	scroll := m.modelPicker.scroll
	chat, _ := m.Update(tea.MouseWheelMsg{Y: 0, Button: tea.MouseWheelUp})
	m = chat.(FSModel)
	if m.vp.YOffset() >= bottom {
		t.Errorf("wheel over transcript did not scroll up (%d → %d)", bottom, m.vp.YOffset())
	}
	if m.modelPicker.scroll != scroll {
		t.Errorf("wheel over transcript moved the list window to %d, want %d", m.modelPicker.scroll, scroll)
	}
}

// A wheel-only scroll (no hover motion) must never leave the selection
// off-screen: Enter confirms the cursor, so the cursor has to stay visible.
func TestFSModelPickerWheelKeepsSelectionVisible(t *testing.T) {
	openai := "OpenAI"
	models := make([]parallelworks.ModelEntry, 40)
	for i := range models {
		id := "org:OpenAI/m" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		models[i] = parallelworks.ModelEntry{ID: id, Provider: &openai}
	}
	agent := &stubAgent{mode: "accept-edits"}
	m := fsPickerWithModels(t, agent, models)
	listY := m.vp.Height() + 3
	for range 25 {
		u, _ := m.Update(tea.MouseWheelMsg{Y: listY, Button: tea.MouseWheelDown})
		m = u.(FSModel)
		start, end, _ := m.modelPicker.layout(m.fsPickerRows())
		row := cursorDisplayRow(m.modelPicker.rows, m.modelPicker.cursor)
		if row < start || row >= end {
			t.Fatalf("cursor row %d outside window [%d,%d) after wheel scroll", row, start, end)
		}
	}
	if m.modelPicker.scroll == 0 {
		t.Fatal("wheel scroll did not move the window")
	}
	want := m.modelList[m.modelPicker.cursor].ID
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if agent.setModel != want {
		t.Errorf("enter selected %q, want the visible cursor row %q", agent.setModel, want)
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

// squashSpace strips all whitespace so wrapped text can be matched against its
// unwrapped source — wrapping inserts whitespace but never drops characters.
func squashSpace(s string) string {
	return strings.Join(strings.Fields(s), "")
}

func TestWrapPanelText(t *testing.T) {
	if got := wrapPanelText("hello world", 40, 0); got != "hello world" {
		t.Errorf("short text changed: %q", got)
	}

	long := "the quick brown fox jumps over the lazy dog and keeps on running"
	wrapped := wrapPanelText(long, 20, 0)
	for ln := range strings.SplitSeq(wrapped, "\n") {
		if w := ansi.StringWidth(ln); w > 20 {
			t.Errorf("line %q width %d exceeds 20", ln, w)
		}
	}
	if got := strings.Join(strings.Fields(wrapped), " "); got != long {
		t.Errorf("words lost or reordered: %q", got)
	}

	indented := wrapPanelText(long, 20, 4)
	lines := strings.Split(indented, "\n")
	if len(lines) < 2 {
		t.Fatalf("expected multiple lines, got %q", indented)
	}
	for _, ln := range lines[1:] {
		if !strings.HasPrefix(ln, "    ") {
			t.Errorf("continuation line lacks hanging indent: %q", ln)
		}
		if w := ansi.StringWidth(ln); w > 20 {
			t.Errorf("indented line %q width %d exceeds 20", ln, w)
		}
	}

	word := "supercalifragilisticexpialidocious"
	hw := wrapPanelText(word, 10, 0)
	if !strings.Contains(hw, "\n") {
		t.Errorf("over-long word not broken: %q", hw)
	}
	for ln := range strings.SplitSeq(hw, "\n") {
		if w := ansi.StringWidth(ln); w > 10 {
			t.Errorf("hard-wrapped line %q width %d exceeds 10", ln, w)
		}
	}
	if got := strings.ReplaceAll(hw, "\n", ""); got != word {
		t.Errorf("hard-wrap dropped characters: %q", got)
	}
}

func TestUserItemWraps(t *testing.T) {
	long := "please refactor the config loader so it validates every field up front and returns a single aggregated error"
	lines := (&userItem{text: long}).render(40)
	if lines[0] != userPrefixStyle.Render("you") {
		t.Fatalf("first line = %q, want the \"you\" prefix", lines[0])
	}
	body := lines[1:]
	if len(body) < 2 {
		t.Fatalf("long message did not wrap: %q", body)
	}
	for _, ln := range body {
		if w := ansi.StringWidth(ln); w > 40 {
			t.Errorf("wrapped line %q width %d exceeds 40", ln, w)
		}
	}
	if got := strings.Join(strings.Fields(strings.Join(body, " ")), " "); got != long {
		t.Errorf("words lost or reordered: %q", got)
	}
}

func TestFSAskModalWrapsLongText(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 40, 24)
	m.state = stateAskUser
	m.askHeader = "Choosing an authentication and authorization approach"
	m.askQuestion = "Which authentication and authorization strategy should we adopt for this multi-tenant deployment?"
	m.askOptions = []AskOption{{
		Label:       "Delegate every request to the upstream identity provider over OAuth",
		Description: "Slower but avoids storing any long-lived credentials on our side",
	}}
	m.askPicker.cursor = 0
	m.textarea.Blur()
	m.relayout()

	lines := strings.Split(m.View().Content, "\n")
	for i, ln := range lines {
		if w := ansi.StringWidth(ln); w > 40 {
			t.Errorf("ask line %d width %d exceeds 40: %q", i, w, ansi.Strip(ln))
		}
	}
	squashed := squashSpace(ansi.Strip(strings.Join(lines, "\n")))
	for _, want := range []string{m.askHeader, m.askQuestion, m.askOptions[0].Label, m.askOptions[0].Description} {
		if !strings.Contains(squashed, squashSpace(want)) {
			t.Errorf("wrapped ask output dropped %q; got:\n%s", want, squashed)
		}
	}
}

func TestFSConfirmWrapsLongCommand(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 40, 24)
	m.state = stateConfirm
	m.confirmReason = "This rewrites the entire repository history so it needs explicit approval before it runs"
	m.confirmCommand = "git filter-branch --force --index-filter cat --prune-empty --tag-name-filter cat -- --all"
	m.relayout()

	lines := strings.Split(m.View().Content, "\n")
	for i, ln := range lines {
		if w := ansi.StringWidth(ln); w > 40 {
			t.Errorf("confirm line %d width %d exceeds 40: %q", i, w, ansi.Strip(ln))
		}
	}
	squashed := squashSpace(ansi.Strip(strings.Join(lines, "\n")))
	for _, want := range []string{m.confirmReason, m.confirmCommand} {
		if !strings.Contains(squashed, squashSpace(want)) {
			t.Errorf("wrapped confirm output dropped %q; got:\n%s", want, squashed)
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

func TestFSInputDragSelectCopy(t *testing.T) {
	var captured string
	orig := setClipboard
	setClipboard = func(s string) tea.Cmd { captured = s; return orig(s) }
	defer func() { setClipboard = orig }()

	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.textarea.SetValue("fix the bug")
	m.relayout() // recompute the input box bounds for the new value

	if m.inputBoxTop < 0 || m.inputBoxLines != 1 {
		t.Fatalf("input box bounds not tracked: top=%d lines=%d", m.inputBoxTop, m.inputBoxLines)
	}
	y := m.inputBoxTop + 1 // first textarea row, below the top rule

	// Drag over "fix" — content starts past the 2-col "> " prompt prefix.
	click, _ := m.Update(tea.MouseClickMsg{X: inputPromptWidth, Y: y, Button: tea.MouseLeft})
	m = click.(FSModel)
	if !m.selInput {
		t.Fatal("click in input box did not start an input selection")
	}
	motion, _ := m.Update(tea.MouseMotionMsg{X: inputPromptWidth + 3, Y: y, Button: tea.MouseLeft})
	m = motion.(FSModel)
	if !strings.Contains(m.View().Content, reverseOn) {
		t.Error("input drag selection not highlighted")
	}
	rel, cmd := m.Update(tea.MouseReleaseMsg{X: inputPromptWidth + 3, Y: y, Button: tea.MouseLeft})
	m = rel.(FSModel)
	if cmd == nil {
		t.Fatal("release produced no copy command")
	}
	if captured != "fix" {
		t.Errorf("copied %q, want %q", captured, "fix")
	}
	if m.copyNote != "copied 3 chars" {
		t.Errorf("copyNote = %q, want %q", m.copyNote, "copied 3 chars")
	}
}

func TestFSInputClickNoDragDoesNotCopy(t *testing.T) {
	var copied bool
	orig := setClipboard
	setClipboard = func(s string) tea.Cmd { copied = true; return orig(s) }
	defer func() { setClipboard = orig }()

	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.textarea.SetValue("fix the bug")
	m.relayout()
	y := m.inputBoxTop + 1

	click, _ := m.Update(tea.MouseClickMsg{X: inputPromptWidth, Y: y, Button: tea.MouseLeft})
	m = click.(FSModel)
	rel, cmd := m.Update(tea.MouseReleaseMsg{X: inputPromptWidth, Y: y, Button: tea.MouseLeft})
	m = rel.(FSModel)
	if cmd != nil || copied {
		t.Error("a click without a drag in the input box should not copy")
	}
	if m.selShown {
		t.Error("no selection should be shown after a bare click")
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

	// Auto-scroll (full-screen only) defaults on; filter to it, toggle it off, and
	// confirm both the persisted setting and live follow flip.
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
		m.confirmPicker.cursor = 1
		m.askPicker.cursor = 1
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
		if up.confirmPicker.cursor != 1 || up.askPicker.cursor != 1 {
			t.Errorf("state %d: pgup moved an option cursor (confirm=%d ask=%d)", st, up.confirmPicker.cursor, up.askPicker.cursor)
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
	m.confirmPicker.cursor = 2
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
	if m.confirmPicker.cursor != 2 {
		t.Errorf("wheel-up moved the option cursor to %d", m.confirmPicker.cursor)
	}

	click, _ := m.Update(tea.MouseClickMsg{X: 2, Y: 0, Button: tea.MouseLeft})
	m = click.(FSModel)
	if m.selecting {
		t.Error("clicking during a prompt started a transcript selection")
	}
}

// TestFSModelPickerPageKeysPageCursor verifies pgup/pgdn page the model
// picker cursor by a screenful without scrolling the transcript behind it,
// while the arrows still move the selection one row at a time.
func TestFSModelPickerPageKeysPageCursor(t *testing.T) {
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
	m.filterModels()
	m.modelPicker.cursor = 10
	m.follow = true
	m.rebuild()
	m.relayout()
	bottom := m.vp.YOffset()
	if bottom == 0 {
		t.Fatal("need a scrolled transcript; YOffset is 0")
	}

	up := fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	if up.modelPicker.cursor >= 10 {
		t.Errorf("pgup did not page the model cursor up: got %d, want < 10", up.modelPicker.cursor)
	}
	if up.vp.YOffset() != bottom {
		t.Errorf("pgup scrolled the transcript (%d → %d), want it left in place", bottom, up.vp.YOffset())
	}
	down := fsKey(t, up, tea.KeyPressMsg{Code: tea.KeyDown})
	if down.modelPicker.cursor != up.modelPicker.cursor+1 {
		t.Errorf("down arrow did not move the model cursor: got %d, want %d", down.modelPicker.cursor, up.modelPicker.cursor+1)
	}
}

// TestFSSessionPickerPageKeysPageCursor verifies pgup/pgdn page the
// resume-session picker cursor without scrolling the transcript behind it.
func TestFSSessionPickerPageKeysPageCursor(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)
	for i := range 40 {
		m.addNotice(fmt.Sprintf("line %d", i), dimStyle)
	}
	m.state = stateSessionSelect
	m.sessionPicker = newSessionPicker([]SessionInfo{{Id: "a", Preview: "one"}, {Id: "b", Preview: "two"}}, "")
	m.sessionPicker.cursor = 1
	m.follow = true
	m.rebuild()
	m.relayout()
	bottom := m.vp.YOffset()
	if bottom == 0 {
		t.Fatal("need a scrolled transcript; YOffset is 0")
	}

	up := fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	if up.sessionPicker.cursor != 0 {
		t.Errorf("pgup did not page the session cursor to the top: got %d, want 0", up.sessionPicker.cursor)
	}
	if up.vp.YOffset() != bottom {
		t.Errorf("pgup scrolled the transcript (%d → %d), want it left in place", bottom, up.vp.YOffset())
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

func TestReauthSuccessAdoptsAgentClientNoPicker(t *testing.T) {
	postAuth := parallelworks.NewClient("http://post-auth")
	stub := &stubAgent{mode: "accept-edits", emptyModel: true, client: postAuth}
	m := NewFullscreenModel(Config{
		Client: parallelworks.NewClient("http://startup"),
		Agent:  stub,
	})
	m = sizedFS(t, m, 80, 24)

	updated, cmd := m.Update(authResultMsg{result: "Re-authenticated as user."})
	m = updated.(FSModel)

	if m.client != postAuth {
		t.Errorf("client not swapped to agent's current client after re-auth")
	}
	if cmd != nil {
		t.Errorf("re-auth with no model must not open the picker or refetch models")
	}
	if m.state != stateReady {
		t.Errorf("re-auth with no model should leave the prompt ready, got state %d", m.state)
	}
}

func TestReauthSuccessWithModelDoesNotRefetch(t *testing.T) {
	postAuth := parallelworks.NewClient("http://post-auth")
	stub := &stubAgent{mode: "accept-edits", client: postAuth}
	m := NewFullscreenModel(Config{
		Client: parallelworks.NewClient("http://startup"),
		Agent:  stub,
	})
	m = sizedFS(t, m, 80, 24)

	updated, cmd := m.Update(authResultMsg{result: "Re-authenticated as user."})
	m = updated.(FSModel)

	if m.client != postAuth {
		t.Errorf("client not swapped to agent's current client after re-auth")
	}
	if cmd != nil {
		t.Errorf("did not expect a refetch command when a model is already selected")
	}
}

func TestReauthCancelledDoesNotSwapClient(t *testing.T) {
	startup := parallelworks.NewClient("http://startup")
	stub := &stubAgent{mode: "accept-edits", client: parallelworks.NewClient("http://post-auth")}
	m := NewFullscreenModel(Config{Client: startup, Agent: stub})
	m = sizedFS(t, m, 80, 24)

	updated, _ := m.Update(authResultMsg{result: "Re-authentication cancelled."})
	m = updated.(FSModel)

	if m.client != startup {
		t.Errorf("cancelled re-auth must not swap the client")
	}
}

// Once models have been fetched, opening the picker again reuses the cached list
// instead of re-entering the loading state.
func TestFSModelPickerReusesCache(t *testing.T) {
	openai := "OpenAI"
	models := []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5", Provider: &openai},
	}
	m := fsPickerWithModels(t, &stubAgent{mode: "accept-edits"}, models)
	if m.modelsCache == nil {
		t.Fatal("modelsCache not populated after fetch")
	}
	// Reopen without forcing: should skip loading and land directly in the picker.
	u, _ := m.openModelPicker(false)
	m = u.(FSModel)
	if m.state != stateModelSelect {
		t.Fatalf("expected model select from cache, got state %d", m.state)
	}
	if len(m.modelList) != 1 || m.modelList[0].ID != "org:OpenAI/gpt-5" {
		t.Fatalf("cached list not restored, got %v", m.modelList)
	}
}

// Forcing a refresh bypasses the cache and re-enters the loading state.
func TestFSModelPickerForcedRefreshSkipsCache(t *testing.T) {
	m := fsPickerWithModels(t, &stubAgent{mode: "accept-edits"}, []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5"},
	})
	if m.modelsCache == nil {
		t.Fatal("modelsCache not populated")
	}
	u, _ := m.openModelPicker(true)
	m = u.(FSModel)
	if m.state != stateLoadingModels {
		t.Fatalf("forced refresh should refetch, got state %d", m.state)
	}
}

// Ctrl+R inside the model picker forces a refetch by clearing the cache.
func TestFSModelPickerCtrlRForcesRefetch(t *testing.T) {
	m := fsPickerWithModels(t, &stubAgent{mode: "accept-edits"}, []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5"},
	})
	u, _ := m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = u.(FSModel)
	if m.state != stateLoadingModels {
		t.Fatalf("ctrl+r should refetch, got state %d", m.state)
	}
}

// A successful re-authentication clears the cache so the next picker open
// refetches (the new user/org may have access to different providers/models).
func TestReauthClearsModelCache(t *testing.T) {
	postAuth := parallelworks.NewClient("http://post-auth")
	stub := &stubAgent{mode: "accept-edits", client: postAuth}
	m := fsPickerWithModels(t, stub, []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5"},
	})
	if m.modelsCache == nil {
		t.Fatal("modelsCache not populated after fetch")
	}
	// Close the picker; cache survives.
	esc, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = esc.(FSModel)

	updated, _ := m.Update(authResultMsg{result: "Re-authenticated as user."})
	m = updated.(FSModel)
	if m.modelsCache != nil {
		t.Fatal("modelsCache should be cleared after re-authentication")
	}
}
