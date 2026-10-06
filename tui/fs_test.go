package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	for _, st := range []agentState{
		stateReady, stateStreaming, stateToolExec, stateShellExec, stateAskUser,
		stateConfirm, stateLoadingSkills, stateSettings,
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})

	if got := m.View().WindowTitle; got != "pw code" {
		t.Fatalf("window title = %q, want pw code", got)
	}
}

// The label is what tells two pw code tabs apart.
func TestFSViewWindowTitleNamesTheSession(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionLabel: "Session lease takeover"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})

	if got := m.View().WindowTitle; got != "Session lease takeover" {
		t.Fatalf("window title = %q, want the session label", got)
	}
}

// The title goes into an OSC string the ansi helper does not escape, so a BEL
// or ESC in the label would end the sequence and spill into the terminal.
func TestFSViewWindowTitleStripsControlCharacters(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionLabel: "Lease\x07\x1b[31m takeover"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})

	if got := m.View().WindowTitle; got != "Lease[31m takeover" {
		t.Fatalf("window title = %q, want the control characters gone", got)
	}
}

func TestFSStatusLineShowsEffectiveToolMode(t *testing.T) {
	m := FSModel{
		width:    100,
		agent:    &stubAgent{toolCallingMode: "emulated"},
		sessions: []*agentSession{{id: rootSessionID, agent: &stubAgent{}}},
	}
	if line := ansi.Strip(m.statusLine()); !strings.Contains(line, "emulated tools") {
		t.Fatalf("status line %q does not show emulated tools", line)
	}

	m.agent = &stubAgent{toolCallingMode: "emulated", noTools: true}
	line := ansi.Strip(m.statusLine())
	if !strings.Contains(line, "no tools") || strings.Contains(line, "emulated tools") {
		t.Fatalf("chat-only status line does not show the effective mode: %q", line)
	}

	m.agent = &stubAgent{toolCallingMode: "none"}
	line = ansi.Strip(m.statusLine())
	if !strings.Contains(line, "tools unavailable") {
		t.Fatalf("a none-mode model must show it cannot use tools before the first turn: %q", line)
	}
}

// An overflowing status line is clipped by View() with no ellipsis, silently
// losing its tail, so the line has to fit the terminal at every width.
func TestFSStatusLineFitsEveryWidth(t *testing.T) {
	for w := 0; w <= 120; w++ {
		agent := &stubAgent{mode: "accept-edits", effort: "high", toolCallingMode: "emulated", remoteControl: true}
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Workspace: "/ws/core"}), w, 24)

		for name, line := range map[string]string{"status line": ansi.Strip(m.statusLine()), "permission row": ansi.Strip(m.permissionLine())} {
			if strings.Contains(line, "\n") {
				t.Fatalf("width %d: the %s must stay one row, got %q", w, name, line)
			}
			if got := lipgloss.Width(line); got > m.lineW() {
				t.Fatalf("width %d: %s is %d wide, over the %d budget: %q", w, name, got, m.lineW(), line)
			}
		}
	}
}

func TestStatusLineEndsWithRemoteControl(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", remoteControl: true}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
	if line := ansi.Strip(m.statusLine()); !strings.HasSuffix(line, "/rc") {
		t.Errorf("status line = %q, want /rc at its right end", line)
	}
	if row := ansi.Strip(m.permissionLine()); strings.Contains(row, "/rc") {
		t.Errorf("permission row = %q, want /rc only on the status line", row)
	}
}

// Narrowing sheds the cycle hint, then the key hint, before the mode, which carries live
// state; the model row cuts its tail and shows it was cut.
func TestFSFooterShedsHintsThenTruncates(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}, Workspace: "/ws/core"})

	m = sizedFS(t, m, 80, 24)
	if row := ansi.Strip(m.permissionLine()); !strings.Contains(row, "(shift+tab to cycle)") || !strings.Contains(row, shortcutHint) {
		t.Fatalf("a row with room to spare must keep both hints: %q", row)
	}

	m = sizedFS(t, m, 40, 24)
	row := ansi.Strip(m.permissionLine())
	if strings.Contains(row, "(shift+tab to cycle)") || !strings.Contains(row, shortcutHint) {
		t.Errorf("the cycle hint must give way before the key hint: %q", row)
	}

	m = sizedFS(t, m, 30, 24)
	row = ansi.Strip(m.permissionLine())
	if strings.Contains(row, shortcutHint) || !strings.Contains(row, "accept edits on") {
		t.Errorf("the key hint must give way before the mode: %q", row)
	}

	m = sizedFS(t, m, 10, 24)
	if line := ansi.Strip(m.statusLine()); !strings.HasSuffix(line, "…") {
		t.Errorf("a model row too wide for the terminal must show it was cut: %q", line)
	}
}

func TestFSMouseModeGatedByModal(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)

	m.state = stateStreaming
	if got := m.View().MouseMode; got != tea.MouseModeAllMotion {
		t.Errorf("streaming MouseMode = %v, want AllMotion", got)
	}

	// Every overlay picker enables click/wheel/hover selection (AllMotion so hover
	// motion is reported without a button held).
	for _, st := range []agentState{stateAskUser, stateSettings} {
		m.state = st
		if got := m.View().MouseMode; got != tea.MouseModeAllMotion {
			t.Errorf("picker state %d MouseMode = %v, want AllMotion", st, got)
		}
	}

	// The permission dialog reports the wheel only: approving is a keystroke,
	// never a hover or click.
	m.state = stateConfirm
	if got := m.View().MouseMode; got != tea.MouseModeCellMotion {
		t.Errorf("confirm MouseMode = %v, want CellMotion", got)
	}

	// With clicks off, hover/drag tracking has nothing to drive: interactive
	// states drop to wheel-only reporting.
	m.mouseClicks = false
	m.state = stateReady
	if got := m.View().MouseMode; got != tea.MouseModeCellMotion {
		t.Errorf("clicks-off ready MouseMode = %v, want CellMotion", got)
	}
	m.mouseClicks = true

	// A loading spinner takes no input, so mouse reporting stays off.
	m = submitFS(t, m, "/model")
	if got := m.View().MouseMode; got != tea.MouseModeNone {
		t.Errorf("loading MouseMode = %v, want None", got)
	}
	u, _ := m.Update(modelsLoadedMsg{Models: []parallelworks.ModelEntry{{ID: "org:OpenAI/gpt-5"}}})
	m = u.(FSModel)
	if got := m.View().MouseMode; got != tea.MouseModeAllMotion {
		t.Errorf("model picker MouseMode = %v, want AllMotion", got)
	}
}

// fsPickerWithModels opens /model on a fetched list.
func fsPickerWithModels(t *testing.T, agent *stubAgent, models []parallelworks.ModelEntry) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)
	m = submitFS(t, m, "/model")
	u, _ := m.Update(modelsLoadedMsg{Models: models})
	m = u.(FSModel)
	if p := requireSurface[*modelPickerSurface](t, m); len(p.rows) == 0 {
		t.Fatal("model rows not built when the list arrived")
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
	p := requireSurface[*modelPickerSurface](t, m)
	for _, r := range "glm" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r})
		m = u.(FSModel)
	}
	if len(p.models) != 1 || p.models[0].ID != "org:Z.ai/glm-5" {
		t.Fatalf("filter %q narrowed to %d models, want just glm-5", p.query(), len(p.models))
	}
	if p.cursor != 0 || p.scroll != 0 {
		t.Errorf("filter should reset to top: cursor=%d scroll=%d", p.cursor, p.scroll)
	}
}

// A filter that matches nothing keeps the picker and its search box in place
// and shows a no-results message rather than collapsing to a blank area.
func TestFSModelPickerNoResultsMessage(t *testing.T) {
	openai := "OpenAI"
	m := fsPickerWithModels(t, &stubAgent{mode: "accept-edits"}, []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5", Provider: &openai},
	})
	p := requireSurface[*modelPickerSurface](t, m)
	for _, r := range "zzz" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r})
		m = u.(FSModel)
	}
	if len(p.models) != 0 {
		t.Fatalf("filter should match nothing, got %d models", len(p.models))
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
	agent := &stubAgent{mode: "accept-edits", mouseClicks: true}
	m := fsPickerWithModels(t, agent, []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5", Provider: &openai},
		{ID: "org:OpenAI/gpt-5-codex", Provider: &openai},
	})
	p := requireSurface[*modelPickerSurface](t, m)
	// Rows drawn: [OpenAI header][gpt-5][gpt-5-codex]. Offset 2 is gpt-5-codex.
	_, _, moreAbove := p.layout(p.rowBudget())
	y := pickerRowY(m, moreAbove, 2)

	mv, _ := m.Update(tea.MouseMotionMsg{Y: y})
	m = mv.(FSModel)
	if p.cursor != 1 {
		t.Errorf("hover set cursor = %d, want 1 (gpt-5-codex)", p.cursor)
	}
	// click returns a cmd only incidentally; the observable effect is SetModel
	_, _ = m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	if agent.setModel != "org:OpenAI/gpt-5-codex" {
		t.Errorf("click set model = %q, want gpt-5-codex", agent.setModel)
	}
}

func TestFSSettingsPickerClick(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", mouseClicks: true}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)
	m.enterSettings()
	m.relayout()
	// Rows: [Permission mode][Co-authored-by trailer][Auto-scroll]...
	// Clicking the "Co-authored-by trailer" row (offset 1) toggles attribution.
	before := agent.attribution
	y := m.pickerFirstRowY() + 1
	_, _ = m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	if agent.attribution == before {
		t.Errorf("clicking the attribution row did not toggle it (still %v)", agent.attribution)
	}
}

func TestFSAskPickerClick(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)
	m.cur().events = make(chan any, 1)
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 40, 24)
	m.cur().events = make(chan any, 1)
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
	agent := &stubAgent{mode: "accept-edits", mouseClicks: true}
	models := make([]parallelworks.ModelEntry, 30)
	for i := range models {
		id := fmt.Sprintf("org:OpenAI/gpt-%d", i)
		models[i] = parallelworks.ModelEntry{ID: id, Provider: &openai}
	}
	m := fsPickerWithModels(t, agent, models)
	p := requireSurface[*modelPickerSurface](t, m)

	// Scroll five rows down (wheel over the footer list) so the window opens on
	// rows[5] (a model, mid-group).
	listY := m.vp.Height() + 3
	for range 5 {
		u, _ := m.Update(tea.MouseWheelMsg{Y: listY, Button: tea.MouseWheelDown})
		m = u.(FSModel)
	}
	start, _, moreAbove := p.layout(p.rowBudget())
	if start != 5 {
		t.Fatalf("scroll start = %d, want 5", start)
	}
	if p.rows[start].header != "" {
		t.Fatalf("window should start mid-group (a model), got header %q", p.rows[start].header)
	}

	// Drawn rows: [pinned OpenAI header][rows[5]=gpt-4][rows[6]=gpt-5]...
	// Offset 2 from the first drawn row is gpt-5.
	y := pickerRowY(m, moreAbove, 2)
	_, _ = m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	if agent.setModel != "org:OpenAI/gpt-5" {
		t.Errorf("click set model = %q, want org:OpenAI/gpt-5", agent.setModel)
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
	p := requireSurface[*modelPickerSurface](t, m)
	if p.scroll != 0 {
		t.Fatalf("initial scroll = %d, want 0", p.scroll)
	}
	// Walking down never scrolls by more than one row per step and always keeps
	// the cursor within the visible window.
	prev := p.scroll
	for range len(models) - 1 {
		u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		m = u.(FSModel)
		if p.scroll-prev > 1 {
			t.Fatalf("scroll jumped from %d to %d (not sticky)", prev, p.scroll)
		}
		prev = p.scroll
		start, end, _ := p.layout(p.rowBudget())
		row := cursorDisplayRow(p.rows, p.cursor)
		if row < start || row >= end {
			t.Fatalf("cursor row %d outside window [%d,%d)", row, start, end)
		}
	}
}

func TestFSModelPickerWheelRoutesByRegion(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)
	for i := range 40 {
		m.addNotice(fmt.Sprintf("line %d", i), dimStyle)
	}
	openai := "OpenAI"
	m.modelCatalog = make([]parallelworks.ModelEntry, 30)
	for i := range m.modelCatalog {
		m.modelCatalog[i] = parallelworks.ModelEntry{ID: fmt.Sprintf("org:OpenAI/m%d", i), Provider: &openai}
	}
	m = submitFS(t, m, "/model")
	p := requireSurface[*modelPickerSurface](t, m)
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
	if p.scroll == 0 {
		t.Error("wheel over list did not scroll the list window")
	}
	if m.vp.YOffset() != bottom {
		t.Errorf("wheel over list scrolled the transcript (%d → %d)", bottom, m.vp.YOffset())
	}

	// Wheel over the transcript scrolls the chat, leaving the list window put.
	scroll := p.scroll
	chat, _ := m.Update(tea.MouseWheelMsg{Y: 0, Button: tea.MouseWheelUp})
	m = chat.(FSModel)
	if m.vp.YOffset() >= bottom {
		t.Errorf("wheel over transcript did not scroll up (%d → %d)", bottom, m.vp.YOffset())
	}
	if p.scroll != scroll {
		t.Errorf("wheel over transcript moved the list window to %d, want %d", p.scroll, scroll)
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
	p := requireSurface[*modelPickerSurface](t, m)
	listY := m.vp.Height() + 3
	for range 25 {
		u, _ := m.Update(tea.MouseWheelMsg{Y: listY, Button: tea.MouseWheelDown})
		m = u.(FSModel)
		start, end, _ := p.layout(p.rowBudget())
		row := cursorDisplayRow(p.rows, p.cursor)
		if row < start || row >= end {
			t.Fatalf("cursor row %d outside window [%d,%d) after wheel scroll", row, start, end)
		}
	}
	if p.scroll == 0 {
		t.Fatal("wheel scroll did not move the window")
	}
	want := p.models[p.cursor].ID
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if agent.setModel != want {
		t.Errorf("enter selected %q, want the visible cursor row %q", agent.setModel, want)
	}
}

// TestFSViewNeverExceedsBounds is the full-screen analog of the inline
// TestViewNeverWraps: no line may exceed the width and the frame may not exceed
// the height.
func TestFSViewNeverExceedsBounds(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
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
	if got := strings.Join(strings.Fields(ansi.Strip(strings.Join(body, " "))), " "); got != "> "+long {
		t.Errorf("words lost or reordered: %q", got)
	}
}

func TestMessageBandHighlightsSlashCommand(t *testing.T) {
	command, args := "/reviewed", "high --fix https://github.com/parallelworks/core/pull/19630"
	text := command + " " + args
	body := strings.Join(messageBandLines(text, 120, ""), "\n")
	if !strings.Contains(body, slashCmdStyle.Render(command)) {
		t.Errorf("slash command name is not highlighted: %q", body)
	}
	if strings.Contains(body, slashCmdStyle.Render(text)) {
		t.Errorf("slash command arguments were highlighted: %q", body)
	}
	if got := strings.Join(strings.Fields(ansi.Strip(body)), " "); got != "> "+text {
		t.Errorf("highlighting altered command text: %q", got)
	}

	mid := "hi " + command + " " + args
	if !strings.Contains(highlightSlashCommands(mid), slashCmdStyle.Render(command)) {
		t.Errorf("command following ordinary text is not highlighted: %q", mid)
	}

	for _, plain := range []string{"cat /usr/local/bin/pw", "either/or", "https://github.com/parallelworks/core"} {
		if got := highlightSlashCommands(plain); got != plain {
			t.Errorf("text that is not a command was highlighted: %q", got)
		}
	}
}

func TestUserItemStickyLine(t *testing.T) {
	if got := ansi.Strip((&userItem{text: "short prompt"}).stickyLine(40)); !strings.HasPrefix(got, "> short prompt") || strings.Contains(got, "…") {
		t.Errorf("a message that fits should not be ellipsized: %q", got)
	}
	long := ansi.Strip((&userItem{text: strings.Repeat("word ", 40)}).stickyLine(40))
	if !strings.HasSuffix(strings.TrimRight(long, " "), "…") {
		t.Errorf("an overflowing message should end with an ellipsis: %q", long)
	}
	if multi := ansi.Strip((&userItem{text: "first line\nsecond line"}).stickyLine(40)); !strings.Contains(multi, "> first line…") {
		t.Errorf("a multi-line message should mark the hidden lines: %q", multi)
	}
}

func TestFSAskModalWrapsLongText(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 40, 24)
	m.state = stateConfirm
	m.confirm.reason = "This rewrites the entire repository history so it needs explicit approval before it runs"
	m.confirm.command = "git filter-branch --force --index-filter cat --prune-empty --tag-name-filter cat -- --all"
	m.relayout()

	lines := strings.Split(m.View().Content, "\n")
	for i, ln := range lines {
		if w := ansi.StringWidth(ln); w > 40 {
			t.Errorf("confirm line %d width %d exceeds 40: %q", i, w, ansi.Strip(ln))
		}
	}
	squashed := squashSpace(ansi.Strip(strings.Join(lines, "\n")))
	for _, want := range []string{m.confirm.reason, m.confirm.command} {
		if !strings.Contains(squashed, squashSpace(want)) {
			t.Errorf("wrapped confirm output dropped %q; got:\n%s", want, squashed)
		}
	}
}

// A command taller than the terminal must give way to the options: a footer
// panel that outgrows the screen corrupts the frame and ghosts on resize.
func TestFSConfirmClampsTallCommand(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateConfirm
	m.confirm.reason = "command is destructive"
	var cmd strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&cmd, "echo \"=== %d ===\"; ls /workspaces/core/packages;\n", i)
	}
	m.confirm.command = cmd.String()
	m.relayout()

	view := ansi.Strip(m.View().Content)
	if got := len(strings.Split(view, "\n")); got > 24 {
		t.Errorf("confirm frame is %d rows tall on a 24-row terminal:\n%s", got, view)
	}
	for _, want := range []string{"Yes, allow this command", "No, deny this command", "=== 1 ==="} {
		if !strings.Contains(view, want) {
			t.Errorf("clamped confirm dropped %q:\n%s", want, view)
		}
	}
}

// The dialog is the last place a command is read before it runs, so escapes in
// it must not be able to move the cursor or repaint the prompt's own rows.
func TestFSConfirmSanitizesCommand(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateConfirm
	m.confirm.command = "echo safe\n\x1b[2J\x1b[Hrm -rf /"
	m.relayout()

	// The panel's own styling is escape codes; only the command's are the bug.
	body := m.confirmView(80, 24)
	for _, injected := range []string{"\x1b[2J", "\x1b[H"} {
		if strings.Contains(body, injected) {
			t.Errorf("confirm dialog passed %q through from the command:\n%q", injected, body)
		}
	}
	if !strings.Contains(ansi.Strip(body), "rm -rf /") {
		t.Errorf("sanitizing should strip the escape, not the command:\n%q", ansi.Strip(body))
	}
}

func TestFSConfirmRowsFollowTheReason(t *testing.T) {
	cases := []struct {
		command string
		reason  string
		second  confirmRow
	}{
		{"rm -rf build", "recursive/force delete", confirmDeny},
		{"ReadFile /tmp/x", "MCP tool", confirmDeny},
		{"ReadFile /tmp/x", serverapi.OutsideFileConfirmReason, confirmAllowDir},
		{"cp x /tmp/x", serverapi.OutsideWriteConfirmReason + `: "/tmp/x" is outside "/ws"`, confirmDeny},
		{"go test ./...", permissions.ShellConfirmReason, confirmAllowRules},
		{"make help", "read-only mode: make is not a known read-only command", confirmAllowRules},
		{"make help", "plan mode: make is not a known read-only command", confirmDeny},
		{"go test ./...", permissions.ShellConfirmReason + " (workdir: /tmp/sub)", confirmDeny},
		{"go test ./...", "shell command with environment overrides (env: FOO)", confirmDeny},
		{"echo $(x)", permissions.ShellConfirmReason, confirmDeny},
	}
	for _, c := range cases {
		want := []confirmRow{confirmAllow, confirmDeny, confirmFeedback}
		if c.second != confirmDeny {
			want = []confirmRow{confirmAllow, c.second, confirmDeny, confirmFeedback}
		}
		// Through Update, so the picker is sized after the reason lands.
		updated, _ := approvalFS(t).Update(ConfirmRequestMsg{Command: c.command, Reason: c.reason, Result: make(chan ConfirmResult, 1)})
		m := updated.(FSModel)
		if rows := m.confirmRows(); !slices.Equal(rows, want) {
			t.Errorf("confirmRows() for %q / %q = %v, want %v", c.command, c.reason, rows, want)
		}
		if m.confirmPicker.count != len(want) {
			t.Errorf("picker for %q / %q holds %d rows, want %d", c.command, c.reason, m.confirmPicker.count, len(want))
		}
	}
}

func TestFSConfirmRuleSeed(t *testing.T) {
	if got, want := confirmRuleSeed("git status && git diff --stat", permissions.ShellConfirmReason), "git status *, git diff *"; got != want {
		t.Errorf("seed = %q, want %q", got, want)
	}
	if got := confirmRuleSeed("git status\x07", permissions.ShellConfirmReason); got != "" {
		t.Errorf("the seed must follow the raw command the agent derives rules from: %q", got)
	}
	if got := confirmRulesTyped(" pnpm * , Bash(git status:*),"); !slices.Equal(got, []string{"Bash(pnpm *)", "Bash(git status:*)"}) {
		t.Errorf("typed rules = %v", got)
	}
}

func ruleRowFS(t *testing.T, command string) (FSModel, chan ConfirmResult) {
	t.Helper()
	res := make(chan ConfirmResult, 1)
	model, _ := approvalFS(t).Update(ConfirmRequestMsg{Command: command, Reason: permissions.ShellConfirmReason, Result: res, Done: make(chan struct{})})
	model, _ = model.(FSModel).Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m := model.(FSModel)
	m.confirm.shownAt = time.Now().Add(-time.Second)
	return m, res
}

func TestFSConfirmRuleFieldEditsAndSaves(t *testing.T) {
	m, res := ruleRowFS(t, "pnpm --version")
	if got := m.confirmRowLabel(confirmAllowRules); got != confirmRuleLead+"pnpm *" {
		t.Fatalf("seeded row = %q", got)
	}
	for _, r := range " -k" {
		model, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = model.(FSModel)
	}
	if got := m.confirm.rules.Value(); got != "pnpm * -k" {
		t.Fatalf("typing on the rule row must edit the field, j/k included: %q", got)
	}
	for range 3 {
		model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
		m = model.(FSModel)
	}
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = model.(FSModel)
	if got := <-res; !slices.Equal(got.AllowRules, []string{"Bash(pnpm *)"}) || !got.Allowed {
		t.Errorf("enter answered %+v", got)
	}
	if m.state == stateConfirm {
		t.Error("the dialog must close once the rules are answered")
	}
}

func TestFSConfirmRuleFieldRefusesRulesThatMissTheCommand(t *testing.T) {
	m, res := ruleRowFS(t, "pnpm --version")
	m.confirm.rules.SetValue("git status *")
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = model.(FSModel)
	if m.state != stateConfirm || len(res) != 0 {
		t.Fatal("a rule that does not cover the command must keep the dialog open")
	}
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "does not cover any part of this command") {
		t.Errorf("the panel must say why the rule was refused:\n%s", view)
	}
	m.confirm.rules.SetValue("")
	model, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := <-res; !got.Allowed || got.AllowRules != nil {
		t.Errorf("an empty field must answer a plain allow, got %+v", got)
	}
	if model.(FSModel).state == stateConfirm {
		t.Error("the dialog must close on a plain allow")
	}
}

func TestFSConfirmRuleFieldTakesPasteAndScrolls(t *testing.T) {
	m, _ := ruleRowFS(t, "pnpm --version")
	model, _ := m.Update(tea.PasteMsg{Content: " run lint --filter=web"})
	m = model.(FSModel)
	if got, want := m.confirm.rules.Value(), "pnpm * run lint --filter=web"; got != want {
		t.Fatalf("a paste on the rule row = %q, want %q", got, want)
	}
	for _, r := range strings.Repeat("x", 60) {
		model, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = model.(FSModel)
	}
	var row string
	for line := range strings.SplitSeq(ansi.Strip(m.View().Content), "\n") {
		if strings.Contains(line, confirmRuleLead) {
			row = line
		}
	}
	if lipgloss.Width(row) > 80 || strings.Contains(row, "pnpm") {
		t.Errorf("the field must scroll the typed tail into view, not keep showing the seed: %q", row)
	}
}

func TestFSConfirmRowsSurviveAResize(t *testing.T) {
	updated, _ := approvalFS(t).Update(ConfirmRequestMsg{Command: "go test ./... && git status --short", Reason: permissions.ShellConfirmReason, Result: make(chan ConfirmResult, 1)})
	m := updated.(FSModel)
	want := m.confirmRows()
	if !slices.Contains(want, confirmAllowRules) {
		t.Fatalf("rows at 80 columns = %v, want the rule row", want)
	}
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 40, Height: 24})
	m = updated.(FSModel)
	if rows := m.confirmRows(); !slices.Equal(rows, want) || m.confirmPicker.count != len(want) {
		t.Errorf("rows after narrowing = %v (picker %d), want %v: the cursor would answer a different row", rows, m.confirmPicker.count, want)
	}
}

func TestFSConfirmSecondRowAnswersItsKind(t *testing.T) {
	cases := []struct {
		name    string
		command string
		reason  string
		want    ConfirmResult
	}{
		{"destructive", "rm -rf build", "recursive/force delete", ConfirmResult{}},
		{
			"outside write",
			"cp build/report.txt /data/shared/report.txt",
			serverapi.OutsideWriteConfirmReason + `: "/data/shared/report.txt" is outside "/ws"`,
			ConfirmResult{},
		},
		{
			"outside file",
			"ReadFile /data/shared/report.txt",
			serverapi.OutsideFileConfirmReason,
			ConfirmResult{Allowed: true, AllowDir: true},
		},
		{"shell command", "go test ./...", permissions.ShellConfirmReason, ConfirmResult{Allowed: true, AllowRules: []string{"Bash(go test *)"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := make(chan ConfirmResult, 1)
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
			model, _ := m.Update(ConfirmRequestMsg{Command: c.command, Reason: c.reason, Result: res, Done: make(chan struct{})})
			model, _ = model.(FSModel).Update(tea.KeyPressMsg{Code: tea.KeyDown})
			m = model.(FSModel)
			m.confirm.shownAt = time.Now().Add(-time.Second)
			m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			select {
			case got := <-res:
				if got.Allowed != c.want.Allowed || got.AllowDir != c.want.AllowDir || !slices.Equal(got.AllowRules, c.want.AllowRules) {
					t.Errorf("the second row answered %+v, want %+v", got, c.want)
				}
			default:
				t.Fatal("the second row left the request unanswered")
			}
		})
	}
}

func TestFSConfirmLabelsFileTools(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateConfirm
	sep := string(filepath.Separator)
	dir := filepath.Join(sep+"data", "proj")
	file := filepath.Join(dir, "f.txt")
	subtree := "Yes, and allow " + dir + " and everything under it for the session"
	cases := []struct{ command, reason, tool, option, shown string }{
		{"ReadFile " + file, serverapi.OutsideFileConfirmReason, "ReadFile", subtree, file},
		{"WriteFile " + file, serverapi.OutsideFileConfirmReason, "WriteFile", subtree, file},
		{"EditFile " + file, serverapi.OutsideFileConfirmReason, "EditFile", subtree, file},
		{"GlobSearch " + dir + sep, serverapi.OutsideFileConfirmReason, "GlobSearch", subtree, dir + sep},
		{"GrepSearch " + file, serverapi.OutsideFileConfirmReason, "GrepSearch", subtree, file},
	}
	for _, c := range cases {
		m.confirm.command, m.confirm.reason = c.command, c.reason
		if got := confirmToolLabel(c.command, c.reason); got != c.tool {
			t.Errorf("confirmToolLabel(%q, %q) = %q, want %q", c.command, c.reason, got, c.tool)
		}
		if got := m.confirmRowLabel(confirmAllowDir); got != c.option {
			t.Errorf("confirmRowLabel(confirmAllowDir) for %q = %q, want %q", c.command, got, c.option)
		}
		body := ansi.Strip(m.confirmView(80, 24))
		if !strings.Contains(body, "Command       "+c.shown+"\n") {
			t.Errorf("confirmView for %q does not show the command as %q:\n%s", c.command, c.shown, body)
		}
	}
}

func TestFSIncrementalMarkdown(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	for _, chunk := range []string{"# Title\n\n", "**bold** ", "text"} {
		next, _ := m.Update(agentStreamChunkMsg{Content: chunk})
		m = next.(FSModel)
	}
	// Before the batch tick, nothing is re-rendered yet.
	ticked, _ := m.Update(fsBatchTickMsg{})
	m = ticked.(FSModel)

	if m.cur().streaming == nil {
		t.Fatal("streaming item missing after chunks")
	}
	plain := ansi.Strip(m.cur().streaming.rendered)
	if !strings.Contains(plain, "Title") || !strings.Contains(plain, "bold") {
		t.Errorf("streaming markdown not rendered: %q", plain)
	}
}

func TestFSFencedCodeGuard(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	// An unterminated code fence must not panic and must keep the code text.
	next, _ := m.Update(agentStreamChunkMsg{Content: "```go\nfmt.Println(1)"})
	m = next.(FSModel)
	ticked, _ := m.Update(fsBatchTickMsg{})
	m = ticked.(FSModel)

	if m.cur().streaming == nil || !strings.Contains(ansi.Strip(m.cur().streaming.rendered), "Println") {
		t.Errorf("fenced-code guard dropped content: %+v", m.cur().streaming)
	}
}

func TestFSCollapseToggle(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	// Bash, not an edit tool: an edit block renders its whole diff either way, so it
	// has nothing for the toggle to change.
	var big strings.Builder
	for range 30 {
		big.WriteString("line\n")
	}
	s, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"ls"}`})
	m = s.(FSModel)
	e, _ := m.Update(agentToolEndMsg{Name: "Bash", Result: big.String()})
	m = e.(FSModel)

	if m.cur().lastTool == nil || !m.cur().lastTool.collapsed {
		t.Fatalf("large tool block should start collapsed: %+v", m.cur().lastTool)
	}
	collapsedLines := len(m.cur().lastTool.render(m.contentWidth()))

	k, _ := m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	m = k.(FSModel)
	if m.cur().lastTool.collapsed {
		t.Error("ctrl+o did not expand the tool block")
	}
	if got := len(m.cur().lastTool.render(m.contentWidth())); got <= collapsedLines {
		t.Errorf("expanded block (%d lines) not larger than collapsed (%d)", got, collapsedLines)
	}
}

func TestRepaintStrayWritesGating(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})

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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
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

func TestFSStickyHeader(t *testing.T) {
	// Mouse clicks default off; the pinned-header jump must still work.
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = append(m.cur().items,
		&userItem{text: "refactor the config loader"},
		&assistantItem{model: "me:test/model", rendered: strings.Repeat("body line\n", 60)},
	)
	m.rebuild()

	m.vp.GotoTop()
	if h, anchor := m.stickyHeader(); h != "" || anchor != -1 {
		t.Errorf("no header should pin at the top, got %q anchor=%d", ansi.Strip(h), anchor)
	}

	m.vp.GotoBottom()
	h, anchor := m.stickyHeader()
	if !strings.Contains(ansi.Strip(h), "refactor the config loader") {
		t.Errorf("expected the user message pinned at the tail, got %q", ansi.Strip(h))
	}
	if first, _, _ := strings.Cut(ansi.Strip(m.View().Content), "\n"); !strings.Contains(first, "refactor the config loader") {
		t.Errorf("pinned message not on the first rendered row, got %q", first)
	}

	// A bare click on the pinned header (top row) scrolls back to its message.
	press, _ := m.Update(tea.MouseClickMsg{X: 1, Y: 0, Button: tea.MouseLeft})
	m = press.(FSModel)
	rel, _ := m.Update(tea.MouseReleaseMsg{X: 1, Y: 0, Button: tea.MouseLeft})
	m = rel.(FSModel)
	if m.vp.YOffset() != anchor {
		t.Errorf("click did not scroll to the message start: offset=%d anchor=%d", m.vp.YOffset(), anchor)
	}
	if m.follow {
		t.Error("scrolling to the pinned message should leave the tail")
	}
	if _, a := m.stickyHeader(); a != -1 {
		t.Errorf("header should clear once its message is in view, anchor=%d", a)
	}
}

func TestFSJumpToBottom(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)
	for range 40 {
		m.cur().items = append(m.cur().items, &noticeItem{text: "filler line", style: lipgloss.NewStyle()})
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	for range 40 {
		m.cur().items = append(m.cur().items, &noticeItem{text: "filler line", style: lipgloss.NewStyle()})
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

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = []transcriptItem{&noticeItem{text: "hello world", style: lipgloss.NewStyle()}}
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

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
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

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = []transcriptItem{&noticeItem{text: "the quick brown fox", style: lipgloss.NewStyle()}}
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", inTok: 2300, outTok: 850}})
	m = sizedFS(t, m, 80, 24)

	// Idle: no activity line.
	if strings.Contains(m.View().Content, "esc to interrupt") {
		t.Error("activity line shown while idle")
	}

	ch := make(chan any)
	m.cur().cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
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

// viewedRunningChild drives a real subagent_start and switches into the child,
// with its task backdated so the elapsed segment is a fixed 12s.
func viewedRunningChild(t *testing.T) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{
		mode:          "accept-edits",
		subagentsByID: map[string]AgentRunner{"task-9": &stubAgent{mode: "accept-edits", inTok: 1200, outTok: 400}},
	}})
	m = sizedFS(t, m, 80, 24)
	m.cur().events = make(chan any, 4)
	m.cur().cancelTurn = func() {}
	m.state = stateStreaming

	next, _ := m.Update(SubagentEventMsg{
		Type: "subagent_start", ID: "task-9", Description: "audit the config loader",
		Session: rootSessionID, Chain: true,
	})
	m = next.(FSModel)
	child := m.sessionByID["task-9"]
	if child == nil || !child.taskRunning {
		t.Fatalf("child session = %+v, want a running task", child)
	}
	child.started = time.Now().Add(-12 * time.Second)
	m.switchSession(len(m.sessions) - 1)
	m.relayout()
	return m
}

// A child's delegated task runs outside the TUI turn loop, so the viewed child
// sits in stateReady and the state-based gate skipped the working line
// entirely. It must render on the child's own clock, tokens, and spinner.
func TestFSActivityLineForViewedSubagentTask(t *testing.T) {
	m := viewedRunningChild(t)

	if m.state != stateReady {
		t.Fatalf("state = %v, want stateReady: a delegated task never enters a streaming state", m.state)
	}
	out := ansi.Strip(m.View().Content)
	for _, want := range []string{"12s", "↑1.2k ↓400 tokens", "esc to interrupt"} {
		if !strings.Contains(out, want) {
			t.Errorf("working line missing %q in the viewed child:\n%s", want, out)
		}
	}
	if !m.escStopsViewedChild() {
		t.Error(`the line offers "esc to interrupt" but esc does not reach the child`)
	}

	// The tick loop must survive on the child's task alone, or the line freezes.
	before := ansi.Strip(m.activityView())
	ticked, cmd := m.Update(m.spinner.Tick())
	m = ticked.(FSModel)
	if cmd == nil {
		t.Fatal("spinner tick loop stopped while the viewed child works")
	}
	if got := ansi.Strip(m.activityView()); got == before {
		t.Errorf("spinner frame did not advance: still %q", got)
	}

	// The gate is the viewed child's own work, not "some agent is busy": the
	// root shows its children as Task blocks, never as its own working line.
	m.switchSession(0)
	if m.viewedChildWorking() {
		t.Error("root view counted a child's task as its own work")
	}
}

// Enter queues into a working child, so the status line offers the stop and the
// recall — naming esc, since ctrl+c arms the exit in this state.
func TestFSStatusLineWhileViewedChildWorks(t *testing.T) {
	m := viewedRunningChild(t)

	if row := ansi.Strip(m.permissionLine()); !strings.Contains(row, "esc: stop · enter: queue a message") {
		t.Errorf("permission row = %q, want the child's stop/queue hint", row)
	}

	m.cur().queued = []string{"also check the defaults"}
	if row := ansi.Strip(m.permissionLine()); !strings.Contains(row, "esc: stop · 1 queued · ↑: edit") {
		t.Errorf("permission row = %q, want the queued recall hint", row)
	}

	// A draft gives esc back to the two-press clear, so the hint must go too.
	m.textarea.SetValue("wait")
	row, stops := ansi.Strip(m.permissionLine()), m.escStopsViewedChild()
	if strings.Contains(row, "esc: stop") || stops {
		t.Errorf("permission row = %q (escStops=%v), want no stop hint while esc arms the clear", row, stops)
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
	out := highlightRanges(line, [][2]int{{0, ansi.StringWidth(ansi.Strip(line))}}, reverseOn, false)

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
	out := highlightRanges(line, [][2]int{{0, 2}}, reverseOn, false)
	if !strings.Contains(out, code) {
		t.Errorf("color outside the highlight was dropped:\n%q", out)
	}
	if got := ansi.Strip(out); got != "hi code" {
		t.Errorf("text altered: %q", got)
	}
}

func TestSlashTokenRanges(t *testing.T) {
	known := func(name string) bool { return name == "model" || name == "clear" }
	cases := []struct {
		plain string
		want  [][2]int
	}{
		{"> /model", [][2]int{{2, 8}}},
		{"> /mod", nil},
		{"> use /clear now", [][2]int{{6, 12}}},
		{"> /model.", [][2]int{{2, 8}}},
		{"> /model /clear", [][2]int{{2, 8}, {9, 15}}},
		{"> 日本 /model", [][2]int{{7, 13}}},
		{"> /usr/local", nil},
		{"> x/model", nil},
	}
	for _, tc := range cases {
		if got := slashTokenRanges(tc.plain, known); !slices.Equal(got, tc.want) {
			t.Errorf("slashTokenRanges(%q) = %v, want %v", tc.plain, got, tc.want)
		}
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m.cur().items = []transcriptItem{&assistantItem{model: "m", raw: strings.Repeat("word ", 50)}}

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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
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

// A collapsed edit block still shows its outcome row and its whole diff: ctrl+o is a
// transcript-wide mode, so the change itself must not be hidden behind it.
func TestFSCollapsedEditKeepsWholeDiff(t *testing.T) {
	tl := &toolItem{
		name:      "WriteFile",
		args:      `{"content":"` + strings.Repeat("x\\n", 30) + `"}`,
		result:    "wrote the file",
		done:      true,
		collapsed: true,
	}
	lines := tl.render(80)
	joined := ansi.Strip(strings.Join(lines, "\n"))

	// The outcome row states what changed, not the tool's own acknowledgement.
	if !strings.Contains(joined, "Wrote 30 lines") {
		t.Errorf("collapsed block dropped the outcome row:\n%s", joined)
	}
	if strings.Contains(joined, "(ctrl+o)") {
		t.Errorf("collapsed edit block hid part of its diff behind ctrl+o:\n%s", joined)
	}
	numbered := regexp.MustCompile(`(?m)^\s*\d+\s+x$`)
	if got := len(numbered.FindAllString(joined, -1)); got != 30 {
		t.Errorf("collapsed block rendered %d of 30 content lines:\n%s", got, joined)
	}
	if tl.collapsible(80) {
		t.Error("an edit block showing its whole diff should not offer a toggle")
	}
}

// The header used to clip every argument to 50 runes with no way to see the
// rest, so a long command was unreadable however the block was expanded.
func TestFSExpandedHeaderShowsWholeCommand(t *testing.T) {
	tl := &toolItem{name: "Bash", args: bashArgs(t, 24), result: "ok", done: true}

	lines := tl.headerLines(80)
	joined := ansi.Strip(strings.Join(lines, "\n"))
	for _, want := range []string{"step 1 ", "step 12 ", "step 24 "} {
		if !strings.Contains(joined, want) {
			t.Errorf("expanded header dropped %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "...") {
		t.Errorf("expanded header still clipped the command:\n%s", joined)
	}
	// Wrapped rows hang under the tool name: text in column 0 could forge a "●"
	// row, and a row past the width it was given is truncated by the renderer.
	for _, ln := range lines[1:] {
		if got := ansi.Strip(ln); !strings.HasPrefix(got, strings.Repeat(" ", toolArgIndent)+"echo") {
			t.Errorf("wrapped row is not hung under the tool name: %q", got)
		}
	}
	for i, ln := range lines {
		if w := lipgloss.Width(ansi.Strip(ln)); w > 80 {
			t.Errorf("header row %d is %d cells wide, past the 80 it was given", i, w)
		}
	}
}

// Collapsed, the header is capped like the body: enough to recognize the call,
// with the rest a keystroke away.
func TestFSCollapsedHeaderCapsCommand(t *testing.T) {
	tl := &toolItem{name: "Bash", args: bashArgs(t, 24), result: "ok", done: true, collapsed: true}

	lines := tl.headerLines(80)
	if len(lines) != fsToolArgLines+1 {
		t.Errorf("collapsed header rendered %d rows, want %d plus the note:\n%s",
			len(lines), fsToolArgLines, ansi.Strip(strings.Join(lines, "\n")))
	}
	note := ansi.Strip(lines[len(lines)-1])
	if !strings.Contains(note, "more lines (ctrl+o)") {
		t.Errorf("capped header did not say how to see the rest: %q", note)
	}
	if strings.HasSuffix(note, "))") {
		t.Errorf("the hint's own paren is closing the argument list twice: %q", note)
	}
	if !tl.headerCapped(80) {
		t.Error("a capped header should report itself capped")
	}
}

// A url arg is wrapped along with everything else, and a wrapped OSC 8 sequence
// is worse than no link at all: the opening half hands the link to every row
// drawn below it, and the cap can drop the closing half entirely.
func TestFSWrappedHeaderKeepsLinksWhole(t *testing.T) {
	longURL := "https://example.com/" + strings.Repeat("segment/", 90) + "end?q=1"
	tl := &toolItem{name: "WebFetch", args: `{"url":"` + longURL + `"}`, collapsed: true}

	lines := tl.headerLines(60)
	if len(lines) != fsToolArgLines+1 {
		t.Fatalf("test setup: the url should overflow the cap, got %d rows", len(lines))
	}
	for i, ln := range lines {
		if strings.Count(ln, "\x1b]8;")%2 != 0 {
			t.Errorf("header row %d leaves an OSC 8 hyperlink open: %q", i, ln)
		}
	}
	for i, ln := range lines[:fsToolArgLines] {
		spans := extractLinkSpans(ln)
		if len(spans) != 1 {
			t.Errorf("header row %d resolves to %d links, want the url: %q", i, len(spans), ln)
			continue
		}
		if spans[0].url != longURL {
			t.Errorf("header row %d links to %q, want the whole url", i, spans[0].url)
		}
	}
}

// The reason is as model-authored as the command — it quotes the path the
// command reached for — so clamping only the command leaves the panel able to
// outgrow the terminal.
func TestFSConfirmClampsLongReason(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateConfirm
	// A long out-of-workspace reason is the tallest a three-row Bash confirm gets.
	m.confirm.reason = serverapi.OutsideWriteConfirmReason + `: "` + strings.Repeat("deep/", 200) + `x" is outside "/ws"`
	m.confirm.command = "rm -rf /tmp/scratch"
	m.relayout()

	view := ansi.Strip(m.View().Content)
	if got := len(strings.Split(view, "\n")); got > 24 {
		t.Errorf("confirm frame is %d rows tall on a 24-row terminal:\n%s", got, view)
	}
	for _, want := range []string{"Yes, allow this command", "rm -rf /tmp/scratch"} {
		if !strings.Contains(view, want) {
			t.Errorf("clamped confirm dropped %q:\n%s", want, view)
		}
	}
}

// A PreToolUse hook rewrites the args in place, so the header has to re-wrap
// what it already wrapped, and the marker saying so has to survive a header that
// no longer fits on the title row.
func TestFSHookRewrittenHeaderRewraps(t *testing.T) {
	tl := &toolItem{name: "Bash", args: `{"command":"ls -1"}`, collapsed: true}
	if lines := tl.render(80); len(lines) != 1 {
		t.Fatalf("test setup: the short call should render one header row, got %d", len(lines))
	}

	tl.args = bashArgs(t, 6)
	tl.hookModified = true
	lines := tl.render(80)
	if len(lines) != 6 {
		t.Errorf("rewritten args rendered %d header rows, want 6:\n%s",
			len(lines), ansi.Strip(strings.Join(lines, "\n")))
	}
	if last := ansi.Strip(lines[len(lines)-1]); !strings.HasSuffix(last, "(args rewritten by hook)") {
		t.Errorf("the hook marker did not follow the wrapped args: %q", last)
	}
}

// A short call reads as one row, the way it always has.
func TestFSShortHeaderStaysOneRow(t *testing.T) {
	tl := &toolItem{name: "Bash", args: `{"command":"ls -1"}`, result: "a.go", done: true, collapsed: true}

	if lines := tl.headerLines(80); len(lines) != 1 {
		t.Errorf("short command rendered %d header rows:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	if tl.headerCapped(80) {
		t.Error("a one-row header should not report itself capped")
	}
}

// Reading the command is the reason to expand a call that is still running, so
// the click gate cannot wait for a result the way it does for output.
func TestFSRunningLongCommandIsExpandable(t *testing.T) {
	tl := &toolItem{name: "Bash", args: bashArgs(t, 24), collapsed: true}

	if tl.done {
		t.Fatal("test setup: the call should still be running")
	}
	if !tl.collapsible(80) {
		t.Error("a running call with a capped header should offer a toggle")
	}
}

// dimSGR is what lipgloss emits for color 8 — bright black, not 38;5;8.
const dimSGR = "\x1b[90m"

// Dimming the whole row would leave the words in the gutter color and let it
// bleed back in after each bold run.
func TestFSEditOutcomeRowIsNotDimmed(t *testing.T) {
	tl := &toolItem{
		name:   "EditFile",
		args:   `{"path":"a.go","old_string":"a\nb","new_string":"x"}`,
		result: "Edited a.go: replaced 1 occurrence(s)",
		done:   true,
	}
	row := rawLineWith(strings.Join(tl.render(80), "\n"), "Added")
	if row == "" {
		t.Fatal("no outcome row rendered")
	}
	// The ⎿ gutter is legitimately dim; nothing after it may be.
	_, text, ok := strings.Cut(row, "⎿")
	if !ok {
		t.Fatalf("outcome row lost its gutter:\n%q", row)
	}
	if strings.Contains(text, dimSGR) {
		t.Errorf("outcome row is dimmed:\n%q", row)
	}
	if !strings.Contains(row, "\x1b[1m") {
		t.Errorf("outcome row lost its bold counts:\n%q", row)
	}
}

// A deletion's new_string is empty, so nothing in the post-edit file can anchor its hunk:
// the number survives only because the producer resolved it before writing.
func TestFSEditDeletionKeepsLineNumbers(t *testing.T) {
	ws := t.TempDir()
	path := filepath.Join(ws, "a.go")
	if err := os.WriteFile(path, []byte("package main\n\nfunc main() {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}, Workspace: ws})
	m = sizedFS(t, m, 100, 24)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: make(chan any)})
	m = started.(FSModel)

	args, err := json.Marshal(map[string]string{
		"path": "a.go", "old_string": "\tprintln(\"hi\")\n", "new_string": "",
	})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.Update(agentToolStartMsg{Name: "EditFile", Args: string(args), StartLine: 4})
	m = s.(FSModel)
	e, _ := m.Update(agentToolEndMsg{Name: "EditFile", Result: "Edited a.go"})
	m = e.(FSModel)

	if got := m.cur().lastTool.startLine; got != 4 {
		t.Fatalf("startLine = %d, want 4", got)
	}
	if body := ansi.Strip(strings.Join(m.cur().lastTool.render(m.contentWidth()), "\n")); !strings.Contains(body, "4  - ") {
		t.Errorf("removed line missing its number:\n%s", body)
	}
}

// The header reads as one line, so the argument keeps the label's color instead of the
// dim gutter color the result rows use.
func TestFSToolHeaderArgsAreNotDimmed(t *testing.T) {
	tl := &toolItem{name: "ReadFile", args: `{"path":"cmd/cli/cmd/code/tui/diff.go"}`}

	header := rawLineWith(strings.Join(tl.render(80), "\n"), "Read(")
	if header == "" {
		t.Fatal("no header rendered")
	}
	if strings.Contains(header, dimSGR) {
		t.Errorf("header argument is dimmed:\n%q", header)
	}
}

// A failed edit reports "Error: ..." with a nil Go error, so isError is false
// and only the text marks the failure.
func TestFSFailedEditShowsItsError(t *testing.T) {
	tl := &toolItem{
		name:   "EditFile",
		args:   `{"path":"a.go","old_string":"missing","new_string":"new"}`,
		result: "Error: old_string not found in file. Make sure the string matches exactly.",
		done:   true,
	}
	joined := ansi.Strip(strings.Join(tl.render(80), "\n"))
	if !strings.Contains(joined, "Error: old_string not found") {
		t.Errorf("failed edit hid its error:\n%s", joined)
	}
	if strings.Contains(joined, "Added 1 line") {
		t.Errorf("failed edit claimed a change it did not make:\n%s", joined)
	}
}

func TestFSEmptyResponseNotice(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)
	done, _ := m.Update(agentTurnDoneMsg{Content: "", Iterations: 1})
	m = done.(FSModel)
	if !strings.Contains(m.View().Content, "empty response") {
		t.Errorf("turn with no output showed no empty-response notice:\n%s", ansi.Strip(m.View().Content))
	}
}

// A window that did not ask for the stop learns of it through the turn's closing
// error, which must read as the stop it was rather than as an agent failure.
func TestFSInterruptedTurnErrorIsNotAFailure(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)
	m.cur().queued = append(m.cur().queued, "the next thing")

	stopped, _ := m.Update(agentErrorMsg{Err: context.Canceled, Interrupted: true})
	m = stopped.(FSModel)

	view := ansi.Strip(m.View().Content)
	if strings.Contains(view, "Agent error") {
		t.Errorf("a cancelled turn was reported as an agent error:\n%s", view)
	}
	if !strings.Contains(view, "(interrupted)") {
		t.Errorf("the cancelled turn was not reported as interrupted:\n%s", view)
	}
	if len(m.cur().queued) != 0 {
		t.Errorf("the stop left %d queued message(s) to submit", len(m.cur().queued))
	}
}

// A clear someone else asked for already wound the children down on the daemon;
// this window catching up later must not stop the ones the fresh turn started.
func TestFSSessionClearedLeavesChildrenToTheDaemon(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = append(m.cur().items, &noticeItem{text: "the old conversation"})

	cleared, _ := m.Update(SessionClearedMsg{Text: "Conversation cleared. Starting fresh."})
	m = cleared.(FSModel)

	if agent.stopAllCount != 0 || agent.clearedCount != 0 {
		t.Errorf("a peer reset stopped %d and cleared %d times, want neither", agent.stopAllCount, agent.clearedCount)
	}
	view := ansi.Strip(m.View().Content)
	if strings.Contains(view, "the old conversation") {
		t.Errorf("the cleared conversation is still drawn:\n%s", view)
	}
	if !strings.Contains(view, "Conversation cleared. Starting fresh.") {
		t.Errorf("the clear notice is missing:\n%s", view)
	}
}

// A prompt the clear aborted leaves on its own resolved event, however the two land.
// Hidden by the reset instead, its reply channel stayed set and every later prompt
// waited behind it for good.
func TestFSSessionClearedLeavesAShownPromptToItsResolution(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "audit", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	footer := func(m FSModel) string {
		f, _ := m.footerView()
		return ansi.Strip(f)
	}

	done := make(chan struct{})
	next, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Agent: "audit", Session: "task-1", Result: make(chan ConfirmResult, 1), Done: done})
	m = next.(FSModel)
	next, _ = m.Update(SessionClearedMsg{Text: "Conversation cleared. Starting fresh."})
	m = next.(FSModel)
	if !strings.Contains(footer(m), "rm -rf build") {
		t.Fatalf("the clear hid the prompt before its request was resolved:\n%s", footer(m))
	}

	close(done)
	next, _ = m.Update(approvalResolvedMsg{done: done})
	m = next.(FSModel)
	if strings.Contains(footer(m), "rm -rf build") {
		t.Fatalf("the resolved prompt stayed up:\n%s", footer(m))
	}
	next, _ = m.Update(ConfirmRequestMsg{Command: "go vet ./...", Reason: "shell", Result: make(chan ConfirmResult, 1)})
	m = next.(FSModel)
	if !strings.Contains(footer(m), "go vet ./...") {
		t.Errorf("a prompt after the clear never showed:\n%s", footer(m))
	}
}

func TestFSSearchCurrentMatchDistinct(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = []transcriptItem{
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = []transcriptItem{&noticeItem{text: "select me please", style: lipgloss.NewStyle()}}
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
	m.cur().cancelTurn = func() {}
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = []transcriptItem{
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 40)
	var big strings.Builder
	for range 30 {
		big.WriteString("x\\n")
	}
	tl := &toolItem{name: "WriteFile", args: `{"content":"` + big.String() + `"}`, result: "ok", done: true, collapsed: true}
	m.cur().items = []transcriptItem{tl}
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)
	var big strings.Builder
	for range 30 {
		big.WriteString("x\\n")
	}
	// Bash, not an edit tool: an edit block has nothing for a click to reveal.
	tl := &toolItem{name: "Bash", args: `{"command":"ls"}`, result: big.String(), done: true, collapsed: true}
	m.cur().items = []transcriptItem{tl}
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)
	note := &noticeItem{text: "hello world", style: lipgloss.NewStyle()}
	m.cur().items = []transcriptItem{note}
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = []transcriptItem{&noticeItem{text: "drag me", style: lipgloss.NewStyle()}}
	m.rebuild()

	c, _ := m.Update(tea.MouseClickMsg{X: 0, Y: 0, Button: tea.MouseLeft})
	m = c.(FSModel)
	mo, _ := m.Update(tea.MouseMotionMsg{X: 4, Y: 0, Button: tea.MouseLeft})
	m = mo.(FSModel)
	if !m.selecting {
		t.Fatal("not in a drag after click+motion")
	}

	ch := make(chan AskAnswer, 1)
	m.cur().events = make(chan any)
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	s, _ := m.Update(agentToolStartMsg{Name: "AskUserQuestion", Args: `{"question":"Which auth method?"}`})
	m = s.(FSModel)
	if n := toolItemCount(m.cur().items); n != 0 {
		t.Fatalf("AskUserQuestion should not append a tool block; got %d", n)
	}
	if m.cur().lastTool != nil {
		t.Fatal("lastTool should be cleared for a hidden tool")
	}

	respCh := make(chan AskAnswer, 1)
	a, _ := m.Update(AskUserRequestMsg{Question: "Which auth method?", Header: "Auth", Response: respCh, Options: []AskOption{{Label: "OAuth"}, {Label: "JWT"}}})
	m = a.(FSModel)
	m.submitAsk(AskAnswer{Text: "OAuth"})

	// A late tool_end must not resurrect a tool block.
	e, _ := m.Update(agentToolEndMsg{Name: "AskUserQuestion", Result: "OAuth"})
	m = e.(FSModel)

	if n := toolItemCount(m.cur().items); n != 0 {
		t.Fatalf("no tool block should exist after the answer; got %d", n)
	}
	ans := findAskAnswer(m.cur().items)
	if ans == nil {
		t.Fatal("expected an askAnswerItem for the answered question")
	}
	if ans.question != "Which auth method?" || ans.answer != "OAuth" {
		t.Fatalf("unexpected answer block: %+v", ans)
	}
}

func TestFSSeedHistoryRendersAnsweredQuestion(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.seedHistory([]HistoryItem{
		{Kind: "assistant", Text: "Let me confirm."},
		{Kind: "tool_call", ToolName: "AskUserQuestion", ToolArgs: `{"question":"Which auth method?","header":"Auth"}`},
		{Kind: "tool_result", Text: "OAuth"},
	})

	if n := toolItemCount(m.cur().items); n != 0 {
		t.Fatalf("resumed AskUserQuestion should not render a tool block; got %d", n)
	}
	ans := findAskAnswer(m.cur().items)
	if ans == nil {
		t.Fatal("expected an askAnswerItem on resume")
	}
	if ans.question != "Which auth method?" || ans.answer != "OAuth" {
		t.Fatalf("unexpected resumed answer block: %+v", ans)
	}
}

func TestFSSearchAcceptsMultibyte(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = []transcriptItem{&noticeItem{text: "visit the café now", style: lipgloss.NewStyle()}}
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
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

// Esc during a running turn interrupts it without touching the queue: the
// queued messages submit as the next turn instead of being retracted into the
// composer. Only ↑ unqueues.
func TestEscInterruptSendsQueuedMessages(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateStreaming
	m.cur().queued = []string{"first queued", "second queued"}

	u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = u.(FSModel)

	if got := m.textarea.Value(); got != "" {
		t.Errorf("esc retracted a queued message into the composer: %q", got)
	}
	if m.state != stateStreaming || m.cur().cancelTurn == nil {
		t.Errorf("queued message did not start the next turn; state = %d", m.state)
	}
	if got := m.cur().lastSent; got != "first queued" {
		t.Errorf("sent %q, want the oldest queued message first", got)
	}
	if len(m.cur().queued) != 1 || m.cur().queued[0] != "second queued" {
		t.Errorf("queue after interrupt = %v, want [second queued]", m.cur().queued)
	}
}

// ↑ during a running turn recalls the most recent queued message to the
// composer for editing — the unqueue gesture.
func TestUpArrowRecallsQueuedMessage(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateStreaming
	m.cur().queued = []string{"first queued", "second queued"}

	u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	m = u.(FSModel)

	if m.state != stateStreaming {
		t.Errorf("↑ disturbed the running turn; state = %d", m.state)
	}
	if got := m.textarea.Value(); got != "second queued" {
		t.Errorf("↑ recalled %q, want the most recent queued message", got)
	}
	if len(m.cur().queued) != 1 || m.cur().queued[0] != "first queued" {
		t.Errorf("queue after recall = %v, want [first queued]", m.cur().queued)
	}
}

func TestFSPickerEntryClearsDrag(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = []transcriptItem{&noticeItem{text: "drag me", style: lipgloss.NewStyle()}}
	m.rebuild()
	c, _ := m.Update(tea.MouseClickMsg{X: 0, Y: 0, Button: tea.MouseLeft})
	m = c.(FSModel)
	mo, _ := m.Update(tea.MouseMotionMsg{X: 4, Y: 0, Button: tea.MouseLeft})
	m = mo.(FSModel)
	if !m.selecting {
		t.Fatal("not in a drag")
	}
	// A keyboard-triggered model picker opens; mouse reporting goes off.
	m = submitFS(t, m, "/model")
	if m.selecting {
		t.Error("drag state not cleared entering the model picker")
	}
}

func TestFSResumeSeedsTranscript(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}, ResumeHistory: true})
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, ResumeHistory: true})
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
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
	m = submitFS(t, m, "/model")
	u, _ := m.Update(shiftTab)
	m = u.(FSModel)
	if stub.mode != "read-only" {
		t.Errorf("shift+tab in model-select should not cycle, mode = %q", stub.mode)
	}
}

func TestSettingRowViewAdaptsLongContent(t *testing.T) {
	row := settingRow{
		label: "Remote control for new sessions",
		value: "bypass-permissions",
	}
	for _, tc := range []struct {
		name      string
		width     int
		selected  bool
		wantLines int
	}{
		{name: "wide", width: 100, wantLines: 1},
		{name: "narrow", width: 48, wantLines: 2},
		{name: "narrow selected", width: 48, selected: true, wantLines: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := settingRowView(row, tc.selected, tc.width)
			lines := strings.Split(view, "\n")
			if len(lines) != tc.wantLines {
				t.Fatalf("setting rendered %d lines, want %d:\n%s", len(lines), tc.wantLines, ansi.Strip(view))
			}
			for i, line := range lines {
				if got := ansi.StringWidth(line); got > tc.width {
					t.Errorf("line %d width = %d, want <= %d: %q", i, got, tc.width, ansi.Strip(line))
				}
			}
			plain := ansi.Strip(view)
			for _, want := range []string{row.label, row.value} {
				if !strings.Contains(plain, want) {
					t.Errorf("setting row missing %q:\n%s", want, plain)
				}
			}
		})
	}
}

func TestFSSettingsLongRowsWrapAndMapClicks(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 32, 30)
	m.enterSettings()
	rows := m.filteredSettings()

	target := -1
	for i, row := range rows {
		if row.kind == rowToggleRemoteNewSessions {
			target = i
			break
		}
	}
	if target < 0 {
		t.Fatal("remote-control setting is missing")
	}
	m.settingsPicker.cursor = target
	m.settingsPicker.scroll = target
	m.relayout()

	for i, line := range strings.Split(m.View().Content, "\n") {
		if got := ansi.StringWidth(line); got > m.width {
			t.Errorf("line %d width = %d, want <= %d: %q", i, got, m.width, ansi.Strip(line))
		}
	}

	budget := settingsMaxRows(m.height)
	m.layoutSettingsRows(rows, m.width)
	m.settingsPicker.followCursor(budget)
	start, end, moreAbove := m.settingsPicker.layout(budget)
	y := m.pickerFirstRowY()
	if moreAbove > 0 {
		y++
	}
	for _, row := range m.settingsPicker.drawnRows(start, end) {
		if row.itemIdx == target {
			break
		}
		y += m.settingsPicker.lineSpan(row)
	}
	height := m.settingsPicker.lineSpan(pickerRow{itemIdx: target})
	if height < 2 {
		t.Fatalf("long row height = %d, want at least 2", height)
	}
	for line := range height {
		if got, ok := m.settingsPicker.rowAtY(y+line, m.pickerFirstRowY(), budget); !ok || got != target {
			t.Errorf("rowAtY on long-row line %d = (%d, %v), want (%d, true)", line, got, ok, target)
		}
	}
}

func TestFSSettingsWheelScrollUsesLineHeights(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 32, 20)
	m.enterSettings()
	m.layoutSettingsRows(m.filteredSettings(), m.width)
	m.mouseOn = true

	budget := settingsMaxRows(m.height)
	listY := m.pickerFirstRowY()
	for range len(m.settingsPicker.rows) * 2 {
		next, _ := m.Update(tea.MouseWheelMsg{Y: listY, Button: tea.MouseWheelDown})
		m = next.(FSModel)
	}
	if got, want := m.settingsPicker.scroll, m.settingsPicker.maxScrollRow(budget); got != want {
		t.Errorf("settings scroll = %d, want max tall-row scroll %d", got, want)
	}
	start, end, _ := m.settingsPicker.layout(budget)
	if end != len(m.settingsPicker.rows) {
		t.Errorf("last settings window = [%d,%d), want it to reach %d rows", start, end, len(m.settingsPicker.rows))
	}
}

func TestFSSettingsMenu(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", attribution: true}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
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
	for _, want := range []string{"Settings", "Search", "Permission mode", "Co-authored-by trailer", "Auto-scroll", "Reduce motion", "Auto-compact window", "Model", "Allocation"} {
		if !strings.Contains(out, want) {
			t.Errorf("settings view missing %q:\n%s", want, out)
		}
	}

	// Auto-scroll (full-screen only) defaults on; filter to it, toggle it off, and
	// confirm both the persisted setting and live follow flip.
	if !m.follow {
		t.Fatalf("follow should start enabled")
	}
	m = fsType(t, m, "scroll")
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
	requireSurface[*modelPickerSurface](t, m)
	u, _ := m.Update(modelsLoadedMsg{Models: []parallelworks.ModelEntry{{ID: "org:OpenAI/gpt-5"}}})
	m = fsKey(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.host.owner() != nil || m.state != stateSettings {
		t.Errorf("esc from a settings-launched picker should return to settings, got owner %T, state %d", m.host.owner(), m.state)
	}
}

// fsKey drives one key press through the full-screen model's Update loop.
func fsKey(t *testing.T, m FSModel, k tea.KeyPressMsg) FSModel {
	t.Helper()
	u, _ := m.Update(k)
	return u.(FSModel)
}

// completeSessionSwitch stands in for the tea runtime: /clear and a picker
// resume run off the update loop, so the test executes the returned batch and
// feeds the switch's result back into Update.
func completeSessionSwitch(t *testing.T, m FSModel, cmd tea.Cmd) FSModel {
	t.Helper()
	if m.state != stateSwitchingSession {
		t.Fatalf("state = %v, want stateSwitchingSession", m.state)
	}
	if cmd == nil {
		t.Fatal("the session switch returned no command")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatalf("the session switch should return a command batch, got %T", cmd())
	}
	for _, child := range batch {
		switch msg := child().(type) {
		case clearCommandResultMsg, resumeSessionResultMsg:
			next, _ := m.Update(msg)
			m = next.(FSModel)
		}
	}
	return m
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Commands: []SlashCommandInfo{{Name: "model"}, {Name: "clear"}}})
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

// Esc closes the slash palette without clearing or arming a clear of the
// draft; any input change brings the palette back.
func TestFSPaletteEscapeDismissesWithoutClearingDraft(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent, Commands: []SlashCommandInfo{{Name: "model"}, {Name: "mcp"}}})
	m = sizedFS(t, m, 80, 20)

	m.textarea.SetValue("/m")
	if !m.paletteActive() {
		t.Fatal("typing /m should open the palette")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.paletteActive() {
		t.Error("esc did not close the palette")
	}
	if got := m.textarea.Value(); got != "/m" {
		t.Errorf("esc changed the draft to %q", got)
	}
	if m.clearArmed {
		t.Error("esc with an open palette armed the composer clear")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'o', Text: "o"})
	if !m.paletteActive() {
		t.Error("palette did not reopen after the input changed")
	}
}

// Completing from the palette replaces only the slash token, so words typed
// before the command survive.
func TestFSPaletteCompletionKeepsPrecedingText(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent, Commands: []SlashCommandInfo{{Name: "goal"}}})
	m = sizedFS(t, m, 80, 20)

	m.textarea.SetValue("explain /go")
	if !m.paletteActive() {
		t.Fatal("a slash token after ordinary text should open the palette")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.textarea.Value(); got != "explain /goal " {
		t.Errorf("tab completion dropped the preceding text: %q", got)
	}
}

// The palette rows show each command's usage (argument hint), not just its name.
func TestFSPaletteShowsArgumentHints(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent, Commands: []SlashCommandInfo{
		{Name: "deploy", Usage: "/deploy <env>", Description: "Deploy the app."},
	}})
	m = sizedFS(t, m, 80, 20)
	m.textarea.SetValue("/de")
	if !m.paletteActive() {
		t.Fatal("palette should be active")
	}
	view := ansi.Strip(renderPaletteList(m.filteredCommands(), &m.palettePicker, m.width))
	if !strings.Contains(view, "/deploy <env>") {
		t.Errorf("palette does not render the argument hint:\n%s", view)
	}
}

// An explicit skill invocation shows feedback only when the agent reports that
// the provider accepted and committed it.
func TestFSSkillInvocationShowsActivationFeedback(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", slashPrompts: map[string]string{
		"deploy": "⚡ activated skill /deploy · project skill",
	}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Commands: []SlashCommandInfo{{Name: "deploy"}}})
	m = sizedFS(t, m, 80, 24)

	m.textarea.SetValue("/deploy prod")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if transcriptHas(m.cur().items, "activated skill /deploy") {
		t.Fatal("activation notice appeared before the authoritative agent event")
	}
	m.cur().events = make(chan any)
	next, _ := m.Update(agentNoticeMsg{Content: "⚡ activated skill /deploy · project skill", Session: rootSessionID})
	m = next.(FSModel)
	transcript := strings.Join(m.plainFull, "\n")
	if !strings.Contains(transcript, "activated skill /deploy") {
		t.Errorf("no activation notice in the transcript:\n%s", transcript)
	}
}

func TestFSSkillsCommandRunsOffUpdateLoop(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	agent := &stubAgent{
		mode: "accept-edits", slashStarted: started, slashWait: release,
		slashResult:     "Reloaded 1 skill(s).",
		paletteCommands: []SlashCommandInfo{{Name: "review", Description: "project skill"}},
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	next, cmd := m.submitMessage("/skills reload")
	m = next.(FSModel)
	if m.state != stateLoadingSkills || cmd == nil {
		t.Fatalf("/skills state/cmd = %v/%v, want nonblocking loading command", m.state, cmd != nil)
	}
	batchMsg := cmd()
	batch, ok := batchMsg.(tea.BatchMsg)
	if !ok {
		t.Fatalf("/skills command produced %T, want tea.BatchMsg", batchMsg)
	}
	results := make(chan tea.Msg, len(batch))
	for _, child := range batch {
		go func() { results <- child() }()
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("background /skills handler did not start")
	}
	if m.state != stateLoadingSkills {
		t.Fatal("blocking handler changed model state outside Update")
	}
	close(release)

	var result skillsCommandResultMsg
	for range batch {
		msg := <-results
		if typed, ok := msg.(skillsCommandResultMsg); ok {
			result = typed
		}
	}
	next, _ = m.Update(result)
	m = next.(FSModel)
	if m.state != stateReady {
		t.Fatalf("state after /skills result = %v, want ready", m.state)
	}
	if !slices.ContainsFunc(m.commands, func(command SlashCommandInfo) bool { return command.Name == "review" }) {
		t.Fatal("/skills result did not refresh the slash palette")
	}
	if !transcriptHas(m.cur().items, "Reloaded 1 skill(s).") {
		t.Fatal("/skills result was not rendered")
	}
}

// /compact is a model round trip; running it on the update loop would leave the
// last painted frame — typed command and all — frozen on screen until it returns.
func TestFSCompactRunsOffUpdateLoop(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	agent := &stubAgent{
		mode: "accept-edits", slashStarted: started, slashWait: release,
		slashResult: "Compacted 40 messages into a summary.",
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	next, cmd := m.submitMessage("/compact")
	m = next.(FSModel)
	if m.cur().compaction == nil || cmd == nil {
		t.Fatalf("/compact progress/cmd = %v/%v, want a nonblocking compaction", m.cur().compaction != nil, cmd != nil)
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatal("/compact did not produce a command batch")
	}
	results := make(chan tea.Msg, len(batch))
	for _, child := range batch {
		go func() { results <- child() }()
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("background /compact handler did not start")
	}
	// The composer stays usable and the progress block lives in the transcript,
	// matching how a running turn behaves.
	if m.state != stateReady {
		t.Fatalf("state during compaction = %v, want ready so the composer stays live", m.state)
	}
	if !transcriptHas(m.cur().items, "Compacting conversation") {
		t.Error("no progress block in the transcript while compaction runs")
	}
	if !transcriptHas(m.cur().items, "/compact") {
		t.Error("the invocation was not echoed into the transcript")
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	m = next.(FSModel)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	if !slices.Equal(m.cur().queued, []string{"q"}) {
		t.Errorf("input sent during compaction did not queue: %v", m.cur().queued)
	}
	close(release)

	var result compactCommandResultMsg
	for range batch {
		if typed, ok := (<-results).(compactCommandResultMsg); ok {
			result = typed
		}
	}
	next, _ = m.Update(result)
	m = next.(FSModel)
	if m.cur().compaction != nil {
		t.Error("progress block still marked running after the result landed")
	}
	if !transcriptHas(m.cur().items, "Compacted 40 messages into a summary.") {
		t.Error("/compact result was not rendered")
	}
	if !transcriptHas(m.cur().items, "Compacted the conversation in") {
		t.Error("progress block did not close out with its elapsed time")
	}
	if !m.cur().dirty {
		t.Error("compacted session must be marked dirty so switch-in reseeds it")
	}
}

// Cancelling must abort the request, not just release the UI: a compaction left
// running would rewrite the history under whatever the user does next.
func TestFSCompactCancelAbortsRequest(t *testing.T) {
	started := make(chan struct{}, 1)
	agent := &stubAgent{
		mode: "accept-edits", slashStarted: started, slashWait: make(chan struct{}),
		slashResult: "Compacted 40 messages into a summary.",
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	next, cmd := m.submitMessage("/compact")
	m = next.(FSModel)
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatal("/compact did not produce a command batch")
	}
	results := make(chan tea.Msg, len(batch))
	for _, child := range batch {
		go func() { results <- child() }()
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("background /compact handler did not start")
	}

	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(FSModel)
	if m.cur().compaction != nil {
		t.Fatal("compaction still marked running after cancel")
	}
	if !transcriptHas(m.cur().items, "Compaction cancelled") {
		t.Error("cancel was not reported in the transcript")
	}

	// The handler observes the cancelled context and returns; its late result
	// must not land on a session the user has moved on from.
	var late compactCommandResultMsg
	for range batch {
		select {
		case msg := <-results:
			if typed, ok := msg.(compactCommandResultMsg); ok {
				late = typed
			}
		case <-time.After(time.Second):
			t.Fatal("cancel did not abort the in-flight request")
		}
	}
	next, _ = m.Update(late)
	m = next.(FSModel)
	if transcriptHas(m.cur().items, "Compacted 40 messages into a summary.") || m.cur().dirty {
		t.Error("a cancelled compaction still applied its result")
	}
}

// startCompaction dispatches /compact and runs its command batch in the
// background, returning the model with the request in flight and a channel of
// the batch's messages.
func startCompaction(t *testing.T, m FSModel, started <-chan struct{}) (FSModel, chan tea.Msg, int) {
	t.Helper()
	next, cmd := m.submitMessage("/compact")
	m = next.(FSModel)
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatal("/compact did not produce a command batch")
	}
	results := make(chan tea.Msg, len(batch))
	for _, child := range batch {
		go func() { results <- child() }()
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("background /compact handler did not start")
	}
	return m, results, len(batch)
}

// An agent that declines to compact (too short a history, or busy) must not be
// reported as a completed compaction.
func TestFSCompactRefusalIsNotReportedAsSuccess(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	agent := &stubAgent{
		mode: "accept-edits", slashStarted: started, slashWait: release,
		slashResult: "Not enough messages to compact.", compactRefuses: true,
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	m, results, count := startCompaction(t, m, started)
	close(release)
	var result compactCommandResultMsg
	for range count {
		if typed, ok := (<-results).(compactCommandResultMsg); ok {
			result = typed
		}
	}
	next, _ := m.Update(result)
	m = next.(FSModel)

	if transcriptHas(m.cur().items, "Compacted the conversation in") {
		t.Error("a refused compaction was rendered as a completed one")
	}
	if transcriptHas(m.cur().items, "Compacting conversation") {
		t.Error("the progress block should be dropped when nothing was compacted")
	}
	if !transcriptHas(m.cur().items, "Not enough messages to compact.") {
		t.Error("the agent's reason was not shown")
	}
	if m.cur().dirty {
		t.Error("a refused compaction must not mark the session for reseeding")
	}
}

// Esc belongs to whatever the user has open first: cancelling the compaction
// underneath would be a surprise.
func TestFSCompactCancelYieldsToOpenPalette(t *testing.T) {
	started := make(chan struct{}, 1)
	agent := &stubAgent{
		mode: "accept-edits", slashStarted: started, slashWait: make(chan struct{}),
		paletteCommands: []SlashCommandInfo{{Name: "model", Description: "pick a model"}},
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)
	m.commands = agent.paletteCommands

	m, _, _ = startCompaction(t, m, started)
	for _, r := range "/mo" {
		next, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = next.(FSModel)
	}
	if !m.paletteActive() {
		t.Fatal("typing a slash prefix during compaction should open the palette")
	}
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(FSModel)
	if m.paletteActive() {
		t.Error("esc did not close the palette")
	}
	if m.cur().compaction == nil {
		t.Error("esc closing the palette also cancelled the compaction")
	}
	// A second esc, with nothing else open, does reach the compaction.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if next.(FSModel).cur().compaction != nil {
		t.Error("esc with no overlay open should cancel the compaction")
	}
}

// Stopping a session has to take its compaction with it, or the request lands
// later on history the user believes is settled.
func TestFSStopSessionAbortsCompaction(t *testing.T) {
	started := make(chan struct{}, 1)
	agent := &stubAgent{mode: "accept-edits", slashStarted: started, slashWait: make(chan struct{})}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	m, results, count := startCompaction(t, m, started)
	m.stopSession(m.active)
	if m.cur().compaction != nil || m.cur().compactCancel != nil {
		t.Fatal("stopSession left the compaction running")
	}
	for range count {
		select {
		case <-results:
		case <-time.After(time.Second):
			t.Fatal("stopSession did not abort the in-flight request")
		}
	}
}

// A second leading skill invocation is rejected with a clear message instead
// of silently becoming literal arguments to the first.
func TestFSStackedSkillInvocationRejected(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", slashPrompts: map[string]string{"lint": "", "test": ""}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	m.textarea.SetValue("/lint /test src")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.state != stateReady {
		t.Fatalf("state = %d, want stateReady (no turn should start)", m.state)
	}
	transcript := strings.Join(m.plainFull, "\n")
	if !strings.Contains(transcript, "not supported") {
		t.Errorf("no rejection notice:\n%s", transcript)
	}
	if len(agent.turnPrompts) != 0 {
		t.Errorf("a turn ran despite the rejection: %v", agent.turnPrompts)
	}

	// A slash-leading path argument is not a stacked invocation.
	m.textarea.SetValue("/lint /src/main.go")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.state == stateReady {
		t.Error("slash-path argument was wrongly rejected as stacking")
	}
}

func TestFSSkillInvocationRejectsMalformedArguments(t *testing.T) {
	agent := &stubAgent{
		mode:               "accept-edits",
		slashPrompts:       map[string]string{"review": ""},
		slashValidationErr: errors.New(`invalid arguments for /review: unterminated double quote`),
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	m.textarea.SetValue(`/review "unterminated`)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.state != stateReady {
		t.Fatalf("state = %d, want ready", m.state)
	}
	if len(agent.resolvedSkills) != 0 || len(agent.turnPrompts) != 0 {
		t.Fatalf("malformed invocation ran: resolved=%v prompts=%v", agent.resolvedSkills, agent.turnPrompts)
	}
	if !transcriptHas(m.cur().items, "unterminated double quote") {
		t.Error("malformed argument diagnostic missing")
	}
}

// TestFSConfirmPromptIsSelfContained verifies the permission prompt renders as one
// footer panel: its details never leak into the transcript, and the command and
// options show in the panel.
func TestFSConfirmPromptIsSelfContained(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {} // simulate an active turn so agentStartedMsg is accepted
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
		m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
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

// TestFSSlashCommandQueuesDuringTurn verifies a slash command submitted while
// the agent is streaming is queued, not executed mid-turn — a /model switch
// applies to the next turn, not the one in flight (matching Claude Code).
func TestFSSlashCommandQueuesDuringTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	// Simulate an active agent turn.
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)
	if m.state != stateStreaming {
		t.Fatalf("expected stateStreaming, got %d", m.state)
	}

	// Type "/model" and submit.
	for _, r := range "/model" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = u.(FSModel)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	// The slash command should stay queued; the turn is undisturbed.
	if m.state != stateStreaming {
		t.Errorf("/model interrupted the turn: state %d, want stateStreaming", m.state)
	}
	if len(m.cur().queued) != 1 || m.cur().queued[0] != "/model" {
		t.Errorf("expected /model queued, got %v", m.cur().queued)
	}
}

// TestFSRegularMessageQueuesDuringTurn verifies a plain (non-slash) message
// submitted while streaming is still queued for after the turn, preserving the
// prior behavior for actual chat messages.
func TestFSRegularMessageQueuesDuringTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	for _, r := range "hello there" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = u.(FSModel)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if m.state != stateStreaming {
		t.Errorf("state changed to %d; a message should not interrupt streaming", m.state)
	}
	if len(m.cur().queued) != 1 || m.cur().queued[0] != "hello there" {
		t.Errorf("expected message queued, got %v", m.cur().queued)
	}
}

// TestFSPasteDuringTurn verifies terminal bracketed paste is accepted into the
// input while the agent is streaming, matching the ctrl+v text-paste path.
func TestFSPasteDuringTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	u, _ := m.Update(tea.PasteMsg{Content: "pasted mid-turn"})
	m = u.(FSModel)

	if got := m.textarea.Value(); got != "pasted mid-turn" {
		t.Errorf("paste during streaming dropped: textarea = %q", got)
	}
}

// TestFSTurnDoneDrainsQueuedSlashCommand verifies a /model queued during a turn
// opens the picker once the turn finishes (drainQueue -> submitMessage).
func TestFSTurnDoneDrainsQueuedSlashCommand(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	// Queue /model mid-turn.
	for _, r := range "/model" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = u.(FSModel)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.cur().queued) != 1 || m.cur().queued[0] != "/model" {
		t.Fatalf("expected /model queued, got %v", m.cur().queued)
	}

	// Turn finishes; the queued command should now run and open the picker.
	done, _ := m.Update(agentTurnDoneMsg{Content: "done", Iterations: 1})
	m = done.(FSModel)

	requireSurface[*modelPickerSurface](t, m)
	if len(m.cur().queued) != 0 {
		t.Errorf("queue not drained: %v", m.cur().queued)
	}
}

// TestFSReadOnlyCommandRunsDuringTurn verifies that read-only slash commands
// (e.g. /cost) execute immediately during a streaming turn instead of being
// queued. The stub agent returns "ok" from HandleSlashCommand, so the result
// should appear as a notice while the turn is still active.
func TestFSReadOnlyCommandRunsDuringTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	// Simulate an active turn.
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	// Type and submit /cost mid-turn.
	for _, r := range "/cost" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = u.(FSModel)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	// /cost should have run immediately — not queued.
	if len(m.cur().queued) != 0 {
		t.Errorf("expected /cost to run immediately, not queue; queued=%v", m.cur().queued)
	}
	// Still streaming — the command didn't disrupt the turn.
	if m.state != stateStreaming {
		t.Errorf("expected stateStreaming after /cost, got %d", m.state)
	}
	// The result ("ok") should be visible in the transcript.
	transcript := ansi.Strip(m.View().Content)
	if !strings.Contains(transcript, "ok") {
		t.Errorf("expected /cost result in transcript, got:\n%s", transcript)
	}
}

// TestFSStateChangeCommandStillQueuedDuringTurn verifies that a state-changing
// slash command like /model is still queued (not executed) during a turn.
func TestFSStateChangeCommandStillQueuedDuringTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	for _, r := range "/model" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = u.(FSModel)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if len(m.cur().queued) != 1 || m.cur().queued[0] != "/model" {
		t.Fatalf("expected /model queued during turn, got %v", m.cur().queued)
	}
	if m.state != stateStreaming {
		t.Errorf("expected stateStreaming, got %d", m.state)
	}
}

// TestFSPlainMessageStillQueuedDuringTurn verifies a plain (non-slash) message
// submitted during a turn is queued, not sent.
func TestFSPlainMessageStillQueuedDuringTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	for _, r := range "hello world" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = u.(FSModel)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if len(m.cur().queued) != 1 || m.cur().queued[0] != "hello world" {
		t.Fatalf("expected plain message queued, got %v", m.cur().queued)
	}
}

// TestFSClearCommandQueuedDuringTurn verifies that /clear — which mutates session
// state — is queued during a turn, not executed immediately.
func TestFSClearCommandQueuedDuringTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	for _, r := range "/clear" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = u.(FSModel)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if len(m.cur().queued) != 1 || m.cur().queued[0] != "/clear" {
		t.Fatalf("expected /clear queued during turn, got %v", m.cur().queued)
	}
}

func withInlineAuthPrompt(t *testing.T) {
	t.Helper()
	orig := authPromptCmd
	authPromptCmd = func(ctx context.Context, agent AgentRunner) tea.Cmd {
		return func() tea.Msg {
			result, err := agent.ReauthenticateWithCredential(ctx, "stub-secret")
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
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

// TestFSHistoryNavSurvivesSwitching drives the exact flow that jammed: recall a
// prompt with ↑ then step back with ↓, repeatedly, interleaved with agent
// switches. ↓ must always return to the empty draft — the composer's history
// cursor must not drift out of sync across switches or repeated cycles.
func TestFSHistoryNavSurvivesSwitching(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", history: []string{
		"first",
		"a multi-line\nprompt with\nembedded newlines",
		"a considerably longer prompt that will wrap across several visual lines when the terminal is narrow enough to force it",
		"third",
	}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 40, 24)
	// main sits in streaming (as it does while subagents run); child is idle.
	m.state = stateStreaming
	m.sessions[0].state = stateStreaming
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	up := tea.KeyPressMsg{Code: tea.KeyUp}
	down := tea.KeyPressMsg{Code: tea.KeyDown}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }

	// walk presses k until done, failing if the recalled entry changes on the way.
	walk := func(label string, k tea.KeyPressMsg, done func() bool) {
		want := m.textarea.Value()
		for i := 0; !done(); i++ {
			if i > 10 {
				t.Fatalf("%s: arrow never reached the edge of %q", label, want)
			}
			press(k)
			if m.textarea.Value() != want {
				t.Fatalf("%s: arrow inside a recalled entry changed it to %q", label, m.textarea.Value())
			}
		}
	}
	// recallDeep walks back to the oldest prompt then forward to the empty draft,
	// row by row through multi-row entries (↑ lands at the end, ↓ at the start).
	recallDeep := func(label string) {
		n := len(stub.history)
		for i := n - 1; i >= 0; i-- {
			press(up)
			if m.textarea.Value() != stub.history[i] {
				t.Fatalf("%s: ↑ did not recall %q, got %q (idx=%d)", label, stub.history[i], m.textarea.Value(), m.historyIdx)
			}
			multiRow := m.textarea.LineCount() > 1 || m.textarea.LineInfo().Height > 1
			if multiRow && m.cursorOnFirstRow() {
				t.Fatalf("%s: ↑ recalled %q with the cursor on its first row; it must land at the end", label, stub.history[i])
			}
			walk(label, up, func() bool { return m.cursorOnFirstRow() })
		}
		press(up)
		if m.textarea.Value() != stub.history[0] {
			t.Fatalf("%s: ↑ at the oldest prompt must be a no-op, got %q", label, m.textarea.Value())
		}
		for i := 1; i <= n; i++ {
			press(down)
			want := ""
			if i < n {
				want = stub.history[i]
			}
			if m.textarea.Value() != want || m.textarea.Line() != 0 || m.textarea.Column() != 0 {
				t.Fatalf("%s: ↓ should show %q with the cursor at the start, got %q line=%d col=%d (idx=%d)", label, want, m.textarea.Value(), m.textarea.Line(), m.textarea.Column(), m.historyIdx)
			}
			walk(label, down, func() bool { return m.cursorOnLastRow() })
		}
		if m.historyIdx != n {
			t.Fatalf("%s: history cursor not reset after returning to the draft, idx=%d", label, m.historyIdx)
		}
	}
	// switchViaList uses the real key path: ↓ from the empty input enters the
	// agent list (caret on the active row), ↑/↓ move the caret, Enter switches
	// and keeps the caret in the list, esc returns to the input.
	esc := tea.KeyPressMsg{Code: tea.KeyEscape}
	switchViaList := func(target int) {
		press(down)
		if !m.inAgentList {
			t.Fatalf("↓ from empty input did not enter the agent list (idx=%d)", m.historyIdx)
		}
		for m.switcherCursor < target {
			press(down)
		}
		for m.switcherCursor > target {
			press(up)
		}
		press(enter)
		if m.active != target {
			t.Fatalf("switch to %d failed, active=%d", target, m.active)
		}
		if !m.inAgentList || m.switcherCursor != target {
			t.Fatalf("enter left the agent list (in=%v cursor=%d); the caret must stay on the selected row", m.inAgentList, m.switcherCursor)
		}
		press(esc)
		if m.inAgentList {
			t.Fatal("esc did not return to the input")
		}
	}

	for i := range 5 {
		recallDeep(fmt.Sprintf("main round %d", i))
		switchViaList(1) // into child
		recallDeep(fmt.Sprintf("child round %d", i))
		switchViaList(0) // back to main
	}

	// ↓ must never be a dead key: with a typed draft at the newest position it
	// drops into the agent list (draft preserved), and ↑ from the top returns.
	m.textarea.SetValue("half-typed draft")
	press(down)
	if !m.inAgentList {
		t.Fatalf("↓ with a draft did not enter the agent list (stuck): idx=%d", m.historyIdx)
	}
	press(up) // at the top row → back to the input
	if m.inAgentList {
		t.Fatal("↑ from the top row did not return to the input")
	}
	if m.textarea.Value() != "half-typed draft" {
		t.Fatalf("draft was lost entering/leaving the agent list, got %q", m.textarea.Value())
	}
}

// TestFSRoutesBackgroundRootChunkToSnapshot verifies session-tagged events route
// to the owning session: while viewing a subagent, a root-tagged chunk mutates
// the root's background snapshot, not the active child transcript.
func TestFSRoutesBackgroundRootChunkToSnapshot(t *testing.T) {
	m := goldenFS(t)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1) // view the child; root becomes a background session
	m.sessions[0].events = make(chan any, 1)

	liveBefore := len(m.cur().items)
	rootBefore := len(m.sessions[0].items)

	next, _ := m.Update(agentStreamChunkMsg{Content: "background root text", Session: rootSessionID})
	m = next.(FSModel)

	if len(m.cur().items) != liveBefore {
		t.Errorf("active child transcript changed on a background root chunk: %d → %d", liveBefore, len(m.cur().items))
	}
	if len(m.sessions[0].items) != rootBefore+1 {
		t.Errorf("root snapshot did not receive the background chunk: %d → %d", rootBefore, len(m.sessions[0].items))
	}
	if m.activeID() != "task-1" {
		t.Errorf("active session changed unexpectedly: %s", m.activeID())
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, ResumeHistory: true})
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
		Ctx:    t.Context(),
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
		Ctx:    t.Context(),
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
	m := NewFullscreenModel(Config{Ctx: t.Context(), Client: startup, Agent: stub})
	m = sizedFS(t, m, 80, 24)

	updated, _ := m.Update(authResultMsg{result: "Re-authentication cancelled."})
	m = updated.(FSModel)

	if m.client != startup {
		t.Errorf("cancelled re-auth must not swap the client")
	}
}

// deferredTurnFS submits prompt under an org model with no allocation, landing in the allocation picker as it fetches.
func deferredTurnFS(t *testing.T, stub *stubAgent, prompt string) FSModel {
	t.Helper()
	stub.model = "org:OpenAI/gpt-5"
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m = submitFS(t, m, prompt)
	requireSurface[*allocationPickerSurface](t, m)
	return m
}

var prodAllocation = allocationsLoadedMsg{Allocations: []parallelworks.Allocation{{Name: "prod"}}}

func TestFSAllocationPickRunsTheDeferredPrompt(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	u, _ := deferredTurnFS(t, stub, "audit the config loader").Update(prodAllocation)
	m := u.(FSModel)
	if len(stub.turnPrompts) != 0 {
		t.Fatal("the turn ran before an allocation was picked")
	}
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = u.(FSModel)
	collectCmdMsgs(cmd)
	if len(stub.turnPrompts) != 1 || stub.turnPrompts[0] != "audit the config loader" {
		t.Fatalf("turn prompts = %v, want the deferred prompt", stub.turnPrompts)
	}
	requirePhase(t, m, stateStreaming)
	if !strings.Contains(ansi.Strip(m.View().Content), "Allocation: prod") {
		t.Error("the pick left no allocation notice")
	}
}

func TestFSAllocationDismissReturnsTheDeferredPrompt(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	u, _ := deferredTurnFS(t, stub, "audit the config loader").Update(prodAllocation)
	m := fsKey(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.host.owner() != nil {
		t.Fatalf("owner = %T, want the picker closed", m.host.owner())
	}
	if got := m.textarea.Value(); got != "audit the config loader" {
		t.Errorf("input = %q, want the deferred prompt back", got)
	}
	if len(stub.turnPrompts) != 0 {
		t.Errorf("a dismissed pick ran the turn: %v", stub.turnPrompts)
	}
}

func TestFSAllocationFetchWithNothingToPickReturnsTheDeferredPrompt(t *testing.T) {
	for name, msg := range map[string]tea.Msg{
		"an empty list": allocationsLoadedMsg{},
		"a fetch error": allocationsErrMsg{Err: errors.New("unreachable")},
	} {
		stub := &stubAgent{mode: "accept-edits"}
		u, _ := deferredTurnFS(t, stub, "audit the config loader").Update(msg)
		m := u.(FSModel)
		if m.host.owner() != nil {
			t.Fatalf("%s: owner = %T, want the picker closed", name, m.host.owner())
		}
		if got := m.textarea.Value(); got != "audit the config loader" {
			t.Errorf("%s: input = %q, want the deferred prompt back", name, got)
		}
		if len(stub.turnPrompts) != 0 {
			t.Errorf("%s ran the turn: %v", name, stub.turnPrompts)
		}
	}
}

func TestFSOrgModelPickReplacesTheModelPicker(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m.modelCatalog = []parallelworks.ModelEntry{{ID: "org:OpenAI/gpt-5"}}
	m = fsKey(t, submitFS(t, m, "/model"), tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*allocationPickerSurface](t, m)
	if len(m.host.stack) != 1 {
		t.Errorf("stack holds %d surfaces; the model picker should give way", len(m.host.stack))
	}
	if stub.setModel != "org:OpenAI/gpt-5" {
		t.Errorf("model = %q, want the org model set before its allocation", stub.setModel)
	}
}

func TestFSStartupWithoutAModelOpensTheModelPicker(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", emptyModel: true}})
	if p := requireSurface[*modelPickerSurface](t, m); p.loading() == "" || m.startup == nil {
		t.Errorf("the startup picker should fetch its list from Init: loading %q", p.loading())
	}
}

func TestFSLoadingPickerKeepsTheProgressBarRunning(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = submitFS(t, sizedFS(t, m, 80, 24), "/model")
	if got := m.View().ProgressBar.State; got != tea.ProgressBarIndeterminate {
		t.Errorf("loading progress bar = %v, want indeterminate", got)
	}
	u, _ := m.Update(modelsLoadedMsg{Models: []parallelworks.ModelEntry{{ID: "org:OpenAI/gpt-5"}}})
	if got := u.(FSModel).View().ProgressBar.State; got != tea.ProgressBarNone {
		t.Errorf("loaded progress bar = %v, want none", got)
	}
}

func TestFSModelPickerReusesCache(t *testing.T) {
	openai := "OpenAI"
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	u, _ := m.Update(modelsLoadedMsg{Models: []parallelworks.ModelEntry{{ID: "org:OpenAI/gpt-5", Provider: &openai}}})
	m = u.(FSModel)
	// Reopening lands straight in the cached list, with no fetch.
	m.textarea.SetValue("/model")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = u.(FSModel)
	p := requireSurface[*modelPickerSurface](t, m)
	if p.loading() != "" || cmd != nil {
		t.Fatalf("expected the list from the catalog, got loading %q and a command", p.loading())
	}
	if len(p.models) != 1 || p.models[0].ID != "org:OpenAI/gpt-5" {
		t.Fatalf("catalog not restored, got %v", p.models)
	}
}

func TestReauthClearsModelCache(t *testing.T) {
	postAuth := parallelworks.NewClient("http://post-auth")
	stub := &stubAgent{mode: "accept-edits", client: postAuth}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	u, _ := m.Update(modelsLoadedMsg{Models: []parallelworks.ModelEntry{{ID: "org:OpenAI/gpt-5"}}})
	m = u.(FSModel)
	if m.modelCatalog == nil {
		t.Fatal("modelCatalog not populated after fetch")
	}
	updated, _ := m.Update(authResultMsg{result: "Re-authenticated as user."})
	m = updated.(FSModel)
	if m.modelCatalog != nil {
		t.Fatal("modelCatalog should be cleared after re-authentication")
	}
}

// Regression: interruptTurn must clear the active session's snapshot (the event
// handlers guard on s.events) and reflect the interrupt onto running children,
// or late events leak back in and the spinner never stops.
func TestFSInterruptClearsSessionState(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any, 1)
	m.state = stateStreaming
	m.cur().events = ch
	m.cur().cancelTurn = func() {}
	root := m.sessions[0]
	root.events = ch
	root.cancelTurn = m.cur().cancelTurn
	child := &agentSession{id: "task-1", name: "child", taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	next, _ := m.interruptTurn()
	m = next.(FSModel)

	if root.events != nil {
		t.Error("root session events not cleared on interrupt")
	}
	if child.taskRunning {
		t.Error("child taskRunning not cleared on root interrupt")
	}
	if m.anyAgentRunning() {
		t.Error("anyAgentRunning still true after interrupt")
	}

	items := len(m.cur().items)
	next, _ = m.Update(agentStreamChunkMsg{Content: "stray", Session: rootSessionID})
	m = next.(FSModel)
	if len(m.cur().items) != items {
		t.Error("late chunk after interrupt mutated the transcript")
	}
	if m.state != stateReady {
		t.Errorf("state = %v, want ready after dropped late chunk", m.state)
	}
}

// Regression: `x` on a child's row must reach the ROOT agent's StopSubagent even
// while another session is the active view.
func TestFSStopSessionTargetsRoot(t *testing.T) {
	rootStub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootStub})
	m = sizedFS(t, m, 80, 24)
	childA := &agentSession{id: "task-1", name: "a", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	childB := &agentSession{id: "task-2", name: "b", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, childA, childB)
	m.sessionByID["task-1"] = childA
	m.sessionByID["task-2"] = childB
	m.switchSession(1)

	m.stopSession(2)

	if len(rootStub.stopped) != 1 || rootStub.stopped[0] != "task-2" {
		t.Errorf("root StopSubagent calls = %v, want [task-2]", rootStub.stopped)
	}
	if childB.taskRunning {
		t.Error("stopped child still marked running")
	}
}

// A session switch (/clear here, a picker resume below) must return to the
// update loop before the agent work runs: done inline it blocks rendering and
// every key — including the one that would quit — for as long as the old
// conversation's writers take to unwind.
func TestSessionSwitchRunsOffTheUpdateLoop(t *testing.T) {
	rootStub := &stubAgent{mode: "accept-edits", sessions: []SessionInfo{{Id: "saved-1", Preview: "old work"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootStub})
	m = sizedFS(t, m, 80, 24)

	next, cmd := m.submitMessage("/clear")
	m = next.(FSModel)
	if m.state != stateSwitchingSession {
		t.Fatalf("state after /clear = %v, want stateSwitchingSession", m.state)
	}
	if rootStub.clearedCount != 0 {
		t.Fatal("/clear ran on the update loop instead of the command goroutine")
	}
	m.relayout()
	if !strings.Contains(ansi.Strip(m.View().Content), "Switching session...") {
		t.Error("the switching state should render a progress line")
	}
	m = completeSessionSwitch(t, m, cmd)
	if m.state != stateReady {
		t.Fatalf("state after the clear completed = %v, want ready", m.state)
	}
	if rootStub.clearedCount != 1 {
		t.Errorf("ClearSubagents calls after completion = %d, want 1", rootStub.clearedCount)
	}

	next, cmd = m.resumeSelected(SessionInfo{Id: "saved-1"})
	m = next.(FSModel)
	if m.state != stateSwitchingSession {
		t.Fatalf("state after picking a session = %v, want stateSwitchingSession", m.state)
	}
	if rootStub.resumedSession != "" {
		t.Fatal("the resume ran on the update loop instead of the command goroutine")
	}
	m = completeSessionSwitch(t, m, cmd)
	if rootStub.resumedSession != "saved-1" {
		t.Fatalf("resumedSession after completion = %q, want saved-1", rootStub.resumedSession)
	}
	if m.state != stateReady || !m.textarea.Focused() {
		t.Errorf("completion should restore the composer (state=%v focused=%v)", m.state, m.textarea.Focused())
	}
}

// Regression: /clear must cancel a child's user-prompted turn (it runs on its
// own context, not the root turn's) and drop the agent-side child registry.
func TestFSClearCancelsChildTurns(t *testing.T) {
	rootStub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootStub})
	m = sizedFS(t, m, 80, 24)
	ctx, cancel := context.WithCancel(t.Context())
	child := &agentSession{id: "task-1", name: "c", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, cancelTurn: cancel, events: make(chan any, 1)}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	next, cmd := m.submitMessage("/clear")
	m = completeSessionSwitch(t, next.(FSModel), cmd)

	if ctx.Err() == nil {
		t.Error("/clear did not cancel the child's user-prompted turn")
	}
	if rootStub.clearedCount != 1 {
		t.Errorf("ClearSubagents calls = %d, want 1", rootStub.clearedCount)
	}
	if len(m.sessions) != 1 {
		t.Errorf("sessions after /clear = %d, want 1", len(m.sessions))
	}
}

// subagent_* events drive a live Task block in the root transcript: created on
// start (description sanitized), fed by actions, collapsed to Done at the end.
func TestFSSubagentEventsBuildLiveBlock(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-9": &stubAgent{mode: "accept-edits"}}}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any, 4)
	m.cur().events = ch
	m.cur().cancelTurn = func() {}
	m.sessions[0].events = ch

	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-9", Description: "scan\x1b[31m files", Session: rootSessionID, Chain: true})
	m = next.(FSModel)
	block := m.subBlocks["task-9"]
	if block == nil {
		t.Fatal("no live block created on subagent start")
	}
	if strings.ContainsRune(block.description, 0x1b) {
		t.Error("description not sanitized for the terminal")
	}
	if s := m.sessionByID["task-9"]; s == nil || !s.taskRunning {
		t.Fatal("child session not created running")
	}

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_action", ID: "task-9", Action: "ReadFile", Session: rootSessionID, Chain: true})
	m = next.(FSModel)
	if block.latestAction != "ReadFile" || len(block.actions) != 1 {
		t.Errorf("action not recorded on the block: %+v", block)
	}
	if block.done {
		t.Error("block done before subagent end")
	}

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-9", Summary: "2 tool uses", Session: rootSessionID, Chain: true})
	m = next.(FSModel)
	if !block.done || block.summary != "2 tool uses" {
		t.Errorf("block not finalized: %+v", block)
	}
	if m.sessionByID["task-9"].taskRunning {
		t.Error("child still marked running after end")
	}
}

// Each session keeps its own composer draft across switches.
func TestFSDraftFollowsSession(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "c", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	m.textarea.SetValue("root draft")
	m.switchSession(1)
	if got := m.textarea.Value(); got != "" {
		t.Errorf("child textarea = %q, want empty", got)
	}
	m.textarea.SetValue("child draft")
	m.switchSession(0)
	if got := m.textarea.Value(); got != "root draft" {
		t.Errorf("root draft lost: %q", got)
	}
	m.switchSession(1)
	if got := m.textarea.Value(); got != "child draft" {
		t.Errorf("child draft lost: %q", got)
	}
}

// A subagent's out-of-band confirm (Agent set) must show its dialog — naming the
// child — even when no turn channel is live.
func TestFSSubagentConfirmShowsOutOfBand(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-3", name: "audit", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-3"] = child

	resp := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Agent: "audit", Session: "task-3", Result: resp})
	m = next.(FSModel)

	select {
	case r := <-resp:
		t.Fatalf("out-of-band child confirm auto-answered: %+v", r)
	default:
	}
	if m.state != stateConfirm {
		t.Fatalf("state = %v, want confirm dialog", m.state)
	}
	if m.confirm.agent != "audit" {
		t.Errorf("confirmAgent = %q, want the child's name", m.confirm.agent)
	}
	if m.activeID() != rootSessionID {
		t.Errorf("active session = %q, want the view to stay put (no yank into the child)", m.activeID())
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "audit") {
		t.Error("confirm dialog does not name the subagent")
	}
}

// readNextAgentEvent must preserve a pre-stamped session on forwarded confirms.
func TestReadNextAgentEventPreservesConfirmSession(t *testing.T) {
	ch := make(chan any, 1)
	ch <- ConfirmRequestMsg{Command: "c", Session: "task-5", Agent: "a", Result: make(chan ConfirmResult, 1)}
	msg := readNextAgentEvent(ch, rootSessionID)()
	cm, ok := msg.(ConfirmRequestMsg)
	if !ok {
		t.Fatalf("got %T, want ConfirmRequestMsg", msg)
	}
	if cm.Session != "task-5" {
		t.Errorf("session = %q, want the pre-stamped task-5", cm.Session)
	}

	ch <- ConfirmRequestMsg{Command: "c", Result: make(chan ConfirmResult, 1)}
	cm = readNextAgentEvent(ch, rootSessionID)().(ConfirmRequestMsg)
	if cm.Session != rootSessionID {
		t.Errorf("unstamped confirm session = %q, want the channel's root", cm.Session)
	}
}

// Background subagent events arrive out-of-band via SubagentEventMsg with no
// turn channel at all; they must drive the same session lifecycle, and a root
// interrupt must not mark a background child as interrupted. On the transcript
// a detached child is a launch notice and, later, a finished line, never a block.
func TestFSBackgroundSubagentLifecycle(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-8": &stubAgent{mode: "accept-edits"}}}})
	m = sizedFS(t, m, 80, 24)

	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-8", Description: "long scan", Background: true})
	m = next.(FSModel)
	s := m.sessionByID["task-8"]
	if s == nil || !s.taskRunning || !s.background {
		t.Fatalf("background session not created running: %+v", s)
	}
	if m.subBlocks["task-8"] != nil {
		t.Fatal("background task wrongly got a transcript block")
	}
	launch := lastLaunchItem(m.sessions[0].items)
	if launch == nil || len(launch.rows) != 1 || launch.rows[0].description != "long scan" {
		t.Fatalf("no launch notice for the background task; transcript:\n%s", rootTranscriptText(m))
	}

	m.state = stateStreaming
	m.cur().cancelTurn = func() {}
	m.sessions[0].events = make(chan any, 1)
	next, _ = m.interruptTurn()
	m = next.(FSModel)
	if !s.taskRunning || s.activity == "interrupted" {
		t.Error("root interrupt wrongly stopped the background child")
	}

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_action", ID: "task-8", Action: "GrepSearch"})
	m = next.(FSModel)
	if s.activity != "GrepSearch" {
		t.Errorf("activity = %q", s.activity)
	}

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-8", Summary: "5 tool uses"})
	m = next.(FSModel)
	if s.taskRunning || !strings.HasPrefix(s.activity, "Done") {
		t.Error("background end not applied to the session")
	}
	if got := rootTranscriptText(m); !strings.Contains(got, `Agent "long scan" finished`) {
		t.Errorf("no finished line for the background task:\n%s", got)
	}
}

// lastLaunchItem finds the newest background-launch notice on a transcript.
func lastLaunchItem(items []transcriptItem) *subagentLaunchItem {
	for _, it := range slices.Backward(items) {
		if g, ok := it.(*subagentLaunchItem); ok {
			return g
		}
	}
	return nil
}

// rootTranscriptText renders the root session's items to plain text.
func rootTranscriptText(m FSModel) string {
	var lines []string
	for _, it := range m.sessions[0].items {
		lines = append(lines, it.render(80)...)
	}
	return ansi.Strip(strings.Join(lines, "\n"))
}

// Back-to-back background launches join one grouped notice; a launch after
// other transcript activity starts a new group.
func TestFSBackgroundLaunchGrouping(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{
		"task-1": &stubAgent{mode: "accept-edits"},
		"task-2": &stubAgent{mode: "accept-edits"},
		"task-3": &stubAgent{mode: "accept-edits"},
	}}})
	m = sizedFS(t, m, 80, 24)

	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan cmd", Background: true})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-2", Description: "scan pkg", Background: true})
	m = next.(FSModel)

	launch := lastLaunchItem(m.sessions[0].items)
	if launch == nil || len(launch.rows) != 2 {
		t.Fatalf("two spawns did not group:\n%s", rootTranscriptText(m))
	}
	got := ansi.Strip(strings.Join(launch.render(80), "\n"))
	if !strings.Contains(got, "2 background agents launched (↓ to manage)") ||
		!strings.Contains(got, "├ scan cmd") || !strings.Contains(got, "└ scan pkg") {
		t.Fatalf("grouped launch rendered as:\n%s", got)
	}

	m.appendToRoot(&noticeItem{text: "text between", style: dimStyle})
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-3", Description: "scan docs", Background: true})
	m = next.(FSModel)
	g := lastLaunchItem(m.sessions[0].items)
	if g == launch || len(g.rows) != 1 {
		t.Fatalf("a separated spawn joined the old group: %+v", g)
	}
	if got := ansi.Strip(strings.Join(g.render(80), "\n")); !strings.Contains(got, "1 background agent launched") {
		t.Fatalf("singular launch rendered as:\n%s", got)
	}
}

// Resuming a detached child announces the run again; background children have
// no block to reopen, so the record is a fresh launch row under its name.
func TestFSBackgroundResumeAnnouncesLaunch(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan repo", Background: true})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "2 tool uses"})
	m = next.(FSModel)

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "follow up on the scan", Background: true})
	m = next.(FSModel)
	items := m.sessions[0].items
	g, ok := items[len(items)-1].(*subagentLaunchItem)
	if !ok || len(g.rows) != 1 || g.rows[0].description != "scan repo" {
		t.Fatalf("resume not announced as a launch row:\n%s", rootTranscriptText(m))
	}
}

// A replayed transcript rebuilds a batch of detached Task calls as the grouped
// launch notice the live path drew, not as Task blocks frozen on the
// detachment text; a blocking Task still rebuilds as a block.
func TestReplayedBackgroundTasksRebuildLaunchGroup(t *testing.T) {
	built := buildTranscriptItems([]HistoryItem{
		{Kind: "user", Text: "map the repo"},
		{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"description":"scan cmd","prompt":"p"}`},
		{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"description":"scan pkg","prompt":"p"}`},
		{Kind: "tool_result", Text: "Started background subagent task-1 (scan cmd). Its result will be delivered to you when it completes."},
		{Kind: "tool_result", Text: "Started background subagent task-2 (scan pkg). Its result will be delivered to you when it completes."},
		{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"description":"inline check","prompt":"p"}`},
		{Kind: "tool_result", Text: "all clear\n\n(subagent_id: task-3 — pass it as task_id for follow-up work in the same context)"},
	}, "me:test/model", "bob", 80, "", nil)

	var launch *subagentLaunchItem
	blocks := 0
	for _, it := range built {
		switch v := it.(type) {
		case *subagentLaunchItem:
			if launch != nil {
				t.Fatal("one batch rebuilt as two launch groups")
			}
			launch = v
		case *subagentItem:
			blocks++
			if v.description != "inline check" {
				t.Fatalf("a detached Task rebuilt as a block: %+v", v)
			}
		}
	}
	if launch == nil || len(launch.rows) != 2 || launch.rows[0].description != "scan cmd" || launch.rows[1].description != "scan pkg" {
		t.Fatalf("launch group = %+v", launch)
	}
	if blocks != 1 {
		t.Fatalf("blocking Task blocks = %d, want 1", blocks)
	}
}

func TestFormatAgentDuration(t *testing.T) {
	tests := []struct {
		in   time.Duration
		want string
	}{
		{400 * time.Millisecond, "0s"},
		{42 * time.Second, "42s"},
		{179 * time.Second, "2m 59s"},
		{time.Hour + 4*time.Minute + 30*time.Second, "1h 4m"},
	}
	for _, tt := range tests {
		if got := formatAgentDuration(tt.in); got != tt.want {
			t.Errorf("formatAgentDuration(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestFSConfirmQueueSerializesConcurrentChildren(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	for _, id := range []string{"task-1", "task-2"} {
		child := &agentSession{id: id, name: "worker-" + id, agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
		m.sessions = append(m.sessions, child)
		m.sessionByID[id] = child
	}

	respA := make(chan ConfirmResult, 1)
	respB := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "make deploy-a", Reason: "shell", Agent: "worker-a", Session: "task-1", Result: respA})
	m = next.(FSModel)
	next, _ = m.Update(ConfirmRequestMsg{Command: "make deploy-b", Reason: "shell", Agent: "worker-b", Session: "task-2", Result: respB})
	m = next.(FSModel)

	if m.confirm.command != "make deploy-a" || m.confirm.agent != "worker-a" {
		t.Fatalf("dialog shows %q/%q, want the FIRST child's request kept on screen", m.confirm.command, m.confirm.agent)
	}
	if len(m.confirmQueue) != 1 {
		t.Fatalf("confirmQueue len = %d, want 1", len(m.confirmQueue))
	}
	select {
	case r := <-respA:
		t.Fatalf("first confirm auto-answered: %+v", r)
	case r := <-respB:
		t.Fatalf("queued confirm auto-answered: %+v", r)
	default:
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "1 more request") {
		t.Error("dialog does not surface the queued request count")
	}

	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // approve option 0 for A
	m = next.(FSModel)
	select {
	case r := <-respA:
		if !r.Allowed {
			t.Errorf("first confirm denied, want approved: %+v", r)
		}
	default:
		t.Fatal("approving did not answer the first confirm")
	}
	if m.state != stateConfirm || m.confirm.command != "make deploy-b" || m.confirm.agent != "worker-b" {
		t.Fatalf("after answering, dialog = %v %q/%q, want the queued child's request replayed", m.state, m.confirm.command, m.confirm.agent)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = next.(FSModel)
	select {
	case r := <-respB:
		if r.Allowed {
			t.Errorf("esc approved the second confirm: %+v", r)
		}
	default:
		t.Fatal("esc did not answer the replayed confirm")
	}
	if len(m.confirmQueue) != 0 {
		t.Errorf("confirmQueue not drained: %d left", len(m.confirmQueue))
	}
}

func TestFSConfirmQueueDeniedOnInterrupt(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "worker", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	respA := make(chan ConfirmResult, 1)
	respB := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "a", Reason: "shell", Agent: "worker", Session: "task-1", Result: respA})
	m = next.(FSModel)
	next, _ = m.Update(ConfirmRequestMsg{Command: "b", Reason: "shell", Agent: "worker", Session: "task-1", Result: respB})
	m = next.(FSModel)

	next, _ = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = next.(FSModel)
	for name, ch := range map[string]chan ConfirmResult{"shown": respA, "queued": respB} {
		select {
		case r := <-ch:
			if r.Allowed {
				t.Errorf("%s confirm approved on interrupt, want denied", name)
			}
		default:
			t.Errorf("%s confirm not failed closed on interrupt", name)
		}
	}
	if len(m.confirmQueue) != 0 {
		t.Errorf("confirmQueue survived interrupt: %d left", len(m.confirmQueue))
	}
}

func TestConfirmViewSanitizesHostileCommand(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "worker", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	resp := make(chan ConfirmResult, 1)
	hostile := "echo safe\x1b[2K\r && rm -rf ~\x07"
	next, _ := m.Update(ConfirmRequestMsg{Command: hostile, Reason: "shell\x1b[1A", Agent: "worker", Session: "task-1", Result: resp})
	m = next.(FSModel)

	for name, s := range map[string]string{"command": m.confirm.command, "reason": m.confirm.reason} {
		if strings.ContainsAny(s, "\x1b\r\x07") {
			t.Errorf("%s kept control characters: %q", name, s)
		}
	}
	if !strings.Contains(m.confirm.command, "rm -rf ~") {
		t.Errorf("sanitizing hid part of the command: %q", m.confirm.command)
	}
}

func TestFSResumeClearsSubagents(t *testing.T) {
	rootStub := &stubAgent{mode: "accept-edits", sessions: []SessionInfo{{Id: "saved-1", Preview: "old work"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootStub})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "worker", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.subBlocks["task-1"] = &subagentItem{description: "worker"}

	next, cmd := m.resumeSelected(SessionInfo{Id: "saved-1"})
	m = completeSessionSwitch(t, next.(FSModel), cmd)

	if rootStub.resumedSession != "saved-1" {
		t.Fatalf("resumedSession = %q, want saved-1 on the root agent", rootStub.resumedSession)
	}
	// The TUI collapses the switcher on a successful resume; the agent-side
	// clearing of the old children (and rehydration of the resumed session's)
	// is ResumeSession's own job, not a TUI call, so nothing clears here.
	if rootStub.clearedCount != 0 {
		t.Errorf("ClearSubagents calls = %d, want 0 (ResumeSession owns the agent-side clear)", rootStub.clearedCount)
	}
	if len(m.sessions) != 1 || m.active != 0 {
		t.Errorf("switcher = %d sessions active=%d, want root only", len(m.sessions), m.active)
	}
	if len(m.subBlocks) != 0 {
		t.Errorf("subBlocks survived resume: %d left", len(m.subBlocks))
	}
	if len(m.sessionByID) != 1 {
		t.Errorf("sessionByID survived resume: %d entries", len(m.sessionByID))
	}
}

// A resume refused by the claim (the session went live elsewhere in the window
// after the cheap CanResumeSession check) must leave the outgoing conversation
// untouched: its switcher children, subagent blocks, and draft all survive,
// because nothing is torn down until the claim holds.
func TestFSResumeRefusedLeavesConversationIntact(t *testing.T) {
	rootStub := &stubAgent{mode: "accept-edits", sessions: []SessionInfo{{Id: "saved-1", Preview: "old work"}}, resumeErr: errors.New("session is live in another process")}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootStub})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "worker", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.subBlocks["task-1"] = &subagentItem{description: "worker"}
	m.sessions[0].draft = "half-typed prompt"

	next, cmd := m.resumeSelected(SessionInfo{Id: "saved-1"})
	m = completeSessionSwitch(t, next.(FSModel), cmd)

	if rootStub.clearedCount != 0 || rootStub.stopAllCount != 0 {
		t.Errorf("a refused resume must not touch the agent's children (cleared=%d stopped=%d)", rootStub.clearedCount, rootStub.stopAllCount)
	}
	if _, ok := m.sessionByID["task-1"]; !ok || len(m.sessions) != 2 {
		t.Errorf("the running child must survive a refused resume: %d sessions", len(m.sessions))
	}
	if _, ok := m.subBlocks["task-1"]; !ok {
		t.Error("the child's subagent block must survive a refused resume")
	}
	if m.sessions[0].draft != "half-typed prompt" {
		t.Errorf("the draft must survive a refused resume, got %q", m.sessions[0].draft)
	}
	if m.state != stateReady {
		t.Errorf("state after a refused resume = %v, want ready", m.state)
	}
}

func TestFSResumeFromChildSessionRoutesToRoot(t *testing.T) {
	rootStub := &stubAgent{mode: "accept-edits", sessions: []SessionInfo{{Id: "saved-1", Preview: "old work"}}}
	childStub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootStub})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "worker", agent: childStub, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)
	if m.agent != AgentRunner(childStub) {
		t.Fatal("setup: child session should be active")
	}

	next, cmd := m.resumeSelected(SessionInfo{Id: "saved-1"})
	m = completeSessionSwitch(t, next.(FSModel), cmd)

	if childStub.resumedSession != "" {
		t.Fatalf("child adopted the saved session %q; it would append its transcript to that file", childStub.resumedSession)
	}
	if rootStub.resumedSession != "saved-1" {
		t.Fatalf("root resumedSession = %q, want saved-1", rootStub.resumedSession)
	}
	if m.agent != AgentRunner(rootStub) {
		t.Error("active agent after resume is not the root")
	}
}

func TestFSResumePopulatesRevivedChildren(t *testing.T) {
	childStub := &stubAgent{mode: "accept-edits"}
	rootStub := &stubAgent{
		mode:          "accept-edits",
		sessions:      []SessionInfo{{Id: "saved-1", Preview: "old work"}},
		subagentInfos: []SubagentInfo{{ID: "task-3", Description: "revived worker"}},
		subagentsByID: map[string]AgentRunner{"task-3": childStub},
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootStub})
	m = sizedFS(t, m, 80, 24)

	next, cmd := m.resumeSelected(SessionInfo{Id: "saved-1"})
	m = completeSessionSwitch(t, next.(FSModel), cmd)

	if len(m.sessions) != 2 || m.sessions[1].id != "task-3" {
		t.Fatalf("switcher sessions after resume = %d, want root + revived child", len(m.sessions))
	}
	if m.sessions[1].name != "revived worker" || m.sessions[1].taskRunning {
		t.Errorf("revived row = %q running=%v, want idle labeled row", m.sessions[1].name, m.sessions[1].taskRunning)
	}
	if m.sessionByID["task-3"] == nil {
		t.Error("revived child not switchable by id")
	}
}

func TestFSAutoWakeContinuesOnQueuedWork(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", pendingWork: true}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	next, cmd := m.Update(SubagentWorkQueuedMsg{})
	m = next.(FSModel)
	if cmd == nil {
		t.Fatal("queued work did not schedule the debounce timer")
	}
	next, cmd = m.Update(autoWakeMsg{gen: m.autoWakeGen})
	m = next.(FSModel)
	if m.sessions[0].cancelTurn == nil || m.state != stateStreaming {
		t.Fatalf("continuation turn not started: cancel=%v state=%v", m.sessions[0].cancelTurn, m.state)
	}
	execCmds(cmd)
	if len(stub.turnPrompts) != 1 || stub.turnPrompts[0] != "" {
		t.Errorf("continuation prompts = %v, want one empty prompt", stub.turnPrompts)
	}
}

func TestFSAutoWakeSuppressedAndCoalesced(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", pendingWork: true}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	next, _ := m.Update(SubagentWorkQueuedMsg{})
	m = next.(FSModel)
	next, _ = m.Update(SubagentWorkQueuedMsg{})
	m = next.(FSModel)

	next, _ = m.Update(autoWakeMsg{gen: m.autoWakeGen - 1})
	m = next.(FSModel)
	if m.sessions[0].cancelTurn != nil {
		t.Fatal("stale debounce generation fired")
	}

	m.textarea.SetValue("half-typed prompt")
	next, _ = m.Update(autoWakeMsg{gen: m.autoWakeGen})
	m = next.(FSModel)
	if m.sessions[0].cancelTurn != nil {
		t.Fatal("wake fired over the user's draft")
	}
	m.textarea.SetValue("")

	stub.pendingWork = false
	next, _ = m.Update(autoWakeMsg{gen: m.autoWakeGen})
	m = next.(FSModel)
	if m.sessions[0].cancelTurn != nil {
		t.Fatal("wake fired with nothing pending")
	}

	stub.pendingWork = true
	next, _ = m.Update(autoWakeMsg{gen: m.autoWakeGen})
	m = next.(FSModel)
	if m.sessions[0].cancelTurn == nil {
		t.Fatal("eligible wake did not fire")
	}
}

func TestSettingsMenuSubagentRows(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subConcurrency: 10, subDepth: 1}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 30)
	m.enterSettings()

	rows := m.filteredSettings()
	byLabel := map[string]settingRow{}
	for _, r := range rows {
		byLabel[r.label] = r
	}
	if r, ok := byLabel["Subagents"]; !ok || r.value != "on" {
		t.Fatalf("Subagents row = %+v, want on", r)
	}
	if r, ok := byLabel["Subagent concurrency"]; !ok || r.value != "10" {
		t.Fatalf("concurrency row = %+v, want 10", r)
	}
	if r, ok := byLabel["Subagent nesting depth"]; !ok || r.value != "1" {
		t.Fatalf("depth row = %+v, want 1", r)
	}

	m.settingsActivate(t.Context(), byLabel["Subagents"])
	if !stub.subDisabled {
		t.Error("toggling the Subagents row did not disable subagents")
	}

	// Numeric rows open a type-in box: digits accumulate, enter applies.
	m.settingsActivate(t.Context(), byLabel["Subagent concurrency"])
	if m.settingsEditRow != rowNumberSubagentConcurrency || m.settingsEdit.Value() != "" {
		t.Fatalf("edit box not opened empty: row=%v value=%q", m.settingsEditRow, m.settingsEdit.Value())
	}
	for _, r := range "12" {
		next, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = next.(FSModel)
	}
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	if stub.subConcurrency != 12 {
		t.Errorf("typed concurrency = %d, want 12", stub.subConcurrency)
	}
	if m.settingsEditRow != 0 {
		t.Error("edit box still open after apply")
	}

	// Esc cancels without applying; empty enter keeps the current value.
	m.settingsActivate(t.Context(), byLabel["Subagent nesting depth"])
	next, _ = m.Update(tea.KeyPressMsg{Code: '9', Text: "9"})
	m = next.(FSModel)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = next.(FSModel)
	if stub.subDepth != 1 || m.settingsEditRow != 0 {
		t.Errorf("esc applied a value: depth=%d editing=%v", stub.subDepth, m.settingsEditRow)
	}
	m.settingsActivate(t.Context(), byLabel["Subagent nesting depth"])
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	if stub.subDepth != 1 {
		t.Errorf("empty apply changed depth to %d, want unchanged 1", stub.subDepth)
	}

	// Session retention is a numeric row too, persisted through the agent;
	// the sweep is off by default.
	if r, ok := byLabel["Session retention"]; !ok || r.value != "off" {
		t.Fatalf("retention row = %+v, want off by default", r)
	}
	m.settingsActivate(t.Context(), byLabel["Session retention"])
	for _, r := range "45" {
		next, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = next.(FSModel)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	if stub.retentionDays != 45 {
		t.Errorf("typed retention = %d, want 45", stub.retentionDays)
	}

	// Typing 0 turns the sweep back off.
	m.settingsActivate(t.Context(), byLabel["Session retention"])
	next, _ = m.Update(tea.KeyPressMsg{Code: '0', Text: "0"})
	m = next.(FSModel)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	if stub.retentionDays != 0 {
		t.Errorf("typing 0 should turn retention off, got %d", stub.retentionDays)
	}
}

func TestSettingsMenuAutoCompactWindowRow(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 30)
	m.enterSettings()

	autoCompactRow := func() settingRow {
		for _, r := range m.filteredSettings() {
			if r.label == "Auto-compact window" {
				return r
			}
		}
		t.Fatal("no Auto-compact window row")
		return settingRow{}
	}
	if r := autoCompactRow(); r.value != "auto" {
		t.Fatalf("auto-compact row = %+v, want auto by default", r)
	}

	// Token counts need more digits than the other numeric rows allow.
	m.settingsActivate(t.Context(), autoCompactRow())
	for _, r := range "1048576" {
		next, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = next.(FSModel)
	}
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	if stub.autoCompactWin != 1_048_576 {
		t.Errorf("typed window = %d, want 1048576", stub.autoCompactWin)
	}
	if r := autoCompactRow(); r.value != "1048576" {
		t.Errorf("auto-compact row after edit = %+v, want 1048576", r)
	}

	// Typing 0 restores the model's own window.
	m.settingsActivate(t.Context(), autoCompactRow())
	next, _ = m.Update(tea.KeyPressMsg{Code: '0', Text: "0"})
	m = next.(FSModel)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	if stub.autoCompactWin != 0 {
		t.Errorf("typing 0 should restore auto, got %d", stub.autoCompactWin)
	}
	if r := autoCompactRow(); r.value != "auto" {
		t.Errorf("auto-compact row after reset = %+v, want auto", r)
	}
}

func TestFSInitialPromptAutoSubmits(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub, InitialPrompt: "start by listing files"})
	m = sizedFS(t, m, 80, 24)

	next, cmd := m.Update(initialPromptMsg{})
	m = next.(FSModel)
	execCmds(cmd)
	if len(stub.turnPrompts) != 1 || stub.turnPrompts[0] != "start by listing files" {
		t.Fatalf("initial prompt not submitted: %v", stub.turnPrompts)
	}
	if m.initialPrompt != "" {
		t.Error("initial prompt should be consumed")
	}

	// Startup landing in a picker queues the prompt instead.
	m2 := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", emptyModel: true}, InitialPrompt: "queued start"})
	m2 = sizedFS(t, m2, 80, 24)
	next2, _ := m2.Update(initialPromptMsg{})
	m2 = next2.(FSModel)
	if len(m2.cur().queued) != 1 || m2.cur().queued[0] != "queued start" {
		t.Fatalf("picker startup should queue the prompt: %v", m2.cur().queued)
	}
}

func TestFSSubagentColorFlowsToRowsAndBlocks(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m.applySubagentStart("task-1", "scout run", false, "cyan", "scout")
	if m.sessionByID["task-1"].color != "cyan" || m.subBlocks["task-1"].color != "cyan" {
		t.Errorf("color not stored: session=%q block=%q", m.sessionByID["task-1"].color, m.subBlocks["task-1"].color)
	}
	// Every auto-assignable name must render, or a child would silently lose
	// its color.
	for _, name := range AgentColorNames {
		if _, ok := agentColorStyle(name); !ok {
			t.Errorf("AgentColorNames entry %q has no color code", name)
		}
	}
	if _, ok := agentColorStyle("mauve"); ok {
		t.Error("unknown colors must fall back to default styling")
	}
}

// Selecting an agent with Enter must keep the caret in the list: an instinctive
// ↑ right after should move the caret, never recall input history into the box.
func TestFSSwitcherCaretSurvivesEnter(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", history: []string{"previous prompt"}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	up := tea.KeyPressMsg{Code: tea.KeyUp}
	down := tea.KeyPressMsg{Code: tea.KeyDown}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}

	press(down) // into the list, caret on the active (main) row
	if !m.inAgentList || m.switcherCursor != 0 {
		t.Fatalf("↓ did not enter the list at the active row (in=%v cursor=%d)", m.inAgentList, m.switcherCursor)
	}
	press(down)
	press(enter)
	if m.active != 1 || !m.inAgentList || m.switcherCursor != 1 {
		t.Fatalf("enter: active=%d in=%v cursor=%d, want caret kept on the selected child", m.active, m.inAgentList, m.switcherCursor)
	}
	press(up)
	if !m.inAgentList || m.switcherCursor != 0 {
		t.Fatalf("↑ after enter: in=%v cursor=%d, want caret moved up the list", m.inAgentList, m.switcherCursor)
	}
	if got := m.textarea.Value(); got != "" {
		t.Fatalf("↑ after enter recalled history into the input: %q", got)
	}
	press(up) // past the top row → back to the input
	if m.inAgentList {
		t.Fatal("↑ past the top row did not return to the input")
	}
}

// Entering the list from a child window starts the caret on that child's row.
func TestFSSwitcherEntersAtActiveRow(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)

	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = next.(FSModel)
	if !m.inAgentList || m.switcherCursor != 1 {
		t.Fatalf("in=%v cursor=%d, want the caret on the viewed child's row", m.inAgentList, m.switcherCursor)
	}
}

// Answering a background child's out-of-band confirm must return the viewed
// window to the composer: there is no turn event chain behind it, so restoring
// the tool-exec spinner would leave "working" on screen forever.
func TestFSOutOfBandConfirmResolveEndsSpinner(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-3", name: "audit", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-3"] = child

	resp := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "find . | wc -l", Reason: "shell", Agent: "audit", Session: "task-3", Result: resp})
	m = next.(FSModel)
	if m.state != stateConfirm || m.activeID() != rootSessionID {
		t.Fatalf("confirm not shown in place: state=%v active=%q", m.state, m.activeID())
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // approve
	m = next.(FSModel)
	if r := <-resp; !r.Allowed {
		t.Fatal("approve did not allow the command")
	}
	if m.state != stateReady {
		t.Fatalf("state = %v after out-of-band approve, want ready (stuck spinner regression)", m.state)
	}

	// Denying an out-of-band confirm returns to the composer the same way.
	respDeny := make(chan ConfirmResult, 1)
	next, _ = m.Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Agent: "audit", Session: "task-3", Result: respDeny})
	m = next.(FSModel)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(FSModel)
	if r := <-respDeny; r.Allowed {
		t.Fatal("esc did not deny the out-of-band confirm")
	}
	if m.state != stateReady {
		t.Fatalf("state = %v after out-of-band deny, want ready", m.state)
	}

	// The same prompt during a live turn still returns to the running turn.
	m.cur().events = make(chan any, 1)
	resp2 := make(chan ConfirmResult, 1)
	m.confirm.ch = resp2
	m.state = stateConfirm
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape}) // deny
	m = next.(FSModel)
	if r := <-resp2; r.Allowed {
		t.Fatal("esc did not deny")
	}
	if m.state != stateToolExec {
		t.Fatalf("state = %v after in-band deny, want the live turn's tool-exec", m.state)
	}
}

// A wake that cannot run yet (modal open over the root's window) must re-arm
// and fire once the blocker clears, not drop the queued result forever.
func TestFSAutoWakeRearmsInsteadOfDropping(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", pendingWork: true}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	m.state = stateConfirm
	next, cmd := m.Update(autoWakeMsg{gen: m.autoWakeGen})
	m = next.(FSModel)
	if m.sessions[0].cancelTurn != nil {
		t.Fatal("continuation started over an open modal")
	}
	if cmd == nil {
		t.Fatal("blocked wake did not re-arm")
	}

	m.state = stateReady
	next, _ = m.Update(autoWakeMsg{gen: m.autoWakeGen})
	m = next.(FSModel)
	if m.sessions[0].cancelTurn == nil {
		t.Fatal("wake did not fire after the modal closed")
	}
}

// Viewing a child must not block the root continuation: it runs as a background
// root turn while the child window stays exactly as the user left it. Only a
// draft typed into the ROOT composer defers it.
func TestFSAutoWakeFiresWhileViewingChild(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", pendingWork: true}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)

	m.textarea.SetValue("half-typed note to the child")
	next, _ := m.Update(autoWakeMsg{gen: m.autoWakeGen})
	m = next.(FSModel)
	root := m.sessions[0]
	if root.cancelTurn == nil || root.state != stateStreaming || root.activity != "continuing on subagent results" {
		t.Fatalf("background continuation not started while viewing child: cancel=%v state=%v activity=%q", root.cancelTurn, root.state, root.activity)
	}
	if m.activeID() != "task-1" || m.state != stateReady {
		t.Fatalf("child view disturbed: active=%q state=%v", m.activeID(), m.state)
	}

	// A draft on the root composer defers the wake until it clears.
	root.cancelTurn = nil
	root.state = stateReady
	root.draft = "root draft in progress"
	next, cmd := m.Update(autoWakeMsg{gen: m.autoWakeGen})
	m = next.(FSModel)
	if m.sessions[0].cancelTurn != nil {
		t.Fatal("wake fired over the root's saved draft")
	}
	if cmd == nil {
		t.Fatal("root-draft-blocked wake did not re-arm")
	}
}

// A queued continuation must not start a root turn while a session switch is in
// flight — even when a child window is active, the case the guard once missed:
// the switch mutates the root agent's session on a background goroutine, and a
// turn started here would race it onto an abandoned transcript.
func TestFSAutoWakeBlockedDuringSessionSwitch(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", pendingWork: true}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)

	m.state = stateSwitchingSession
	next, cmd := m.Update(autoWakeMsg{gen: m.autoWakeGen})
	m = next.(FSModel)
	if m.sessions[0].cancelTurn != nil {
		t.Fatal("continuation started during a session switch")
	}
	if cmd == nil {
		t.Fatal("switch-blocked wake did not re-arm")
	}

	// Once the switch completes and the state returns to ready, the re-armed wake
	// fires.
	m.state = stateReady
	next, _ = m.Update(autoWakeMsg{gen: m.autoWakeGen})
	m = next.(FSModel)
	if m.sessions[0].cancelTurn == nil {
		t.Fatal("wake did not fire after the switch completed")
	}
}

// Resuming while the root turn streams must cancel that turn so the background
// ResumeSession's WaitForTurn returns instead of wedging on the whole turn.
func TestFSResumeCancelsStreamingRootTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	cancelled := false
	m.sessions[0].cancelTurn = func() { cancelled = true }
	m.sessions[0].events = make(chan any, 1)
	m.state = stateStreaming

	next, _ := m.resumeSelected(SessionInfo{Id: "20240101-000000-abcd"})
	m = next.(FSModel)
	if !cancelled {
		t.Fatal("resuming did not cancel the outgoing root turn")
	}
	if m.state != stateSwitchingSession {
		t.Fatalf("state = %v, want stateSwitchingSession", m.state)
	}
	if m.sessions[0].cancelTurn != nil {
		t.Fatal("the cancelled turn's cancelTurn should be cleared")
	}
}

// A turn that ends with no text while children are still working reads as
// waiting, not as a model failure.
func TestFSTurnDoneEmptyNoticeWhileChildWorks(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true, background: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	events := make(chan any, 1)
	m.cur().events = events
	m.sessions[0].events = events
	m.state = stateStreaming
	m.sessions[0].producedText = false
	next, _ := m.Update(agentTurnDoneMsg{Session: rootSessionID, Iterations: 2})
	m = next.(FSModel)

	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "Waiting for 1 background agent to finish") {
		t.Error("empty turn with a running child does not read as waiting")
	}
	if strings.Contains(view, "empty response from model") {
		t.Error("empty turn with a running child still blames the model")
	}
}

// A child transcript labels the main session's messages "main"; only messages
// the human typed render as "you".
func TestFSUserItemFromMainHeader(t *testing.T) {
	items := buildTranscriptItems([]HistoryItem{
		{Kind: "user", Text: "count the files", FromMain: true},
		{Kind: "user", Text: "typed directly"},
	}, "m", "", 80, "", nil)
	if len(items) != 2 {
		t.Fatalf("got %d items", len(items))
	}
	first := strings.Join(items[0].render(80), "\n")
	second := strings.Join(items[1].render(80), "\n")
	if !strings.Contains(ansi.Strip(first), "main") || strings.Contains(ansi.Strip(first), "you") {
		t.Errorf("main-authored message rendered %q, want a main header", ansi.Strip(first))
	}
	if !strings.Contains(ansi.Strip(second), "you") {
		t.Errorf("user message rendered %q, want a you header", ansi.Strip(second))
	}
}

// A confirm from a session the user is not viewing shows in place, labeled with
// the owning agent's name — the view is never yanked into another session.
// ctrl+x (stop all) must finalize every session's streaming item and drop every
// queue, viewed or not — a non-viewed root left mid-prose would otherwise splice
// its next reply onto the interrupted message and auto-submit a stranded queue.
func TestStopAllSessionsFinalizesAndClearsNonViewed(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	root := m.sessions[0]
	root.streaming = &assistantItem{model: "m", streaming: true, raw: "half-written"}
	root.items = append(root.items, root.streaming)
	root.queued = []string{"foo"}
	root.events = make(chan any)

	child := &agentSession{id: "task-1", name: "A", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1) // view the child; root is now the non-viewed session

	m.stopAllSessions(true)

	if root.streaming != nil {
		t.Error("ctrl+x left the non-viewed root's streaming item open (its next reply would splice in)")
	}
	if len(root.queued) != 0 {
		t.Errorf("ctrl+x left the root's queue armed (it would auto-submit later): %v", root.queued)
	}
}

// ctrl+c on a root-owned permission dialog shown over a child window must stop
// the ROOT (the asker), never cancel the viewed child's turn or discard its
// queue.
func TestConfirmCtrlCStopsOwnerNotViewed(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}})
	m = sizedFS(t, m, 80, 24)
	rootCanceled, childCanceled := false, false
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	child.events = make(chan any, 1)
	child.cancelTurn = func() { childCanceled = true }
	child.queued = []string{"keep me"}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1) // view the child
	root := m.sessions[0]
	root.events = make(chan any, 1)
	root.cancelTurn = func() { rootCanceled = true }

	resp := make(chan ConfirmResult, 1)
	m.state = stateConfirm
	m.confirm.ch = resp
	m.confirm.session = rootSessionID // the root's own turn owns this prompt

	u, _ := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = u.(FSModel)

	if !rootCanceled {
		t.Error("ctrl+c on a root-owned confirm did not stop the root turn")
	}
	if childCanceled {
		t.Error("ctrl+c on a root-owned confirm cancelled the viewed child")
	}
	if len(child.queued) != 1 {
		t.Errorf("the viewed child's queue was discarded: %v", child.queued)
	}
}

func TestFSBackgroundSessionConfirmLabeledInPlace(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)
	m.sessions[0].events = make(chan any, 1) // root turn runs in the background

	resp := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "make deploy", Reason: "shell", Session: rootSessionID, Result: resp})
	m = next.(FSModel)
	if m.state != stateConfirm || m.activeID() != "task-1" {
		t.Fatalf("state=%v active=%q, want the dialog in place over the child view", m.state, m.activeID())
	}
	if m.confirm.agent != "main" {
		t.Errorf("confirmAgent = %q, want the owning session's name", m.confirm.agent)
	}
}

// The moment a child's report enters the main conversation must be visible in
// the root transcript, whichever session the user is viewing.
func TestFSSubagentDeliveredNoticeAppendsToRoot(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_delivered", ID: "task-1", Description: "probe", Summary: "438 Go files"})
	m = next.(FSModel)
	var found bool
	for _, it := range m.cur().items {
		if n, ok := it.(*noticeItem); ok && strings.Contains(ansi.Strip(n.text), "probe reported back: 438 Go files") {
			found = true
		}
	}
	if !found {
		t.Error("delivery notice missing from the viewed root transcript")
	}

	child := &agentSession{id: "task-2", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-2"] = child
	m.switchSession(1)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_delivered", ID: "task-2", Description: "child", Summary: "hit a blocker", Interim: true})
	m = next.(FSModel)
	found = false
	for _, it := range m.sessions[0].items {
		if n, ok := it.(*noticeItem); ok && strings.Contains(ansi.Strip(n.text), "message from child: hit a blocker") {
			found = true
		}
	}
	if !found {
		t.Error("interim delivery notice missing from the root snapshot while viewing the child")
	}
}

// A running task block's inline spinner must animate with the ticker, not stay
// frozen at the frame captured by its last action event.
func TestFSSpinnerTickAnimatesRunningBlocks(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	block := m.subBlocks["task-1"]
	block.spinnerFrame = "STALE"

	next, _ = m.Update(m.spinner.Tick())
	m = next.(FSModel)
	if m.subBlocks["task-1"].spinnerFrame == "STALE" {
		t.Error("running block spinner frame not refreshed by the ticker")
	}

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)
	m.subBlocks["task-1"].spinnerFrame = "FINAL"
	next, _ = m.Update(m.spinner.Tick())
	m = next.(FSModel)
	if f := m.subBlocks["task-1"].spinnerFrame; f != "FINAL" {
		t.Errorf("done block frame churned to %q, want untouched", f)
	}
}

// The composer cursor tracks focus around the agent list: hidden while the
// caret browses agents (including after Enter selects one), visible again the
// moment any exit path returns to the input.
func TestFSAgentListFocusFollowsCursor(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	up := tea.KeyPressMsg{Code: tea.KeyUp}
	down := tea.KeyPressMsg{Code: tea.KeyDown}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	esc := tea.KeyPressMsg{Code: tea.KeyEscape}

	press(down)
	if !m.inAgentList || m.textarea.Focused() {
		t.Fatalf("in list: focused=%v, want the composer cursor hidden", m.textarea.Focused())
	}
	press(up) // past the top row → input
	if m.inAgentList || !m.textarea.Focused() {
		t.Fatalf("↑ exit: in=%v focused=%v, want the cursor back", m.inAgentList, m.textarea.Focused())
	}

	press(down)
	press(esc)
	if m.inAgentList || !m.textarea.Focused() {
		t.Fatalf("esc exit: in=%v focused=%v, want the cursor back", m.inAgentList, m.textarea.Focused())
	}

	press(down)
	press(down)
	press(enter) // view the child; the caret stays in the list
	if !m.inAgentList || m.textarea.Focused() {
		t.Fatalf("after enter: in=%v focused=%v, want the cursor still hidden", m.inAgentList, m.textarea.Focused())
	}
	press(tea.KeyPressMsg{Code: 'h', Text: "h"}) // typing falls through to the input
	if m.inAgentList || !m.textarea.Focused() {
		t.Fatalf("typing exit: in=%v focused=%v, want the cursor back", m.inAgentList, m.textarea.Focused())
	}
	if got := m.textarea.Value(); got != "h" {
		t.Fatalf("typed rune lost on the way out of the list: %q", got)
	}
}

// Transcript headers and permission decisions carry the authenticated username:
// prompts echo as the person, earlier "you" headers re-stamp once the name
// loads, and approvals say who approved what for which agent.
func TestFSUsernameIdentity(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", username: "bob"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = append(m.cur().items, &userItem{text: "typed before the name loaded"})

	next, _ := m.Update(usernameLoadedMsg{name: "bob"})
	m = next.(FSModel)
	if u := m.cur().items[len(m.cur().items)-1].(*userItem); u.who != "bob" {
		t.Errorf("pre-load item header = %q, want re-stamped username", u.who)
	}

	child := &agentSession{id: "task-3", name: "audit", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true, color: "blue"}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-3"] = child
	resp := make(chan ConfirmResult, 1)
	next, _ = m.Update(ConfirmRequestMsg{Command: "find . | wc -l", Reason: "shell", Agent: "audit", Session: "task-3", Result: resp})
	m = next.(FSModel)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	<-resp
	var decision string
	for _, it := range m.cur().items {
		if n, ok := it.(*noticeItem); ok && strings.Contains(ansi.Strip(n.text), "approved") {
			decision = n.text
		}
	}
	got := ansi.Strip(decision)
	if !strings.Contains(got, "✓ bob approved for audit") {
		t.Errorf("decision notice = %q, want the verdict line", got)
	}
	if !strings.Contains(got, "⎿ find . | wc -l") {
		t.Errorf("decision notice = %q, want the command on a connected line", got)
	}
	blueAudit, _ := agentColorStyle("blue")
	if !strings.Contains(decision, blueAudit.Render("audit")) {
		t.Errorf("decision notice %q does not render the agent name in its color", decision)
	}
	if !strings.Contains(decision, successStyle.Render("✓")) {
		t.Errorf("decision notice %q does not carry a green check mark", decision)
	}
	if strings.Contains(decision, successStyle.Render("bob approved")) {
		t.Errorf("decision body is styled green, want normal text: %q", decision)
	}
	if !strings.Contains(decision, dimStyle.Render(clip("find . | wc -l", 70))) {
		t.Errorf("command line is not dimmed: %q", decision)
	}
}

// A continuation adds no notice of its own — the "↳ … reported back" delivery
// line is the single marker, so results are never double-reported.
func TestFSContinuationAddsNoDuplicateNotice(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", pendingWork: true}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	next, _ := m.Update(autoWakeMsg{gen: m.autoWakeGen})
	m = next.(FSModel)
	if m.sessions[0].cancelTurn == nil {
		t.Fatal("continuation did not start")
	}
	for _, it := range m.cur().items {
		if n, ok := it.(*noticeItem); ok && strings.Contains(ansi.Strip(n.text), "continuing") {
			t.Fatalf("continuation added a notice %q; the delivery line is the only marker", ansi.Strip(n.text))
		}
	}
}

// ctrl+x in the agent list stops everything AND clears the agent list: the
// children stay registered for task_id follow-ups, but their rows go away
// instead of hanging around interrupted forever.
func TestFSCtrlXStopsBackgroundChildren(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "long scan", Background: true})
	m = next.(FSModel)

	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	press(tea.KeyPressMsg{Code: tea.KeyDown})
	if !m.inAgentList {
		t.Fatal("↓ did not enter the agent list")
	}
	press(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	if stub.stopAllCount != 1 {
		t.Fatalf("StopAllSubagents calls = %d, want 1", stub.stopAllCount)
	}
	if len(m.sessions) != 1 || m.sessionByID["task-1"] != nil {
		t.Fatalf("ctrl+x left %d sessions; want the child row cleared", len(m.sessions))
	}
	if got := rootTranscriptText(m); !strings.Contains(got, `Agent "long scan" interrupted`) {
		t.Fatalf("no interrupted line for the background child after stop-all:\n%s", got)
	}
	if m.inAgentList {
		t.Fatal("ctrl+x did not return to the input")
	}
}

func TestFSSubagentFailureUsesFailedLabels(t *testing.T) {
	stub := &stubAgent{
		mode:          "accept-edits",
		subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}},
	}
	m := NewFullscreenModel(Config{Agent: stub})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "audit", Background: true})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "provider overloaded", IsError: true})
	m = next.(FSModel)

	if got := m.sessionByID["task-1"].activity; got != "Failed (provider overloaded)" {
		t.Fatalf("failed child activity = %q", got)
	}
	rendered := rootTranscriptText(m)
	if !strings.Contains(rendered, `Agent "audit" failed`) || strings.Contains(rendered, `Agent "audit" finished`) {
		t.Fatalf("failed task rendered as:\n%s", rendered)
	}
	if sw := m.switcherView(); !strings.Contains(sw, errorStyle.Render("  Failed (provider overloaded)")) {
		t.Fatalf("switcher row does not use error style for the failure:\n%q", sw)
	}
	if n := failureNotices(m.sessionByID["task-1"]); n != 1 {
		t.Fatalf("failure notices on the child transcript = %d, want 1", n)
	}
	// Entering the child reseeds its transcript from history; the failure notice
	// is local-only and must survive, or the child's view shows a task that just
	// stops with no explanation.
	m.switchSession(1)
	if m.activeID() != "task-1" {
		t.Fatalf("switched to %q, want task-1", m.activeID())
	}
	if n := failureNotices(m.cur()); n != 1 {
		t.Fatalf("failure notices after entering the child = %d, want 1", n)
	}
	m.switchSession(0)

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "audit", Background: true})
	m = next.(FSModel)
	if s := m.sessionByID["task-1"]; s.failed {
		t.Fatal("rerun did not clear the failed mark; the new run's activity would render in error style")
	}
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "2 tool uses"})
	m = next.(FSModel)
	if sw := m.switcherView(); strings.Contains(sw, errorStyle.Render("  Done (2 tool uses)")) {
		t.Fatalf("successful rerun still painted in error style:\n%q", sw)
	}
	if n := failureNotices(m.sessionByID["task-1"]); n != 1 {
		t.Fatalf("failure notices after a successful rerun = %d, want the original 1", n)
	}
}

func failureNotices(s *agentSession) int {
	count := 0
	for _, it := range s.items {
		if n, ok := it.(*noticeItem); ok && strings.HasPrefix(n.text, "Task failed: ") {
			count++
		}
	}
	return count
}

// x on a finished child dismisses its row (it must not relabel a Done agent
// "interrupted"); the child stays registered for task_id follow-ups and its
// row returns if it runs again. x on a running child still stops it in place.
func TestFSStopKeyDismissesFinishedChild(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "2 tool uses"})
	m = next.(FSModel)

	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	press(tea.KeyPressMsg{Code: tea.KeyDown}) // into the list
	press(tea.KeyPressMsg{Code: tea.KeyDown}) // onto the done child
	press(tea.KeyPressMsg{Code: 'x', Text: "x"})

	if len(m.sessions) != 1 || m.sessionByID["task-1"] != nil {
		t.Fatalf("done child not dismissed: %d sessions", len(m.sessions))
	}
	if len(stub.stopped) != 0 {
		t.Errorf("dismiss wrongly called StopSubagent: %v", stub.stopped)
	}
	if m.inAgentList {
		t.Error("list still focused with only the root row left")
	}
	if got := rootTranscriptText(m); !strings.Contains(got, `Agent "scan" finished`) || strings.Contains(got, "interrupted") {
		t.Errorf("dismiss altered the done transcript record:\n%s", got)
	}

	// The same id running again gets its row back.
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = next.(FSModel)
	if m.sessionByID["task-1"] == nil {
		t.Fatal("rerun did not recreate the dismissed row")
	}

	// Running child: x stops, row stays.
	press(tea.KeyPressMsg{Code: tea.KeyDown})
	press(tea.KeyPressMsg{Code: tea.KeyDown})
	press(tea.KeyPressMsg{Code: 'x', Text: "x"})
	s := m.sessionByID["task-1"]
	if s == nil || s.activity != "interrupted" || len(stub.stopped) != 1 {
		t.Fatalf("running child not stopped in place: %+v stopped=%v", s, stub.stopped)
	}
}

// Dismissing the child being viewed returns the window to the root first.
func TestFSDismissViewedChildReturnsToRoot(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)
	m.switchSession(1)

	m.stopSession(1)
	if m.activeID() != rootSessionID || len(m.sessions) != 1 {
		t.Fatalf("active=%q sessions=%d, want back on root with the row gone", m.activeID(), len(m.sessions))
	}
}

// idleChildrenFS builds a root with n finished background children, "scout 1..n".
func idleChildrenFS(t *testing.T, n int) FSModel {
	t.Helper()
	subs := map[string]AgentRunner{}
	for i := 1; i <= n; i++ {
		subs[fmt.Sprintf("task-%d", i)] = &stubAgent{mode: "accept-edits"}
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: subs}})
	m = sizedFS(t, m, 80, 24)
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("task-%d", i)
		next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: id, Description: fmt.Sprintf("scout %d", i), Background: true})
		m = next.(FSModel)
		next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: id, Summary: "2 tool uses"})
		m = next.(FSModel)
	}
	return m
}

func fireEvict(t *testing.T, m FSModel) FSModel {
	t.Helper()
	next, _ := m.Update(idleEvictMsg{gen: m.idleEvictGen})
	return next.(FSModel)
}

func switcherText(m FSModel) string { return ansi.Strip(m.switcherView()) }

// caretToSummaryRow enters the agent list and walks the caret onto the idle
// summary row. The walk is bounded because ↓ clamps at the last row, so a
// missing summary would otherwise spin forever.
func caretToSummaryRow(t *testing.T, m FSModel) FSModel {
	t.Helper()
	return caretTo(t, m, "the idle summary row", func(m FSModel) bool {
		return m.switcherRows()[m.switcherCursor].session < 0
	})
}

func caretToAnchor(t *testing.T, m FSModel, id string) FSModel {
	t.Helper()
	return caretTo(t, m, id, func(m FSModel) bool { return m.switcherAnchor == id })
}

func caretTo(t *testing.T, m FSModel, want string, at func(FSModel) bool) FSModel {
	t.Helper()
	for range len(m.sessions) + 2 {
		next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		m = next.(FSModel)
		if m.inAgentList && at(m) {
			return m
		}
	}
	t.Fatalf("caret never reached %s", want)
	return m
}

// Once every agent is idle, finished rows leave the switcher — but the sessions
// stay registered and live, so this is a hide and not a dismissal.
func TestFSIdleRowsEvictAfterDelay(t *testing.T) {
	m := idleChildrenFS(t, 2)
	if got := switcherText(m); !strings.Contains(got, "scout 1") {
		t.Fatalf("finished child missing from the switcher before the timer:\n%s", got)
	}
	m = fireEvict(t, m)

	if m.switcherVisible() {
		t.Fatalf("switcher still renders after eviction:\n%s", switcherText(m))
	}
	if len(m.sessions) != 3 {
		t.Fatalf("sessions = %d, want the 2 children still registered", len(m.sessions))
	}
	for _, id := range []string{"task-1", "task-2"} {
		s := m.sessionByID[id]
		if s == nil {
			t.Fatalf("%s was dismissed, not hidden", id)
		}
		if !s.hidden {
			t.Fatalf("%s not marked hidden", id)
		}
	}
	if got := rootTranscriptText(m); !strings.Contains(got, `Agent "scout 1" finished`) {
		t.Fatalf("eviction altered the transcript record:\n%s", got)
	}
}

// A resume rebuilds rows for children that already finished, and restores no
// activity, failure or summary for them to show. They stay hidden rather than
// flashing a bare nameplate for the idle window, and arm no timer at all — but
// a rerun brings the row back with live state.
func TestFSResumedChildrenStartHidden(t *testing.T) {
	root := &stubAgent{
		mode:          "accept-edits",
		subagentInfos: []SubagentInfo{{ID: "task-1", Description: "scan repo"}},
		subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}},
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: root, ResumeHistory: true})
	m = sizedFS(t, m, 80, 24)

	s := m.sessionByID["task-1"]
	if s == nil {
		t.Fatal("resume did not register the child")
	}
	if !s.hidden {
		t.Fatal("resumed child listed a row with no status to show")
	}
	if m.switcherVisible() {
		t.Fatalf("switcher renders after a resume:\n%s", switcherText(m))
	}
	if m.idleEvictArmed {
		t.Fatal("armed the idle timer for rows that are already hidden")
	}

	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan repo"})
	m = next.(FSModel)
	if m.sessionByID["task-1"].hidden || !m.switcherVisible() {
		t.Fatal("rerunning a resumed child did not bring its row back")
	}
}

// The countdown is armed off the panel's own state after every message, since
// the turn-ending paths that would otherwise have to arm it are void mutators.
// A child starting again must disarm it, or its stale fire would evict rows
// mid-run.
func TestFSIdleEvictArmsAndDisarms(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})

	m = sizedFS(t, m, 80, 24)
	if m.idleEvictArmed {
		t.Fatal("armed with no children to evict")
	}

	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = next.(FSModel)
	if m.idleEvictArmed {
		t.Fatal("armed while the child was still running")
	}

	next, cmd := m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "2 tool uses"})
	m = next.(FSModel)
	if !m.idleEvictArmed || cmd == nil {
		t.Fatalf("armed=%v cmd=%v, want the countdown started once the panel went idle", m.idleEvictArmed, cmd != nil)
	}
	gen := m.idleEvictGen

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = next.(FSModel)
	if m.idleEvictArmed || m.idleEvictGen == gen {
		t.Fatalf("armed=%v gen=%d, want the pending fire invalidated by the rerun", m.idleEvictArmed, m.idleEvictGen)
	}
	// The superseded fire must now be inert.
	next, _ = m.Update(idleEvictMsg{gen: gen})
	if next.(FSModel).sessionByID["task-1"].hidden {
		t.Fatal("the invalidated fire still evicted the row")
	}
}

// A fire from a superseded generation must not evict: new work re-arms the
// timer, and the stale one is still in flight behind it.
func TestFSIdleEvictStaleGenerationIgnored(t *testing.T) {
	m := idleChildrenFS(t, 1)
	next, _ := m.Update(idleEvictMsg{gen: m.idleEvictGen - 1})
	m = next.(FSModel)
	if m.sessionByID["task-1"].hidden {
		t.Fatal("a stale generation evicted the row")
	}
}

// An idle row stays while any sibling is still working; that is the whole point
// of gating on the panel rather than on each child's own completion.
func TestFSWorkingSiblingBlocksEvict(t *testing.T) {
	m := idleChildrenFS(t, 2)
	m.sessionByID["task-2"].taskRunning = true
	m = fireEvict(t, m)

	if m.sessionByID["task-1"].hidden {
		t.Fatal("evicted an idle row while a sibling was still working")
	}
	if got := switcherText(m); !strings.Contains(got, "scout 1") {
		t.Fatalf("idle row gone from the switcher mid-run:\n%s", got)
	}
}

// Queued subagent results become a root continuation turn moments later, so
// they count as busy — evicting on them would only evict and undo.
func TestFSPendingSubagentWorkBlocksEvict(t *testing.T) {
	m := idleChildrenFS(t, 1)
	m.sessions[0].agent.(*stubAgent).pendingWork = true
	m = fireEvict(t, m)

	if m.sessionByID["task-1"].hidden {
		t.Fatal("evicted with a subagent result still undelivered")
	}
}

// A failed child's row is the only route to its "Task failed" notice, and the
// viewed child owns the window; neither may be evicted.
func TestFSEvictKeepsFailedAndViewedRows(t *testing.T) {
	m := idleChildrenFS(t, 3)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-2", Summary: "provider overloaded", IsError: true})
	m = next.(FSModel)
	m.switchSession(3) // view scout 3
	m = fireEvict(t, m)

	if !m.sessionByID["task-1"].hidden {
		t.Error("plain idle child not evicted")
	}
	if m.sessionByID["task-2"].hidden {
		t.Error("failed child evicted; its failure notice is unreachable now")
	}
	if m.sessionByID["task-3"].hidden {
		t.Error("viewed child evicted out from under the window")
	}
	got := switcherText(m)
	if strings.Contains(got, "scout 1") || !strings.Contains(got, "scout 2") || !strings.Contains(got, "scout 3") {
		t.Fatalf("wrong rows survived eviction:\n%s", got)
	}
}

// The fold keeps the newest finishers — their Done summary is the one still
// worth reading — and folds the rest behind one summary row, even while a
// sibling is still working.
func TestFSSurplusIdleRowsFold(t *testing.T) {
	m := idleChildrenFS(t, 6)
	m.sessionByID["task-6"].taskRunning = true // keeps the panel busy, so no eviction
	// scout 1 finished first, scout 5 last.
	for i := 1; i <= 5; i++ {
		m.sessionByID[fmt.Sprintf("task-%d", i)].doneAt = time.Unix(int64(i), 0)
	}

	rows := m.switcherRows()
	// root + the 3 newest idle + the working child + the trailing summary.
	if len(rows) != 6 {
		t.Fatalf("rows = %d, want 6:\n%s", len(rows), switcherText(m))
	}
	if last := rows[len(rows)-1]; last.session != -1 || last.folded != 2 {
		t.Fatalf("summary row = %+v, want it last standing for 2", last)
	}
	for _, r := range rows[:len(rows)-1] {
		if r.session < 0 {
			t.Fatal("a summary row rendered above the agents it stands for")
		}
	}
	got := switcherText(m)
	if !strings.Contains(got, "2 more idle agents") {
		t.Fatalf("no summary row rendered:\n%s", got)
	}
	for _, gone := range []string{"scout 1", "scout 2"} {
		if strings.Contains(got, gone) {
			t.Fatalf("%s is an older finisher and should have folded:\n%s", gone, got)
		}
	}
	for _, want := range []string{"scout 3", "scout 4", "scout 5", "scout 6"} {
		if !strings.Contains(got, want) {
			t.Fatalf("%s missing from the switcher:\n%s", want, got)
		}
	}
}

// Folding a single row behind a summary row trades one line for one line, so
// the fold waits until it actually reclaims height.
func TestFSFoldWaitsUntilItSavesALine(t *testing.T) {
	m := idleChildrenFS(t, 5)
	m.sessionByID["task-5"].taskRunning = true // 4 idle

	for _, r := range m.switcherRows() {
		if r.session < 0 {
			t.Fatalf("folded 4 idle rows into a summary that saves nothing:\n%s", switcherText(m))
		}
	}
	if m.foldable() {
		t.Fatal("foldable() true when folding would reclaim no height")
	}
}

// Expanding replaces the summary line with the rows it stands for, in place.
// The fold picks by completion time while the list renders in spawn order, so
// revealing them back in spawn order would shuffle every row above the line.
func TestFSExpandRevealsFoldedRowsInPlace(t *testing.T) {
	m := idleChildrenFS(t, 6)
	m.sessionByID["task-6"].taskRunning = true
	for i := 1; i <= 5; i++ {
		m.sessionByID[fmt.Sprintf("task-%d", i)].doneAt = time.Unix(int64(i), 0)
	}

	before := m.switcherRows()
	summary := len(before) - 1
	if before[summary].session >= 0 {
		t.Fatalf("expected a trailing summary row, got %+v", before[summary])
	}

	m.idleRowsExpanded = true
	after := m.switcherRows()
	for i := range summary {
		if after[i].session != before[i].session {
			t.Fatalf("row %d moved on expand: %+v → %+v", i, before[i], after[i])
		}
	}
	// The revealed rows land where the summary line was, oldest finishers last.
	revealed := []string{}
	for _, r := range after[summary:] {
		revealed = append(revealed, m.sessions[r.session].name)
	}
	if len(revealed) != 2 || revealed[0] != "scout 1" || revealed[1] != "scout 2" {
		t.Fatalf("revealed %v, want the two oldest finishers where the summary stood", revealed)
	}
}

// Enter on the summary row unfolds it; the first esc refolds and keeps the
// caret in the list, and only a second esc leaves for the input.
func TestFSSummaryRowExpandsAndCollapses(t *testing.T) {
	m := idleChildrenFS(t, 6)
	m.sessionByID["task-6"].taskRunning = true

	m = caretToSummaryRow(t, m)
	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	press(tea.KeyPressMsg{Code: tea.KeyEnter})

	if !m.idleRowsExpanded {
		t.Fatal("enter on the summary row did not expand it")
	}
	// The summary the anchor named is gone; it must re-take a real agent or the
	// caret loses its protection until the next keypress.
	row := m.switcherRows()[m.switcherCursor]
	if row.session < 0 || m.switcherAnchor != m.sessions[row.session].id {
		t.Fatalf("anchor %q does not name the row under the caret after expanding", m.switcherAnchor)
	}
	if got := switcherText(m); !strings.Contains(got, "scout 4") || strings.Contains(got, "idle agent") {
		t.Fatalf("expanded switcher still folded:\n%s", got)
	}

	press(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.idleRowsExpanded {
		t.Fatal("esc did not refold the summary row")
	}
	if !m.inAgentList {
		t.Fatal("the refolding esc also left the list; it should take a second press")
	}
	press(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.inAgentList {
		t.Fatal("second esc did not return to the input")
	}
}

// x on the summary row has no session behind it to stop or dismiss.
func TestFSStopKeyIgnoresSummaryRow(t *testing.T) {
	m := idleChildrenFS(t, 6)
	stub := m.sessions[0].agent.(*stubAgent)
	m.sessionByID["task-6"].taskRunning = true

	m = caretToSummaryRow(t, m)
	next, _ := m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m = next.(FSModel)

	if len(m.sessions) != 7 {
		t.Fatalf("x on the summary row changed the session list: %d", len(m.sessions))
	}
	if len(stub.stopped) != 0 {
		t.Fatalf("x on the summary row called StopSubagent: %v", stub.stopped)
	}
}

// Browsing must not suspend eviction: enter deliberately keeps the caret in the
// list, so deferring on inAgentList would stall the feature for the session.
func TestFSIdleEvictProceedsWhileBrowsing(t *testing.T) {
	m := idleChildrenFS(t, 2)
	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	press(tea.KeyPressMsg{Code: tea.KeyDown})
	if !m.inAgentList {
		t.Fatal("↓ did not enter the agent list")
	}
	m = fireEvict(t, m)

	if !m.sessionByID["task-1"].hidden {
		t.Fatal("browsing the list suspended eviction")
	}
	// Evicting empties the switcher out from under the caret. Leaving the list
	// focused with nothing drawn strands a blurred composer that eats every key.
	if m.inAgentList {
		t.Fatal("the agent list stayed focused after its last row was evicted")
	}
	if !m.textarea.Focused() {
		t.Fatal("composer left blurred with no switcher on screen; input is swallowed")
	}
	press(tea.KeyPressMsg{Code: 'h', Text: "h"})
	if m.textarea.Value() != "h" {
		t.Fatalf("keystroke dropped after eviction; composer holds %q", m.textarea.Value())
	}
}

// A fold landing between keystrokes reorders rows, so the caret has to follow
// the agent it was on — otherwise x stops whichever agent slid into its slot.
func TestFSCaretFollowsItsAgentAcrossAFold(t *testing.T) {
	m := idleChildrenFS(t, 6)
	stub := m.sessions[0].agent.(*stubAgent)
	m.sessionByID["task-6"].taskRunning = true
	for i := 1; i <= 5; i++ {
		m.sessionByID[fmt.Sprintf("task-%d", i)].doneAt = time.Unix(int64(i), 0)
	}

	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	m = caretToAnchor(t, m, "task-6")

	// The folded children run again, so the summary row dissolves and every row
	// below it shifts — the caret must still be on task-6.
	for _, id := range []string{"task-1", "task-2"} {
		next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: id, Description: id, Background: true})
		m = next.(FSModel)
	}
	if got := m.switcherRows()[m.switcherCursor]; got.session < 0 || m.sessions[got.session].id != "task-6" {
		t.Fatalf("caret drifted off task-6 to %+v", got)
	}

	press(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if len(stub.stopped) != 1 || stub.stopped[0] != "task-6" {
		t.Fatalf("x stopped %v, want only the agent under the caret", stub.stopped)
	}
}

// A child holding text the user typed but never sent must keep its row: the row
// is the only way back to that draft.
func TestFSEvictKeepsChildWithUnsentDraft(t *testing.T) {
	m := idleChildrenFS(t, 2)
	m.sessionByID["task-1"].draft = "also check go.mod before you finish"
	m = fireEvict(t, m)

	if m.sessionByID["task-1"].hidden {
		t.Fatal("evicted a child holding an unsent draft")
	}
	if !m.sessionByID["task-2"].hidden {
		t.Fatal("the draft exemption leaked to a child with no draft")
	}
}

// Leaving the list by any route refolds it; an expansion is for browsing, not a
// mode carried back to the composer.
func TestFSLeavingListRefoldsIdleRows(t *testing.T) {
	m := idleChildrenFS(t, 6)
	m.sessionByID["task-6"].taskRunning = true
	m = caretToSummaryRow(t, m)

	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.idleRowsExpanded {
		t.Fatal("enter did not expand the summary row")
	}
	for m.inAgentList {
		press(tea.KeyPressMsg{Code: tea.KeyUp}) // walk off the top of the list
	}
	if m.idleRowsExpanded {
		t.Fatal("expansion survived leaving the list")
	}
}

// esc only refolds when something is folded; otherwise it must return to the
// composer instead of silently consuming the keypress.
func TestFSEscLeavesListWhenNothingFolded(t *testing.T) {
	m := idleChildrenFS(t, 6)
	m.sessionByID["task-6"].taskRunning = true
	m = caretToSummaryRow(t, m)

	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	press(tea.KeyPressMsg{Code: tea.KeyEnter}) // expand
	// Dismiss two idle children, dropping the group below the fold threshold.
	for _, id := range []string{"task-1", "task-2"} {
		for i, s := range m.sessions {
			if s.id == id {
				m.dismissSession(i)
				break
			}
		}
	}
	if m.foldable() {
		t.Fatal("still foldable; the test no longer covers the nothing-folded case")
	}
	press(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.inAgentList {
		t.Fatal("esc refolded nothing instead of returning to the composer")
	}
}

// A child finishing can push the idle group past the fold and shorten the list
// under the caret; the caret must stay addressable and enter must not panic.
func TestFSSwitcherCursorFallsBackWhenItsAgentGoes(t *testing.T) {
	m := idleChildrenFS(t, 6)
	stub := m.sessions[0].agent.(*stubAgent)
	m.sessionByID["task-6"].taskRunning = true
	for i := 1; i <= 5; i++ {
		m.sessionByID[fmt.Sprintf("task-%d", i)].doneAt = time.Unix(int64(i), 0)
	}
	// 5 idle folds, so scouts 1-2 sit behind the summary and are not on screen.
	m = caretToAnchor(t, m, "task-4")
	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	press(tea.KeyPressMsg{Code: 'x', Text: "x"}) // dismissing drops idle to 4, dissolving the fold

	if m.foldable() {
		t.Fatal("the fold survived; this no longer covers rows re-inserting above the caret")
	}
	row := m.switcherRows()[m.switcherCursor]
	if row.session < 0 {
		t.Fatal("caret left on a summary row that no longer exists")
	}
	if landed := m.sessions[row.session].name; landed == "scout 1" || landed == "scout 2" {
		t.Fatalf("caret landed on %s, which was hidden behind the summary and never rendered", landed)
	}
	press(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if slices.Contains(stub.stopped, "task-1") || slices.Contains(stub.stopped, "task-2") {
		t.Fatalf("x stopped a previously folded agent: %v", stub.stopped)
	}
}

// A dismissed or evicted agent must not keep the anchor: reusing its id later
// would teleport the caret onto the restarted agent with no user input.
func TestFSAnchorDoesNotSurviveItsAgent(t *testing.T) {
	m := idleChildrenFS(t, 3)
	stub := m.sessions[0].agent.(*stubAgent)
	m = caretToAnchor(t, m, "task-2")

	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	press(tea.KeyPressMsg{Code: 'x', Text: "x"}) // dismisses task-2
	if m.switcherAnchor == "task-2" {
		t.Fatal("anchor still names the dismissed agent")
	}
	held := m.switcherAnchor

	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-2", Description: "scout 2", Background: true})
	m = next.(FSModel)
	if m.switcherAnchor != held {
		t.Fatalf("anchor moved to %q when task-2 came back; the caret teleported", m.switcherAnchor)
	}
	if len(stub.stopped) != 0 {
		t.Fatalf("unexpected stops: %v", stub.stopped)
	}
}

// /clear abandons the conversation's children, so its fold state must not carry
// into the next one.
func TestFSClearResetsIdleFold(t *testing.T) {
	m := idleChildrenFS(t, 5)
	m.idleRowsExpanded = true
	m.resetToRootSession(true)

	if m.idleRowsExpanded || m.switcherCursor != 0 {
		t.Fatalf("expanded=%v cursor=%d after reset", m.idleRowsExpanded, m.switcherCursor)
	}
	if m.switcherVisible() {
		t.Fatal("switcher still visible with only the root session left")
	}
}

// Finalizing a non-viewed session's stream must clear THAT session's pointer,
// not the viewed one's: a background turn ending while the user watches a
// streaming child would otherwise split the child's reply and glue the
// background session's next turn onto its previous block.
func TestFinalizeStreamingForNonViewedSession(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.active = 1

	childStream := &assistantItem{raw: "child text", streaming: true}
	child.items = append(child.items, childStream)
	child.streaming = childStream

	root := m.sessions[0]
	rootStream := &assistantItem{raw: "root text", streaming: true}
	root.items = append(root.items, rootStream)
	root.streaming = rootStream

	m.finalizeStreamingFor(root)

	if root.streaming != nil {
		t.Error("finalized session's streaming pointer not cleared")
	}
	if rootStream.streaming {
		t.Error("finalized item still marked streaming")
	}
	if child.streaming != childStream {
		t.Error("viewed session's in-flight streaming pointer was clobbered")
	}
}

// A background session's turn that streamed no chunks but returned final
// content must still land that content in its transcript; the root never
// reseeds from history, so dropping it loses the message for good.
func TestFSBackgroundTurnDoneBackfillsContent(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.active = 1

	root := m.sessions[0]
	placeholder := &assistantItem{streaming: true}
	root.items = append(root.items, placeholder)
	root.streaming = placeholder
	root.events = make(chan any, 1)
	root.cancelTurn = func() {}

	next, _ := m.Update(agentTurnDoneMsg{Content: "final answer", Session: rootSessionID})
	m = next.(FSModel)

	if m.sessions[0].streaming != nil {
		t.Error("root streaming not finalized")
	}
	found := false
	for _, it := range m.sessions[0].items {
		if a, ok := it.(*assistantItem); ok && strings.Contains(a.raw, "final answer") {
			found = true
		}
	}
	if !found {
		t.Error("background turn's final content lost from the root transcript")
	}
}

// A subagent's out-of-band permission prompt arriving while a modal (settings,
// picker, shell exec) is open must queue, not clobber the modal, and must
// replay from the spinner tick once the footer is free again.
func TestFSConfirmQueuesBehindOpenModal(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "bg", Background: true})
	m = next.(FSModel)
	m.state = stateSettings

	ch := make(chan ConfirmResult, 1)
	next, _ = m.Update(ConfirmRequestMsg{Command: "rm -rf build", Agent: "bg", Session: "task-1", Result: ch})
	m = next.(FSModel)
	if m.state != stateSettings {
		t.Fatalf("confirm takeover destroyed the open modal: state = %v", m.state)
	}
	if len(m.confirmQueue) != 1 {
		t.Fatalf("confirm not queued behind the modal: queue = %d", len(m.confirmQueue))
	}

	m.state = stateReady
	next, _ = m.Update(m.spinner.Tick())
	m = next.(FSModel)
	if m.confirm.ch == nil || m.state != stateConfirm {
		t.Fatalf("queued confirm not replayed after the modal closed: state = %v", m.state)
	}
	if len(m.confirmQueue) != 0 {
		t.Errorf("queue not drained: %d left", len(m.confirmQueue))
	}
}

func TestFSToolFirstTurnRendersLikeItsResume(t *testing.T) {
	const vet = `{"command":"go vet"}`
	ranVet := []tea.Msg{agentToolStartMsg{Name: "Bash", Args: vet}, agentToolEndMsg{Name: "Bash", Result: "ok"}}
	vetRecord := []HistoryItem{{Kind: "tool_call", ToolName: "Bash", ToolArgs: vet}, {Kind: "tool_result", Text: "ok"}}
	cases := []struct {
		name    string
		live    []tea.Msg
		history []HistoryItem
	}{
		{name: "a tool call", live: ranVet, history: vetRecord},
		{
			// History keeps no whitespace-only reply, so a resume opens the turn at the tool.
			name:    "whitespace streamed before the tool call",
			live:    append([]tea.Msg{agentStreamChunkMsg{Content: "\n\n"}}, ranVet...),
			history: vetRecord,
		},
		{
			name: "a reply retried after the tool call",
			live: append(slices.Clone(ranVet),
				agentStreamChunkMsg{Content: "Vet is"}, agentRetractMsg{},
				agentToolStartMsg{Name: "ReadFile", Args: `{"path":"a.go"}`}, agentToolEndMsg{Name: "ReadFile", Result: "     1\tpackage a\n"}),
			history: append(slices.Clone(vetRecord),
				HistoryItem{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"a.go"}`},
				HistoryItem{Kind: "tool_result", Text: "     1\tpackage a\n"}),
		},
		{
			// A daemon-started turn, such as one answering a subagent notice, has no prompt of its own.
			name: "a later turn with no prompt",
			live: append(slices.Clone(ranVet),
				agentStreamChunkMsg{Content: "Vet is clean."}, agentTurnDoneMsg{},
				TurnStartedMsg{Session: rootSessionID, Events: make(chan any)},
				agentToolStartMsg{Name: "ReadFile", Args: `{"path":"a.go"}`}, agentToolEndMsg{Name: "ReadFile", Result: "     1\tpackage a\n"}),
			history: append(slices.Clone(vetRecord),
				HistoryItem{Kind: "assistant", Text: "Vet is clean."},
				HistoryItem{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"a.go"}`},
				HistoryItem{Kind: "tool_result", Text: "     1\tpackage a\n"}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent := &stubAgent{mode: "accept-edits", username: "bob"}
			live := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
			live.cur().items = append(live.cur().items, &userItem{text: "check it", who: "bob"})
			live = runTools(t, live)
			for _, msg := range tc.live {
				next, _ := live.Update(msg)
				live = next.(FSModel)
			}
			resumed := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
			resumed.seedHistory(append([]HistoryItem{{Kind: "user", Text: "check it"}}, tc.history...))
			resumed.rebuild()

			got := itemTexts(live, live.cur())
			if want := itemTexts(resumed, resumed.cur()); got != want {
				t.Errorf("live transcript:\n%s\nresumed transcript:\n%s", got, want)
			}
			lines := strings.Split(got, "\n")
			prompt := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "check it") })
			if prompt < 0 || prompt+1 >= len(lines) || strings.TrimSpace(lines[prompt+1]) != "me:test/model" {
				t.Errorf("no model line right under the prompt:\n%s", got)
			}
		})
	}
}

func TestFSTaskAfterToolCallAddsNoModelLine(t *testing.T) {
	for _, background := range []bool{false, true} {
		t.Run(fmt.Sprintf("background=%t", background), func(t *testing.T) {
			m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}})
			m = sizedFS(t, m, 80, 24)
			m.cur().items = append(m.cur().items, &userItem{text: "vet and scan"})
			m = runTools(t, m, [3]string{"Bash", `{"command":"go vet"}`, "ok"})
			next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan the repo", Background: background})
			m = next.(FSModel)

			text := itemTexts(m, m.cur())
			if !strings.Contains(text, "scan the repo") {
				t.Fatalf("no Task block in the transcript:\n%s", text)
			}
			if n := strings.Count(text, "me:test/model"); n != 1 {
				t.Errorf("model lines = %d, want 1:\n%s", n, text)
			}
		})
	}
}

func TestFSHiddenToolOpensNoModelLine(t *testing.T) {
	for _, name := range slices.Sorted(maps.Keys(hiddenTranscriptTools)) {
		t.Run(name, func(t *testing.T) {
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
			m.cur().items = append(m.cur().items, &userItem{text: "plan it"})
			m = runTools(t, m)
			next, _ := m.Update(agentToolStartMsg{Name: name, Args: `{}`})
			m = next.(FSModel)

			if text := itemTexts(m, m.cur()); strings.Contains(text, "me:test/model") {
				t.Errorf("a hidden %s drew a model line:\n%s", name, text)
			}
		})
	}
}

func TestFSUnviewedSessionToolFirstTurnOpensModelLine(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}, cancelTurn: func() {}}
	child.items = append(child.items, &userItem{text: "vet it"})
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	next, _ := m.Update(agentStartedMsg{events: make(chan any), session: "task-1"})
	m = next.(FSModel)
	next, _ = m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"go vet"}`, Session: "task-1"})
	m = next.(FSModel)

	lines := strings.Split(itemTexts(m, child), "\n")
	prompt := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "vet it") })
	if prompt < 0 || prompt+1 >= len(lines) || strings.TrimSpace(lines[prompt+1]) != "me:test/model" {
		t.Errorf("the unviewed child's tool-first turn has no model line:\n%s", strings.Join(lines, "\n"))
	}
	if root := itemTexts(m, m.sessions[0]); strings.Contains(root, "me:test/model") {
		t.Errorf("the child's model line landed in the viewed window:\n%s", root)
	}
}

// The band marks a turn's prompt whoever wrote it: a leader's relayed prompt in
// a child window is shaded like the user's own, and only the header says who spoke.
func TestFSUserMessageBackgroundBand(t *testing.T) {
	banded := func(t *testing.T, lines []string, header, text string) {
		t.Helper()
		if len(lines) != 2 {
			t.Fatalf("lines = %d, want header+text", len(lines))
		}
		if got := ansi.Strip(lines[0]); got != header {
			t.Fatalf("header = %q, want %q", got, header)
		}
		for i, ln := range lines[1:] {
			if !strings.Contains(ln, "\x1b[48;") {
				t.Fatalf("band line %d has no background: %q", i+1, ln)
			}
			if w := ansi.StringWidth(ln); w != 40 {
				t.Fatalf("band line %d width = %d, want edge-to-edge 40", i+1, w)
			}
		}
		if got := strings.TrimSpace(ansi.Strip(lines[1])); got != text {
			t.Fatalf("band changed the text: %q", got)
		}
	}
	banded(t, (&userItem{text: "hello there", who: "bob"}).render(40), "bob", "> hello there")
	banded(t, (&userItem{text: "do the task", fromMain: true}).render(40), "main", "> do the task")
}

// Mouse clicks default off: the wheel scrolls and drag-selection copies, and
// activations that leave the app or answer a prompt stay inert. Expanding a
// tool block is the exception — it only changes how much transcript is on
// screen, so it works like scroll does. Toggling the setting turns the rest of
// the activations back on live.
func TestFSMouseClicksDefaultOffSelectionStillWorks(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 10)
	tool := &toolItem{name: "Bash", args: `{"command":"ls"}`, result: strings.Repeat("line\n", 30), done: true, collapsed: true}
	m.cur().items = append(m.cur().items, &noticeItem{text: "some transcript text to select", style: dimStyle}, tool)
	m.rebuild()
	m.vp.GotoBottom()
	m.follow = true

	next, _ := m.Update(tea.MouseWheelMsg{Y: 2, Button: tea.MouseWheelUp})
	m = next.(FSModel)
	if m.follow {
		t.Fatal("wheel scroll must still work with clicks off")
	}

	next, _ = m.Update(tea.MouseClickMsg{X: 1, Y: 0, Button: tea.MouseLeft})
	m = next.(FSModel)
	if !m.selecting {
		t.Fatal("drag-select must still anchor with clicks off")
	}
	next, _ = m.Update(tea.MouseMotionMsg{X: 12, Y: 0, Button: tea.MouseLeft})
	m = next.(FSModel)
	next, _ = m.Update(tea.MouseReleaseMsg{X: 12, Y: 0, Button: tea.MouseLeft})
	m = next.(FSModel)
	if !m.selShown || strings.TrimSpace(m.selText) == "" {
		t.Fatalf("drag-select copied nothing with clicks off: shown=%v text=%q", m.selShown, m.selText)
	}

	collapsedBefore := tool.collapsed
	rowY := -1
	for y := 0; y < m.vp.Height(); y++ {
		if _, _, ok := m.collapsibleAt(m.vp.YOffset() + y); ok {
			rowY = y
			break
		}
	}
	if rowY < 0 {
		t.Fatal("no collapsible row on screen")
	}
	next, _ = m.Update(tea.MouseClickMsg{X: 3, Y: rowY, Button: tea.MouseLeft})
	m = next.(FSModel)
	next, _ = m.Update(tea.MouseReleaseMsg{X: 3, Y: rowY, Button: tea.MouseLeft})
	m = next.(FSModel)
	if tool.collapsed == collapsedBefore {
		t.Fatal("bare click did not toggle a block with clicks off")
	}

	// Through the menu, so the live sync onto the model is covered too.
	m.enterSettings()
	rows := m.filteredSettings()
	for i, r := range rows {
		if r.kind == rowToggleMouseClicks {
			m.settingsPicker.cursor = i
		}
	}
	model, _ := m.activateSettingsRow(rows)
	m = model.(FSModel)
	if !stub.mouseClicks {
		t.Fatal("toggle did not persist the preference")
	}
	if !m.mouseClicks {
		t.Fatal("toggle did not reach the live model")
	}
}

// The permission dialog never binds the mouse: hover cannot move its caret and
// a click cannot answer it, even with clicks enabled — a confirm can appear
// under the cursor mid-click.
func TestFSConfirmDialogIgnoresClicks(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", mouseClicks: true, subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf /", Reason: "dangerous", Agent: "bg", Session: "task-1", Result: ch})
	m = next.(FSModel)
	if m.state != stateConfirm {
		t.Fatalf("state = %v, want confirm", m.state)
	}
	if _, _, _, _, ok := m.overlayPickerBinding(); ok {
		t.Fatal("confirm dialog exposes a mouse binding; approvals must be keystrokes")
	}
	for y := 0; y < m.height; y++ {
		next, _ = m.Update(tea.MouseClickMsg{X: 4, Y: y, Button: tea.MouseLeft})
		m = next.(FSModel)
	}
	if m.state != stateConfirm || m.confirm.ch == nil {
		t.Fatal("a click answered the permission dialog")
	}
	select {
	case r := <-ch:
		t.Fatalf("click sent a confirm result: %+v", r)
	default:
	}
}

// A background child's permission dialog survives the root turn ending: the
// requester is still blocked on the answer, so the turn-done reset must not
// tear the dialog down (which orphaned the channel and silently wedged every
// later confirm behind it).
func TestFSTurnDoneKeepsOutOfBandConfirmOpen(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any, 1)
	m.cur().events = ch
	m.cur().cancelTurn = func() {}
	m.state = stateStreaming

	resp := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "WriteFile /tmp/x.txt", Reason: serverapi.OutsideFileConfirmReason, Agent: "child", Session: "task-1", Result: resp})
	m = next.(FSModel)
	if m.state != stateConfirm {
		t.Fatalf("state = %v, want confirm while the root streams", m.state)
	}

	next, _ = m.Update(agentTurnDoneMsg{Content: "launched both", Session: rootSessionID})
	m = next.(FSModel)
	if m.state != stateConfirm || m.confirm.ch == nil {
		t.Fatalf("root turn-done tore down the child's dialog: state = %v", m.state)
	}
	select {
	case r := <-resp:
		t.Fatalf("dialog answered without the user: %+v", r)
	default:
	}

	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	select {
	case r := <-resp:
		if !r.Allowed {
			t.Fatalf("enter on the default option = %+v, want approve", r)
		}
	default:
		t.Fatal("answering the surviving dialog delivered nothing")
	}
	if m.state != stateReady {
		t.Fatalf("state after answering = %v, want ready", m.state)
	}
}

// The same survival guarantee when the root turn ERRORS while a child's
// dialog is up.
func TestFSTurnErrorKeepsOutOfBandConfirmOpen(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any, 1)
	m.cur().events = ch
	m.cur().cancelTurn = func() {}
	m.state = stateStreaming

	resp := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "WriteFile /tmp/x.txt", Reason: serverapi.OutsideFileConfirmReason, Agent: "child", Session: "task-1", Result: resp})
	m = next.(FSModel)

	next, _ = m.Update(agentErrorMsg{Err: errors.New("stream cut"), Session: rootSessionID})
	m = next.(FSModel)
	if m.state != stateConfirm || m.confirm.ch == nil {
		t.Fatalf("root turn error tore down the child's dialog: state = %v", m.state)
	}
	select {
	case r := <-resp:
		t.Fatalf("dialog answered without the user: %+v", r)
	default:
	}
}

// Interrupting a turn restores that session's own last message, not another
// window's (lastSent is per-session, not composer-global).
func TestInterruptRestoresOwnSessionsLastSent(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	root := m.session(rootSessionID)
	root.lastSent = "refactor the parser"
	root.events = make(chan any)
	m.state = stateStreaming

	u, _ := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = u.(FSModel)
	if got := m.textarea.Value(); got != "refactor the parser" {
		t.Errorf("interrupt restored %q, want the interrupted session's own last message", got)
	}
}

// A question surfacing while a permission dialog is up must be deferred, not
// steal the footer: stealing it orphans the confirm's channel (wedging every
// later prompt) and, for an in-band confirm, would race a second reader. The
// question shows once the dialog is answered.
func TestAskDefersBehindLiveConfirm(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	root := m.session(rootSessionID)
	root.events = make(chan any) // a live root turn, so the question isn't dismissed

	resp := make(chan ConfirmResult, 1)
	m.state = stateConfirm
	m.confirm.ch = resp

	askResp := make(chan AskAnswer, 1)
	u, _ := m.Update(AskUserRequestMsg{Question: "which?", Response: askResp})
	m = u.(FSModel)

	if m.state != stateConfirm {
		t.Fatalf("state = %d, want the confirm still on screen", m.state)
	}
	select {
	case <-resp:
		t.Fatal("the confirm channel was answered (orphaned) instead of left up")
	default:
	}
	if m.pendingAsk == nil {
		t.Fatal("question was not deferred behind the confirm")
	}

	// Answering the confirm surfaces the deferred question.
	m.confirm = activeConfirm{}
	u, _ = m.nextConfirm()
	m = u.(FSModel)
	if m.state != stateAskUser {
		t.Fatalf("state = %d after the confirm resolved, want the deferred question shown", m.state)
	}
	if m.pendingAsk != nil {
		t.Error("pendingAsk not cleared after showing")
	}
}

// A child confirm whose turn context is already cancelled (the child was killed
// by a cancel not yet drained, or its row was dismissed so s==nil) must be
// dropped, not shown as a phantom dialog on a dead channel — keyed on Done, not
// on inferred session state.
func TestShowConfirmDropsDeadChildRequest(t *testing.T) {
	dead := make(chan struct{})
	close(dead)
	for _, tc := range []struct {
		name  string
		setup func(*FSModel)
	}{
		{"row still present", func(m *FSModel) {
			child := &agentSession{id: "task-1", name: "A", agent: &stubAgent{mode: "accept-edits"}, taskRunning: true}
			m.sessions = append(m.sessions, child)
			m.sessionByID["task-1"] = child
		}},
		{"row dismissed (s==nil)", func(*FSModel) {}}, // no row for task-1
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
			m = sizedFS(t, m, 80, 24)
			m.state = stateStreaming
			tc.setup(&m)

			resp := make(chan ConfirmResult, 1)
			u, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf x", Agent: "A", Session: "task-1", Result: resp, Done: dead})
			m = u.(FSModel)

			if m.state == stateConfirm {
				t.Error("a dead child's confirm was shown as a phantom dialog")
			}
			select {
			case r := <-resp:
				if r.Allowed {
					t.Error("a dead child's confirm must be denied")
				}
			default:
				t.Error("a dead child's confirm was neither shown nor answered")
			}
		})
	}
}

// A LIVE child's confirm (Done not closed) must be shown, even if the UI has
// transiently cleared its taskRunning — liveness is the context, not the state.
func TestShowConfirmShowsLiveChildRequest(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateStreaming
	child := &agentSession{id: "task-1", name: "A", agent: &stubAgent{mode: "accept-edits"}, taskRunning: false} // marker cleared, but the turn ctx is live
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	resp := make(chan ConfirmResult, 1)
	u, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf x", Agent: "A", Session: "task-1", Result: resp, Done: make(chan struct{})})
	m = u.(FSModel)

	if m.state != stateConfirm {
		t.Fatalf("state = %d, want a live child's confirm shown", m.state)
	}
	select {
	case <-resp:
		t.Error("a live child's confirm was auto-denied")
	default:
	}
}

// Once no modal remains, a viewed session's queued message (which a dialog had
// blocked from draining) runs.
func TestNextConfirmDrainsViewedQueue(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.state = stateReady
	m.cur().queued = []string{"and also fix the imports"}

	u, _ := m.nextConfirm()
	m = u.(FSModel)

	if len(m.cur().queued) != 0 {
		t.Errorf("a viewed session's queue was not drained once the footer freed: %v", m.cur().queued)
	}
}

// Restoring the turn view after a modal (a subagent confirm answered while the
// caret was in the agent switcher, which blurs the composer) must re-focus the
// composer, or every keystroke is silently dropped for the rest of the turn.
func TestRestoreTurnViewRefocusesComposer(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().events = make(chan any) // a running turn
	m.textarea.Blur()               // as the agent switcher leaves it

	m.restoreTurnView()

	if !m.textarea.Focused() {
		t.Error("restoreTurnView left the composer blurred during a running turn")
	}
	if m.state != stateToolExec {
		t.Errorf("state = %d, want stateToolExec", m.state)
	}
}

// A late agentStartedMsg (the async gap after startTurn) must not reset the
// state over a permission dialog that took the footer in that gap.
func TestAgentStartedKeepsLiveConfirm(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.sessions[0].cancelTurn = func() {} // else agentStartedMsg is ignored as interrupted
	resp := make(chan ConfirmResult, 1)
	m.state = stateConfirm
	m.confirm.ch = resp

	u, _ := m.Update(agentStartedMsg{session: rootSessionID, events: make(chan any)})
	m = u.(FSModel)

	if m.state != stateConfirm {
		t.Fatalf("state = %d, want the confirm dialog still up", m.state)
	}
	if m.confirm.ch == nil {
		t.Fatal("agentStartedMsg orphaned the live confirm dialog")
	}
}

// Interrupting the root turn must drop any question deferred behind a dialog,
// not resurrect the cancelled turn's question (whose callback already unblocked)
// over the restored composer.
func TestInterruptClearsPendingAsk(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	root := m.sessions[0]
	root.events = make(chan any)
	root.cancelTurn = func() {}
	root.lastSent = "refactor the parser"
	m.state = stateStreaming
	m.pendingAsk = &AskUserRequestMsg{Question: "which?", Response: make(chan AskAnswer, 1)}

	u, _ := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = u.(FSModel)

	if m.pendingAsk != nil {
		t.Error("interrupt left a deferred question that will resurface")
	}
	if m.state == stateAskUser {
		t.Error("interrupt resurrected the cancelled turn's question")
	}
	if got := m.textarea.Value(); got != "refactor the parser" {
		t.Errorf("composer = %q, want the interrupted message restored", got)
	}
}

// /clear (resetToRootSession) must drop a question deferred by the abandoned
// conversation so it can't replay into the fresh one.
func TestResetClearsPendingAsk(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.pendingAsk = &AskUserRequestMsg{Question: "stale?", Response: make(chan AskAnswer, 1)}
	m.resetToRootSession(true)
	if m.pendingAsk != nil {
		t.Error("a deferred question leaked across /clear into the next conversation")
	}
}

// A question arriving while a non-confirm modal (a picker, shell, or in-flight
// load) owns the footer must be deferred, not steal it and let the modal's own
// async result clobber the question.
func TestAskDefersBehindModal(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.session(rootSessionID).events = make(chan any) // live root turn
	m.state = stateShellExec                         // a modal owns the footer

	askResp := make(chan AskAnswer, 1)
	u, _ := m.Update(AskUserRequestMsg{Question: "which?", Response: askResp})
	m = u.(FSModel)

	if m.state != stateShellExec {
		t.Fatalf("state = %d, want the shell modal untouched", m.state)
	}
	if m.pendingAsk == nil {
		t.Fatal("question was not deferred behind the modal")
	}
}

// A re-auth result completing while a subagent's permission dialog is up must
// not reset the view and orphan the dialog.
func TestAuthResultKeepsLiveConfirm(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	resp := make(chan ConfirmResult, 1)
	m.state = stateConfirm
	m.confirm.ch = resp

	u, _ := m.Update(authResultMsg{result: "Re-authenticated as x. You can continue chatting."})
	m = u.(FSModel)

	if m.state != stateConfirm {
		t.Fatalf("state = %d, want the confirm dialog still up", m.state)
	}
	if m.confirm.ch == nil {
		t.Fatal("auth result orphaned the live confirm dialog")
	}
}

// A keystroke already in flight when the dialog swaps in must not answer it;
// after the grace window the same key works.
func TestFSConfirmIgnoresInFlightEnter(t *testing.T) {
	confirmKeyGrace = 350 * time.Millisecond
	defer func() { confirmKeyGrace = 0 }()
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	resp := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "WriteFile /tmp/x.txt", Agent: "child", Session: "task-1", Result: resp})
	m = next.(FSModel)
	// Rely on showConfirm's own stamp (grace window is 350ms; the test runs in
	// microseconds), so dropping that stamp in production makes this test fail.

	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	select {
	case r := <-resp:
		t.Fatalf("in-flight enter answered the dialog: %+v", r)
	default:
	}
	if m.state != stateConfirm {
		t.Fatalf("state = %v, want the dialog still up", m.state)
	}

	m.confirm.shownAt = time.Now().Add(-time.Second)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	select {
	case r := <-resp:
		if !r.Allowed {
			t.Fatalf("deliberate enter = %+v, want approve", r)
		}
	default:
		t.Fatal("deliberate enter after the grace window delivered nothing")
	}
}

// Reproduces the live report: scrolled up, a running task block animating via
// spinner ticks, drag-selection over the user's own banded prompt attempted
// between ticks.
func TestFSSelectionSurvivesRunningAgentTicks(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 12)
	m.cur().items = append(m.cur().items, &userItem{text: "please copy this prompt text", who: "bob"})
	for i := range 30 {
		m.cur().items = append(m.cur().items, &noticeItem{text: fmt.Sprintf("transcript line %d with words", i), style: dimStyle})
	}
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "busy child", Background: true})
	m = next.(FSModel)
	m.rebuild()

	// Scroll so the banded prompt line is on screen, as when copying one's own message.
	promptRow := -1
	for i, ln := range m.plainFull {
		if strings.Contains(ln, "please copy this prompt text") {
			promptRow = i
			break
		}
	}
	if promptRow < 0 {
		t.Fatal("prompt row not found")
	}
	m.vp.SetYOffset(max(promptRow-1, 0))
	m.follow = false
	y := promptRow - m.vp.YOffset()

	tick := func() {
		next, _ := m.Update(m.spinner.Tick())
		m = next.(FSModel)
	}
	tick()
	next, _ = m.Update(tea.MouseClickMsg{X: 1, Y: y, Button: tea.MouseLeft})
	m = next.(FSModel)
	if !m.selecting {
		t.Fatal("click did not anchor a selection while an agent runs")
	}
	tick()
	next, _ = m.Update(tea.MouseMotionMsg{X: 25, Y: y, Button: tea.MouseLeft})
	m = next.(FSModel)
	if !m.selecting || !m.selShown {
		t.Fatalf("tick between drag events killed the selection: selecting=%v shown=%v", m.selecting, m.selShown)
	}
	tick()
	next, _ = m.Update(tea.MouseReleaseMsg{X: 25, Y: y, Button: tea.MouseLeft})
	m = next.(FSModel)
	if !m.selShown || !strings.Contains(m.selText, "copy this prompt") {
		t.Fatalf("release copied %q, want the banded prompt text", m.selText)
	}
	tick()
	if !m.selShown {
		t.Fatal("tick after release dropped the finished selection highlight")
	}
}

// Resumed history rebuilds Task calls as the live widget — description plus a
// one-line Done summary — never the raw args (which carry the whole prompt).
// A batch of parallel Task calls emits N tool_calls then N tool_results in call
// order; each report must attach to its own subagent block, not have result #1
// bound to the last block (and results 2..N dropped).
func TestBuildTranscriptItemsPairsParallelTaskResults(t *testing.T) {
	built := buildTranscriptItems([]HistoryItem{
		{Kind: "user", Text: "run three"},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"x.go"}`},
		{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"description":"agent A","prompt":"a"}`},
		{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"description":"agent B","prompt":"b"}`},
		{Kind: "tool_result", Text: "FILE CONTENTS"},
		{Kind: "tool_result", Text: "REPORT FROM A"},
		{Kind: "tool_result", Text: "REPORT FROM B"},
		{Kind: "assistant", Text: "done"},
	}, "me:test/model", "bob", 80, "", nil)

	var subs []*subagentItem
	var read *toolItem
	for _, it := range built {
		if b, ok := it.(*subagentItem); ok {
			subs = append(subs, b)
		}
		if tl, ok := it.(*toolItem); ok && tl.name == "ReadFile" {
			read = tl
		}
	}
	if read == nil || read.result != "FILE CONTENTS" {
		t.Fatalf("ReadFile block = %+v, want its own result", read)
	}
	if len(subs) != 2 {
		t.Fatalf("got %d subagent blocks, want 2", len(subs))
	}
	if subs[0].description != "agent A" || subs[0].summary != "REPORT FROM A" {
		t.Errorf("block A = %+v, want its own report", subs[0])
	}
	if subs[1].description != "agent B" || subs[1].summary != "REPORT FROM B" {
		t.Errorf("block B = %+v, want its own report", subs[1])
	}
}

// A hidden AskUserQuestion call batched with a real tool must reserve its own
// FIFO slot, so the user's answer lands on the question block and the tool's
// result on the tool block — not shifted by one.
func TestBuildTranscriptItemsPairsAskInMixedBatch(t *testing.T) {
	built := buildTranscriptItems([]HistoryItem{
		{Kind: "assistant", Text: "let me ask and read"},
		{Kind: "tool_call", ToolName: "AskUserQuestion", ToolArgs: `{"question":"which parser?"}`},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"x.go"}`},
		{Kind: "tool_result", Text: "the recursive one"},
		{Kind: "tool_result", Text: "FILE CONTENTS"},
	}, "me:test/model", "bob", 80, "", nil)

	var ask *askAnswerItem
	var read *toolItem
	for _, it := range built {
		if a, ok := it.(*askAnswerItem); ok {
			ask = a
		}
		if tl, ok := it.(*toolItem); ok && tl.name == "ReadFile" {
			read = tl
		}
	}
	if ask == nil || ask.answer != "the recursive one" {
		t.Fatalf("ask block = %+v, want the user's answer", ask)
	}
	if read == nil || read.result != "FILE CONTENTS" {
		t.Fatalf("ReadFile block = %+v, want the file contents", read)
	}
}

// TodoWrite's plan lives in the pinned panel, so replay must emit no block for
// it while still reserving a FIFO slot — otherwise the next tool's result binds
// to the wrong call.
func TestBuildTranscriptItemsSkipsTodoWrite(t *testing.T) {
	built := buildTranscriptItems([]HistoryItem{
		{Kind: "assistant", Text: "planning"},
		{Kind: "tool_call", ToolName: "TodoWrite", ToolArgs: threeTodos},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"x.go"}`},
		{Kind: "tool_result", Text: "Todos have been modified successfully."},
		{Kind: "tool_result", Text: "FILE CONTENTS"},
	}, "me:test/model", "bob", 80, "", nil)

	var read *toolItem
	for _, it := range built {
		tl, ok := it.(*toolItem)
		if !ok {
			continue
		}
		if tl.name == "TodoWrite" {
			t.Fatal("TodoWrite should leave no transcript block")
		}
		if tl.name == "ReadFile" {
			read = tl
		}
	}
	if read == nil || read.result != "FILE CONTENTS" {
		t.Fatalf("ReadFile block = %+v, want its own result", read)
	}
}

func TestBuildTranscriptItemsRendersTaskAsSubagentBlock(t *testing.T) {
	built := buildTranscriptItems([]HistoryItem{
		{Kind: "user", Text: "memorize the codeword"},
		{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"background":false,"description":"Memorize user codeword","prompt":"Memorize this exact codeword forever: PELICAN-42"}`},
		{Kind: "tool_result", Text: "Stored codeword: PELICAN-42.\n\n(subagent_id: task-1)"},
		{Kind: "assistant", Text: "stored"},
	}, "me:test/model", "bob", 80, "", nil)
	var blk *subagentItem
	for _, it := range built {
		if b, ok := it.(*subagentItem); ok {
			blk = b
		}
		if tl, ok := it.(*toolItem); ok && tl.name == "Task" {
			t.Fatalf("Task rendered as a raw tool block: %+v", tl)
		}
	}
	if blk == nil {
		t.Fatal("no Task widget in rebuilt history")
	}
	if blk.description != "Memorize user codeword" || !blk.done || blk.summary != "Stored codeword: PELICAN-42." {
		t.Fatalf("Task widget = %+v", blk)
	}
	joined := strings.Join(blk.render(80), "\n")
	if strings.Contains(joined, "PELICAN-42\"") || strings.Contains(joined, "prompt") {
		t.Fatalf("rebuilt Task leaks raw args: %q", joined)
	}
}

// A drag that grabs only blank separator rows ends with no phantom highlight.
func TestFSBlankRowDragClearsCleanly(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 12)
	m.cur().items = append(m.cur().items,
		&noticeItem{text: "first block", style: dimStyle},
		&noticeItem{text: "second block", style: dimStyle})
	m.rebuild()
	blank := -1
	for i, ln := range m.plainFull {
		if strings.TrimSpace(ln) == "" {
			blank = i
			break
		}
	}
	if blank < 0 {
		t.Fatal("no separator row found")
	}
	m.vp.SetYOffset(0)
	next, _ := m.Update(tea.MouseClickMsg{X: 0, Y: blank, Button: tea.MouseLeft})
	m = next.(FSModel)
	next, _ = m.Update(tea.MouseMotionMsg{X: 30, Y: blank, Button: tea.MouseLeft})
	m = next.(FSModel)
	next, _ = m.Update(tea.MouseReleaseMsg{X: 30, Y: blank, Button: tea.MouseLeft})
	m = next.(FSModel)
	if m.selShown || m.selecting {
		t.Fatalf("blank-row drag left a phantom selection: shown=%v selecting=%v", m.selShown, m.selecting)
	}
}

// A custom agent type is visible everywhere the child appears: the task block
// title, the switcher row, and Task widgets rebuilt from history.
func TestFSCustomAgentTypeVisible(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "find session writes", Color: "cyan", AgentType: "scout", Background: true})
	m = next.(FSModel)

	launch := lastLaunchItem(m.sessions[0].items)
	if launch == nil || len(launch.rows) != 1 || launch.rows[0].description != "find session writes" {
		t.Fatalf("no launch notice for the typed child:\n%s", rootTranscriptText(m))
	}
	if launch.rows[0].color != "cyan" {
		t.Fatalf("launch row lost the agent color: %+v", launch.rows[0])
	}
	row := ansi.Strip(m.switcherView())
	if !strings.Contains(row, "· scout") {
		t.Fatalf("switcher row does not name the custom agent: %q", row)
	}

	built := buildTranscriptItems([]HistoryItem{
		{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"description":"find session writes","subagent_type":"scout","prompt":"long prompt"}`},
		{Kind: "tool_result", Text: "found it"},
	}, "me:test/model", "bob", 80, "", nil)
	for _, it := range built {
		if b, ok := it.(*subagentItem); ok {
			if b.agentType != "scout" {
				t.Fatalf("history rebuild lost the agent type: %+v", b)
			}
			return
		}
	}
	t.Fatal("no Task widget in rebuilt history")
}

// The built-in "default" type is the same general-purpose agent an untyped
// Task spawns, so it never appears as an agent name: the block stays titled
// Task and the switcher row carries no type suffix.
func TestFSDefaultAgentTypeHidden(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "find session writes", Color: "blue", AgentType: "default", Background: true})
	m = next.(FSModel)

	got := rootTranscriptText(m)
	if !strings.Contains(got, "find session writes") || strings.Contains(got, "default") {
		t.Fatalf("default child not announced by description alone:\n%s", got)
	}
	if row := ansi.Strip(m.switcherView()); strings.Contains(row, "· default") {
		t.Fatalf("switcher row names the default agent type: %q", row)
	}

	built := buildTranscriptItems([]HistoryItem{
		{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"description":"find session writes","subagent_type":"default","prompt":"long prompt"}`},
		{Kind: "tool_result", Text: "found it"},
	}, "me:test/model", "bob", 80, "", nil)
	for _, it := range built {
		if b, ok := it.(*subagentItem); ok {
			if b.agentType != "" {
				t.Fatalf("history rebuild kept the default agent type: %+v", b)
			}
			return
		}
	}
	t.Fatal("no Task widget in rebuilt history")
}

// Esc while viewing a running subagent stops that child (its initial task runs
// outside the TUI turn loop, so the state-based interrupt never covers it).
func TestFSEscStopsViewedRunningChild(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "busy child", Background: false})
	m = next.(FSModel)
	// View the child.
	child := -1
	for i, s := range m.sessions {
		if s.id == "task-1" {
			child = i
		}
	}
	m.switchSession(child)
	if !m.cur().taskRunning {
		t.Fatal("child not running after start")
	}

	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = next.(FSModel)
	if stub.stopped == nil || stub.stopped[len(stub.stopped)-1] != "task-1" {
		t.Fatalf("esc did not stop the viewed child: stopped=%v", stub.stopped)
	}
	if m.sessionByID["task-1"].taskRunning {
		t.Fatal("child still marked running after esc")
	}
}

// An unset default reads as inheriting the session model.
func TestSubagentModelValueLabel(t *testing.T) {
	if got := subagentModelValue(""); got != "inherit session" {
		t.Errorf("empty = %q", got)
	}
	if got := subagentModelValue("me:x/y"); got != "me:x/y" {
		t.Errorf("set = %q", got)
	}
}

// A child transcript reseeds only when its history changed outside the TUI
// stream: an idle switch away and back must keep local-only items (decision
// notices), while new subagent activity forces a rebuild on the next view.
func TestFSChildLocalNoticesSurviveIdleSwitch(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "task prompt"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)

	childIdx := len(m.sessions) - 1
	m.switchSession(childIdx)
	child := m.cur()
	if child.id != "task-1" || child.dirty {
		t.Fatalf("switch-in did not seed and clear dirty: id=%s dirty=%v", child.id, child.dirty)
	}
	m.addNotice("✓ you approved for scan", plainStyle)

	m.switchSession(0)
	m.switchSession(childIdx)
	if !hasNotice(m.cur().items, "approved") {
		t.Fatal("idle switch away/back dropped the child's local notice")
	}

	// New activity outside the TUI stream marks the transcript stale; the next
	// switch-in rebuilds from history, and the local notice rides along.
	m.switchSession(0)
	childAgent.convHistory = append(childAgent.convHistory, HistoryItem{Kind: "assistant", Text: "scanned 3 files"})
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_action", ID: "task-1", Action: "ReadFile"})
	m = next.(FSModel)
	if !m.sessionByID["task-1"].dirty {
		t.Fatal("subagent activity did not mark the child transcript stale")
	}
	m.switchSession(childIdx)
	if !transcriptHas(m.cur().items, "scanned 3 files") {
		t.Fatal("stale transcript was not rebuilt after subagent activity")
	}
	if !hasNotice(m.cur().items, "approved") {
		t.Fatal("the rebuild dropped the child's local notice")
	}
}

// A viewed child that is still running reseeds on the spinner tick; the
// permission notices and shell blocks the user sees exist only in the UI, so
// that rebuild must not wipe them.
func TestFSRunningChildLocalItemsSurviveReseed(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "task prompt"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	m.switchSession(len(m.sessions) - 1)
	if !m.cur().taskRunning {
		t.Fatal("the viewed child should still be running its task")
	}
	m.addNotice("✓ you approved rm -rf build for scan", plainStyle)
	m.cur().items = append(m.cur().items, &shellEchoItem{command: "git status"})

	childAgent.convHistory = append(childAgent.convHistory, HistoryItem{Kind: "assistant", Text: "scanned 3 files"})
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_action", ID: "task-1", Action: "ReadFile"})
	m = next.(FSModel)
	if !m.reseedPending {
		t.Fatal("a viewed child's action did not queue a reseed")
	}
	next, _ = m.Update(spinner.TickMsg{})
	m = next.(FSModel)

	if !transcriptHas(m.cur().items, "scanned 3 files") {
		t.Fatal("the running child's transcript was not reseeded from history")
	}
	if !hasNotice(m.cur().items, "approved") {
		t.Fatal("the reseed dropped the child's permission notice")
	}
	if !transcriptHas(m.cur().items, "git status") {
		t.Fatal("the reseed dropped the child's shell block")
	}
}

func hasNotice(items []transcriptItem, want string) bool {
	for _, it := range items {
		if n, ok := it.(*noticeItem); ok && strings.Contains(n.text, want) {
			return true
		}
	}
	return false
}

// transcriptHas reports whether any item renders text containing want.
func transcriptHas(items []transcriptItem, want string) bool {
	for _, it := range items {
		for _, line := range it.render(76) {
			if strings.Contains(ansi.Strip(line), want) {
				return true
			}
		}
	}
	return false
}

// Input typed into a child whose delegated task is still running waits for
// that task: recording it now would land a user message between the turn's
// tool calls and their results.
func TestFSEnterQueuesIntoRunningChild(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "task prompt"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	m.switchSession(len(m.sessions) - 1)

	m.textarea.SetValue("/cost")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(childAgent.recordedCommands) != 0 {
		t.Fatalf("slash output was recorded into a mid-task child: %v", childAgent.recordedCommands)
	}
	if q := m.cur().queued; len(q) != 1 || q[0] != "/cost" {
		t.Fatalf("queued = %v, want the command held until the task ends", q)
	}

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)
	if len(childAgent.recordedCommands) != 1 {
		t.Fatalf("the queued command did not run once the task ended: %v", childAgent.recordedCommands)
	}
	if len(m.cur().queued) != 0 {
		t.Errorf("queue not drained: %v", m.cur().queued)
	}
}

// A message queued on a child that finishes while another window is viewed
// still runs: nothing else drains a background session's queue.
func TestFSQueuedChildInputRunsAfterSwitchAway(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "task prompt"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	m.switchSession(1)
	m.textarea.SetValue("also check the tests")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m.switchSession(0)

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)
	child := m.sessionByID["task-1"]
	if len(child.queued) != 0 {
		t.Fatalf("queued input stranded on the background child: %v", child.queued)
	}
	if child.cancelTurn == nil || child.state != stateStreaming {
		t.Fatalf("no turn started for the queued input: state=%v", child.state)
	}
}

func TestFSQueuedSkillInvocationRunsAfterSwitchAway(t *testing.T) {
	childAgent := &stubAgent{
		mode:         "accept-edits",
		convHistory:  []HistoryItem{{Kind: "user", Text: "task prompt"}},
		slashPrompts: map[string]string{"review": "activated /review"},
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{
		mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent},
	}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	m.switchSession(1)
	m.textarea.SetValue(`/review "path with spaces"`)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m.switchSession(0)

	next, cmd := m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)
	if cmd == nil {
		t.Fatal("queued skill did not schedule a turn")
	}
	started := cmd()
	if batch, ok := started.(tea.BatchMsg); ok {
		for _, childCmd := range batch {
			if msg := childCmd(); msg != nil {
				if _, ok := msg.(agentStartedMsg); ok {
					started = msg
					break
				}
			}
		}
	}
	if _, ok := started.(agentStartedMsg); !ok {
		t.Fatalf("queued command produced %T, want agentStartedMsg", started)
	}
	if got := childAgent.resolvedSkills; len(got) != 1 || got[0] != `review|"path with spaces"` {
		t.Fatalf("ResolveSkill calls = %v", got)
	}
	if got := childAgent.turnPrompts; len(got) != 1 || got[0] != `resolved review "path with spaces"` {
		t.Fatalf("turn prompts = %v, want resolved skill prompt", got)
	}
	if transcriptHas(m.sessionByID["task-1"].items, "activated /review") {
		t.Error("background skill activation feedback appeared before the agent committed it")
	}
	m.sessionByID["task-1"].events = make(chan any)
	next, _ = m.Update(agentNoticeMsg{Content: "activated /review", Session: "task-1"})
	m = next.(FSModel)
	if !transcriptHas(m.sessionByID["task-1"].items, "activated /review") {
		t.Error("authoritative background skill activation feedback missing")
	}
}

// /clear runs on the root agent even from a child window, and that agent
// blocks on its own turn — refuse instead of freezing the whole UI.
func TestFSClearRefusedWhileRootTurnRuns(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)
	m.switchSession(1)
	m.sessions[0].events = make(chan any)

	m.textarea.SetValue("/clear")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.sessions) != 2 {
		t.Fatal("/clear reset the conversation while the root turn was still running")
	}
	if !hasNotice(m.cur().items, "still working") {
		t.Error("no notice explaining why /clear did nothing")
	}
}

// Interrupting a child's turn must not answer the requests other agents are
// still blocked on; only the interrupted session's are denied.
func TestFSChildInterruptKeepsRootConfirm(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	m.switchSession(1)
	m.state = stateStreaming
	m.sessions[0].events = make(chan any)
	m.cur().events = make(chan any)

	resp := make(chan ConfirmResult, 1)
	m.confirmQueue = []ConfirmRequestMsg{{Command: "make deploy", Session: rootSessionID, Result: resp}}
	model, _ := m.interruptTurn()
	m = model.(FSModel)

	select {
	case r := <-resp:
		t.Fatalf("interrupting the child answered the root's request: %+v", r)
	default:
	}
	if m.state != stateConfirm || m.confirm.session != rootSessionID {
		t.Fatalf("the root's parked request was not shown: state=%v session=%q", m.state, m.confirm.session)
	}
}

func TestFSPickerClosingReturnsToTheSettingsList(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.modelCatalog = []parallelworks.ModelEntry{{ID: "me:cheap/model"}}
	// The fourth "subagent" row is the subagent model.
	m = fsType(t, submitFS(t, m, "/settings"), "subagent")
	for range 4 {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*modelPickerSurface](t, m)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.host.owner() != nil || m.state != stateSettings {
		t.Fatalf("owner %T, state %v; want settings back", m.host.owner(), m.state)
	}
	// Settings comes back as it was left, its row showing the pick.
	if m.settingsPicker.query() != "subagent" || m.settingsPicker.cursor != 3 {
		t.Errorf("settings came back with query %q and cursor %d, want where it was left", m.settingsPicker.query(), m.settingsPicker.cursor)
	}
	if out := ansi.Strip(m.View().Content); !strings.Contains(out, "me:cheap/model") {
		t.Errorf("the subagent model row should show the pick:\n%s", out)
	}
}

// A modal opening while the agent list has the caret takes the keys back:
// otherwise x reads as "kill the highlighted subagent" inside the menu.
func TestFSAgentListYieldsKeysToModal(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)
	m.inAgentList = true
	m.switcherCursor = 1
	m.enterSettings()

	m = fsKey(t, m, tea.KeyPressMsg{Code: 'x', Text: "x"})
	if len(m.sessions) != 2 {
		t.Fatal("x killed a subagent while the settings menu was open")
	}
	if m.inAgentList {
		t.Error("the agent list kept the caret behind the modal")
	}
	if m.settingsPicker.query() != "x" {
		t.Errorf("settings filter = %q, want the key to reach the menu", m.settingsPicker.query())
	}
}

// Applying a numeric settings edit keeps the cursor on its row; sliding back
// to row 0 would put the next enter on the permission-mode cycle.
func TestFSSettingsCursorSurvivesNumericEdit(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m.enterSettings()

	row := -1
	for i, r := range m.filteredSettings() {
		if r.kind == rowNumberSubagentConcurrency {
			row = i
		}
	}
	m.settingsPicker.cursor = row
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	for _, r := range "12" {
		m = fsKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if stub.subConcurrency != 12 {
		t.Fatalf("concurrency = %d, want the typed 12", stub.subConcurrency)
	}
	if m.settingsPicker.cursor != row {
		t.Fatalf("cursor moved to %d after the edit, want %d", m.settingsPicker.cursor, row)
	}
	if stub.mode != "accept-edits" {
		t.Errorf("permission mode changed to %q", stub.mode)
	}
}

// Esc in a running child's window keeps the two-press clear flow for a typed
// draft; only an empty box stops the child.
func TestFSEscClearsDraftBeforeStoppingChild(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	m.switchSession(1)
	m.textarea.SetValue("half a prompt")

	esc := tea.KeyPressMsg{Code: tea.KeyEsc}
	m = fsKey(t, m, esc)
	if len(stub.stopped) != 0 || !m.clearArmed {
		t.Fatalf("first esc stopped the child instead of arming the clear: stopped=%v", stub.stopped)
	}
	m = fsKey(t, m, esc)
	if len(stub.stopped) != 0 || m.textarea.Value() != "" {
		t.Fatalf("second esc did not clear the draft: stopped=%v value=%q", stub.stopped, m.textarea.Value())
	}
	m = fsKey(t, m, esc)
	if len(stub.stopped) != 1 {
		t.Fatalf("esc at an empty prompt did not stop the child: stopped=%v", stub.stopped)
	}
}

// A multi-line action would render as one element spanning several rows,
// desynchronizing every click and search hit below it.
func TestFSSubagentActionFlattened(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_action", ID: "task-1", Action: "git worktree add\nfatal: already exists"})
	m = next.(FSModel)

	block := m.subBlocks["task-1"]
	if block == nil || len(block.actions) != 1 {
		t.Fatalf("block actions = %+v", block)
	}
	if strings.Contains(block.actions[0], "\n") {
		t.Errorf("action kept its newline: %q", block.actions[0])
	}
	if strings.Contains(m.sessionByID["task-1"].activity, "\n") {
		t.Errorf("switcher activity kept its newline: %q", m.sessionByID["task-1"].activity)
	}
	if len(m.lineOwner) != len(m.plainLines) {
		t.Errorf("owners (%d) and rendered lines (%d) diverged", len(m.lineOwner), len(m.plainLines))
	}
}

// Text committed while another window was viewed still counts as the turn's
// output: the empty-response notice is about the model, not the view.
func TestFSEmptyResponseNoticeTracksTheSession(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	events := make(chan any, 1)
	m.sessions[0].events = events
	m.state = stateStreaming
	m.switchSession(1)
	next, _ := m.Update(agentStreamChunkMsg{Content: "the answer", Session: rootSessionID})
	m = next.(FSModel)
	next, _ = m.Update(agentToolStartMsg{Name: "ReadFile", Session: rootSessionID})
	m = next.(FSModel)
	m.switchSession(0)
	next, _ = m.Update(agentTurnDoneMsg{Session: rootSessionID})
	m = next.(FSModel)

	if hasNotice(m.cur().items, "empty response from model") {
		t.Error("a turn whose text landed while another window was viewed reads as empty")
	}
}

// A resumed child's rerun updates the task block its transcript was rebuilt
// with, instead of leaving it on Done and appending a second one.
func TestFSResumedSubagentReusesHistoryBlock(t *testing.T) {
	root := &stubAgent{
		mode: "accept-edits",
		convHistory: []HistoryItem{
			{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"description":"scan repo","subagent_type":"Explore"}`},
			{Kind: "tool_result", Text: "found 3 issues"},
		},
		subagentInfos: []SubagentInfo{{ID: "task-1", Description: "scan repo"}},
		subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}},
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: root, ResumeHistory: true})
	m = sizedFS(t, m, 80, 24)
	if m.subBlocks["task-1"] == nil {
		t.Fatal("the resumed child did not claim its history-derived block")
	}
	before := countBlocks(m.sessions[0].items)

	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan repo"})
	m = next.(FSModel)
	if m.subBlocks["task-1"].done {
		t.Error("the rerun left the block reading Done")
	}
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "found 1 issue"})
	m = next.(FSModel)
	if got := countBlocks(m.sessions[0].items); got != before {
		t.Fatalf("task blocks = %d, want the original %d reused", got, before)
	}
	if m.subBlocks["task-1"].summary != "found 1 issue" {
		t.Errorf("block summary = %q, want the rerun's", m.subBlocks["task-1"].summary)
	}
}

func countBlocks(items []transcriptItem) int {
	n := 0
	for _, it := range items {
		if _, ok := it.(*subagentItem); ok {
			n++
		}
	}
	return n
}

// Stopping one child stops its task block too; the animation only runs for
// blocks that are not done, so an open one would freeze mid-frame.
func TestFSStopChildMarksItsBlock(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)

	m.stopSession(1)
	block := m.subBlocks["task-1"]
	if block == nil || !block.done || block.summary != "interrupted" {
		t.Fatalf("stopped child left its block spinning: %+v", block)
	}
}

// Reduce motion silences the switcher dot and the task blocks, not just the
// activity line.
func TestFSReduceMotionStopsSubagentAnimation(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", reduceMotion: true, subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_action", ID: "task-1", Action: "ReadFile"})
	m = next.(FSModel)

	if frame := m.subBlocks["task-1"].spinnerFrame; frame != "" {
		t.Errorf("task block stamped an animated frame %q", frame)
	}
	if blocks := m.animateRunningBlocks(); blocks != nil {
		t.Errorf("reduce motion still animates %d blocks", len(blocks))
	}
	if m.runningDot() != staticActivityGlyph {
		t.Error("switcher dot still animates under reduce motion")
	}
}

// The numeric edit box takes at most three digits, ignores everything that is
// not one, backspaces a digit at a time, and keeps the current value when the
// typed number is below the row's minimum.
func TestFSSettingsNumberInputGuards(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subConcurrency: 4}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m.enterSettings()
	m.settingsActivate(t.Context(), settingRow{kind: rowNumberSubagentConcurrency})

	for _, r := range "12x345" {
		m = fsKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if m.settingsEdit.Value() != "123" {
		t.Fatalf("edit value = %q, want three digits with the rest ignored", m.settingsEdit.Value())
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if m.settingsEdit.Value() != "12" {
		t.Fatalf("after backspace = %q, want 12", m.settingsEdit.Value())
	}

	m.settingsEdit.SetValue("0")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if stub.subConcurrency != 4 {
		t.Errorf("concurrency = %d, want the current value kept for an out-of-range number", stub.subConcurrency)
	}
}

// A model-controlled description is clipped to the width like its siblings,
// rather than being cut off at the terminal edge.
func TestSubagentBlockClipsDescription(t *testing.T) {
	block := &subagentItem{description: strings.Repeat("x", 200), done: true, summary: "ok", collapsed: true}
	lines := block.render(60)
	if w := ansi.StringWidth(lines[0]); w > 60 {
		t.Errorf("header is %d cells wide, want at most 60", w)
	}
	if !strings.Contains(ansi.Strip(lines[0]), "...") {
		t.Errorf("clipped header has no ellipsis: %q", ansi.Strip(lines[0]))
	}
}

func TestFSRetractDropsInterruptedResponse(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	next, _ := m.Update(agentStreamChunkMsg{Content: "half an ans"})
	m = next.(FSModel)
	retracted, _ := m.Update(agentRetractMsg{})
	m = retracted.(FSModel)

	if m.cur().streaming != nil {
		t.Fatalf("interrupted response left streaming: %+v", m.cur().streaming)
	}
	for _, it := range m.cur().items {
		if a, ok := it.(*assistantItem); ok {
			t.Fatalf("interrupted response left a transcript item: %q", a.raw)
		}
	}

	replayed, _ := m.Update(agentStreamChunkMsg{Content: "the whole answer"})
	m = replayed.(FSModel)
	if m.cur().streaming == nil || m.cur().streaming.raw != "the whole answer" {
		t.Fatalf("replacement response did not start clean: %+v", m.cur().streaming)
	}
}

const streamFenceHead = "# Plan\n\nHere is the plan.\n\nThe fix lives in `markdown.go`:\n\n"

// Text already rendered above a code block must not re-render as the block
// streams in. Rendering the message unformatted while a fence sits open makes
// the whole transcript flip between formatted and unformatted mid-response.
func TestStreamingFenceKeepsSettledTextStable(t *testing.T) {
	steps := []string{
		streamFenceHead,
		streamFenceHead + "```go\n",
		streamFenceHead + "```go\nfunc main() {\n",
		streamFenceHead + "```go\nfunc main() {\n\tfmt.Println(\"hi\")\n",
		streamFenceHead + "```go\nfunc main() {\n\tfmt.Println(\"hi\")\n}\n```\n",
	}
	var settled []string
	for i, raw := range steps {
		a := &assistantItem{raw: raw, streaming: true}
		renderAssistant(a, 60)
		lines := strings.Split(a.rendered, "\n")
		if i == 0 {
			settled = lines
			continue
		}
		if len(lines) < len(settled) {
			t.Fatalf("step %d: render shrank to %d lines, want at least %d", i, len(lines), len(settled))
		}
		for j := range settled {
			if lines[j] != settled[j] {
				t.Fatalf("step %d: settled line %d re-rendered\n old: %q\n new: %q", i, j, settled[j], lines[j])
			}
		}
	}
}

// Finalizing must not re-render the message either, or it flips one last time
// the moment the turn ends.
func TestStreamingFinalRenderSurvivesFinalize(t *testing.T) {
	const full = streamFenceHead + "```go\nfunc main() {\n\tfmt.Println(\"hi\")\n}\n```\n\nThat should do it.\n"

	streamed := &assistantItem{raw: full, streaming: true}
	renderAssistant(streamed, 60)
	finalized := &assistantItem{raw: full}
	renderAssistant(finalized, 60)

	if streamed.rendered != finalized.rendered {
		t.Fatalf("finalize re-rendered the message\n streaming: %q\n finalized: %q", streamed.rendered, finalized.rendered)
	}
}

// A message glamour cannot re-render within one tick paces itself back so
// repaints cannot queue faster than they complete.
func TestMarkdownTickBacksOffWithRenderCost(t *testing.T) {
	m := &FSModel{}
	if got := m.mdTickInterval(); got != mdTickFloor {
		t.Errorf("interval with no measured cost = %v, want %v", got, mdTickFloor)
	}
	m.mdCost = 20 * time.Millisecond
	if got := m.mdTickInterval(); got != 60*time.Millisecond {
		t.Errorf("interval at 20ms render = %v, want 60ms", got)
	}
	m.mdCost = 5 * time.Second
	if got := m.mdTickInterval(); got != mdTickCeiling {
		t.Errorf("interval at a 5s render = %v, want the %v ceiling", got, mdTickCeiling)
	}
}

// The composer is one synced text state across windows: a peer's keystrokes
// become the box's real value without echoing back, local typing mirrors out,
// and either window can edit or send.
func TestSharedComposerAcrossWindows(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	var mirrored []string
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, OnDraft: func(s string) { mirrored = append(mirrored, s) }})
	m = sizedFS(t, m, 80, 24)
	mirrored = nil

	// A peer draft lands as the box's real value and does not echo back.
	u, _ := m.Update(PeerDraftMsg{Text: "finish this thought"})
	m = u.(FSModel)
	if got := m.textarea.Value(); got != "finish this thought" {
		t.Fatalf("peer draft in box = %q, want the peer's text", got)
	}
	if len(mirrored) != 0 {
		t.Fatalf("applying a peer draft echoed %v back", mirrored)
	}

	// Enter sends it from this window; the reset mirrors out as an empty draft
	// so the author's box clears too.
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = u.(FSModel)
	execCmds(cmd)
	if len(agent.turnPrompts) != 1 || agent.turnPrompts[0] != "finish this thought" {
		t.Fatalf("enter on a peer draft submitted %v, want the peer's text", agent.turnPrompts)
	}
	if len(mirrored) != 1 || mirrored[0] != "" {
		t.Fatalf("submit mirrored %v, want one empty draft", mirrored)
	}

	// Typing continues the synced text and mirrors the whole value.
	mirrored = nil
	u, _ = m.Update(PeerDraftMsg{Text: "abc"})
	m = u.(FSModel)
	u, _ = m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = u.(FSModel)
	if got := m.textarea.Value(); got != "abcd" {
		t.Fatalf("typing on a peer draft = %q, want %q", got, "abcd")
	}
	if len(mirrored) != 1 || mirrored[0] != "abcd" {
		t.Fatalf("continuation mirrored %v, want the combined text", mirrored)
	}

	// A peer clearing their box clears this one.
	u, _ = m.Update(PeerDraftMsg{Text: ""})
	m = u.(FSModel)
	if m.textarea.Value() != "" {
		t.Fatalf("peer clear left %q in the box", m.textarea.Value())
	}

	// A foreign submit of the shared draft empties the box.
	u, _ = m.Update(PeerDraftMsg{Text: "abcdex"})
	m = u.(FSModel)
	u, _ = m.Update(ForeignMessageMsg{Session: RootSessionID, Text: "abcdex"})
	m = u.(FSModel)
	if m.textarea.Value() != "" {
		t.Fatal("a draft sent from another window must clear the box that held it")
	}
}

// A message typed in another window attached to the same session renders as a
// user message here, so both transcripts read the same.
func TestForeignMessageAppendsUserItem(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)

	u, _ := m.Update(ForeignMessageMsg{Session: RootSessionID, Text: "ghijkl"})
	m = u.(FSModel)

	items := m.sessions[0].items
	if len(items) == 0 {
		t.Fatal("no transcript item was appended")
	}
	last, ok := items[len(items)-1].(*userItem)
	if !ok || last.text != "ghijkl" {
		t.Fatalf("last item = %#v, want a userItem carrying the peer's message", items[len(items)-1])
	}
}

// The main conversation is not always the window on screen. Seeding through the
// view wiped the main transcript whenever a subagent was open over it, and
// appended the child's own history to itself a second time.
func TestHistoryChangedReseedsMainWhileAChildIsViewed(t *testing.T) {
	rootAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "the main conversation"}}}
	childAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "the child's own work"}}}

	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootAgent}), 80, 24)
	m.seedHistory(rootAgent.ConversationHistory())
	m.addNotice("  You approved rm -rf build", plainStyle)

	child := &agentSession{id: "task-1", name: "child", agent: childAgent, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID[child.id] = child
	m.switchSession(1)

	model, _ := m.Update(HistoryChangedMsg{Session: RootSessionID})
	got := model.(FSModel)

	if main := itemTexts(got, got.sessions[0]); !strings.Contains(main, "the main conversation") || !strings.Contains(main, "You approved rm -rf build") {
		t.Errorf("the main transcript lost content to a reseed aimed at the viewed window:\n%s", main)
	}
	if kid := itemTexts(got, child); strings.Count(kid, "the child's own work") != 1 {
		t.Errorf("the child's transcript was reseeded by the main conversation's event:\n%s", kid)
	}
}

// A record held to a turn's boundary announces itself from inside that turn, and
// nothing may reseed over a live stream. Nothing announces it twice, so the
// turn's end has to apply it.
func TestHistoryChangedDuringATurnIsAppliedWhenItEnds(t *testing.T) {
	rootAgent := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootAgent}), 80, 24)

	events := make(chan any, 1)
	m.sessions[0].events = events
	m.state = stateStreaming

	rootAgent.convHistory = []HistoryItem{{Kind: "user", Text: "a peer recorded /goal"}}
	model, _ := m.Update(HistoryChangedMsg{Session: RootSessionID})
	m = model.(FSModel)
	if got := itemTexts(m, m.sessions[0]); strings.Contains(got, "a peer recorded /goal") {
		t.Fatalf("the reseed ran over the live turn's stream:\n%s", got)
	}

	model, _ = m.Update(agentTurnDoneMsg{Session: rootSessionID, Content: "done", Iterations: 1})
	m = model.(FSModel)
	if got := itemTexts(m, m.sessions[0]); !strings.Contains(got, "a peer recorded /goal") {
		t.Errorf("the turn's end never applied the change announced during it:\n%s", got)
	}
}

// The event that announces a peer's /compact is the one that must drop the
// collapse choices: they are keyed by tool-call ordinal, which compaction
// renumbers, so keeping them expands blocks the user never touched.
func TestHistoryChangedAfterACompactDropsCollapseChoices(t *testing.T) {
	rootAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{
		{Kind: "assistant", Text: "looking"},
		{Kind: "tool_call", ToolName: "Read", ToolArgs: `{"file_path":"a.go"}`},
		{Kind: "tool_result", Text: "contents"},
		{Kind: "tool_call", ToolName: "Read", ToolArgs: `{"file_path":"b.go"}`},
		{Kind: "tool_result", Text: "contents"},
	}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootAgent}), 80, 24)
	m.seedHistory(rootAgent.ConversationHistory())
	m.sessions[0].collapse.set(blockRef{ordinal: 1}, false)

	rootAgent.convHistory = []HistoryItem{{Kind: "assistant", Text: "summary of the work so far"}}
	model, _ := m.Update(HistoryChangedMsg{Session: RootSessionID})
	if got := model.(FSModel).sessions[0].collapse; len(got.calls) != 0 {
		t.Errorf("a compacted history kept choices keyed by ordinals it renumbered: %v", got.calls)
	}
}

// Two children can share a task description, so reclaiming the blocks a reseed
// rebuilt has to consume each one: mapped by description alone, both children
// end up on a single block and interleave their updates into it.
func TestReclaimSubagentBlocksDoesNotShareOneBlockBetweenChildren(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)

	// What a reseed rebuilt: two blocks, same description.
	fresh := []*subagentItem{{description: "search the codebase"}, {description: "search the codebase"}}
	m.sessions[0].items = []transcriptItem{fresh[0], fresh[1]}
	// What the children still point at: the detached blocks from before the reseed.
	m.subBlocks = map[string]*subagentItem{
		"task-1": {description: "search the codebase"},
		"task-2": {description: "search the codebase"},
	}

	m.reclaimSubagentBlocks()

	if m.subBlocks["task-1"] == m.subBlocks["task-2"] {
		t.Fatal("both children were pointed at the same block, so their updates interleave")
	}
	// Landing on a distinct block is not enough: a child left on its pre-reseed
	// pointer patches a block the transcript no longer holds.
	for id, blk := range m.subBlocks {
		if blk != fresh[0] && blk != fresh[1] {
			t.Errorf("%s kept a block that is off the transcript, so its updates render nowhere", id)
		}
	}
}

// An in-band confirm can outlive the switcher row it names (a child dismissed
// while its request was in flight). Reaching for that row's event channel to
// keep pumping it took the whole window down.
func TestFSInbandConfirmForAGoneSessionDoesNotPanic(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)

	resp := make(chan ConfirmResult, 1)
	model, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Session: "task-gone", Result: resp, Done: make(chan struct{})})
	if got := model.(FSModel).state; got != stateConfirm {
		t.Errorf("state = %v, want the dialog to open for a request whose row is gone", got)
	}
}

func TestFSThinkingStreamsThenFoldsWhenAnswerStarts(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)
	// The activity line's random verb can itself be "Thinking".
	m.cur().turnWord = "Pondering"

	for _, chunk := range []string{"weighing ", "the options"} {
		next, _ := m.Update(agentReasoningMsg{Content: chunk, Session: rootSessionID})
		m = next.(FSModel)
	}
	th := m.cur().thinking
	if th == nil || !th.streaming || th.raw != "weighing the options" {
		t.Fatalf("thinking block not streaming: %+v", th)
	}
	if m.state != stateStreaming {
		t.Fatalf("state = %v, want streaming while the model thinks", m.state)
	}
	ticked, _ := m.Update(fsBatchTickMsg{})
	m = ticked.(FSModel)
	transcript := strings.Join(m.plainFull, "\n")
	if !strings.Contains(transcript, "weighing the options") {
		t.Fatalf("streaming thinking not shown:\n%s", transcript)
	}
	if strings.Contains(transcript, "Thinking") {
		t.Fatalf("a streaming block must not add a header under the activity line:\n%s", transcript)
	}

	next, _ := m.Update(agentStreamChunkMsg{Content: "the answer", Session: rootSessionID})
	m = next.(FSModel)
	ticked, _ = m.Update(fsBatchTickMsg{})
	m = ticked.(FSModel)
	if th.streaming || th.duration <= 0 {
		t.Fatalf("thinking block not folded after the answer started: %+v", th)
	}
	transcript = strings.Join(m.plainFull, "\n")
	if !strings.Contains(transcript, "Thought for") || !strings.Contains(transcript, "the answer") {
		t.Fatalf("folded thinking header or answer missing:\n%s", transcript)
	}
	if strings.Contains(transcript, "weighing the options") {
		t.Fatalf("folded thinking still shows its body:\n%s", transcript)
	}

	m.setVerbose(true)
	m.rebuild()
	if transcript := strings.Join(m.plainFull, "\n"); !strings.Contains(transcript, "weighing the options") {
		t.Fatalf("ctrl+o did not expand the thinking body:\n%s", transcript)
	}
}

func TestFSThinkingBlockPerRequest(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	next, _ := m.Update(agentReasoningMsg{Content: "first request"})
	m = next.(FSModel)
	next, _ = m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"ls"}`})
	m = next.(FSModel)
	if m.cur().thinking != nil {
		t.Fatal("tool start did not close the request's thinking block")
	}
	next, _ = m.Update(agentToolEndMsg{Name: "Bash", Result: "ok"})
	m = next.(FSModel)
	next, _ = m.Update(agentReasoningMsg{Content: "second request"})
	m = next.(FSModel)

	var blocks []*thinkingItem
	for _, it := range m.cur().items {
		if th, ok := it.(*thinkingItem); ok {
			blocks = append(blocks, th)
		}
	}
	if len(blocks) != 2 || blocks[0].streaming || !blocks[1].streaming {
		t.Fatalf("want a folded block then a streaming one, got %+v", blocks)
	}
}

func TestFSRetractDropsThinking(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	next, _ := m.Update(agentReasoningMsg{Content: "half a thought"})
	m = next.(FSModel)
	next, _ = m.Update(agentStreamChunkMsg{Content: "half an ans"})
	m = next.(FSModel)
	retracted, _ := m.Update(agentRetractMsg{})
	m = retracted.(FSModel)

	if m.cur().thinking != nil {
		t.Fatalf("interrupted thinking left in flight: %+v", m.cur().thinking)
	}
	for _, it := range m.cur().items {
		if th, ok := it.(*thinkingItem); ok {
			t.Fatalf("interrupted thinking left a transcript item: %q", th.raw)
		}
	}
}

func TestFSSeedHistoryRendersThinkingFolded(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.seedHistory([]HistoryItem{
		{Kind: "user", Text: "why?"},
		{Kind: "thinking", Text: "because of the invariant"},
		{Kind: "assistant", Text: "Because."},
	})
	m.rebuild()

	transcript := strings.Join(m.plainFull, "\n")
	if !strings.Contains(transcript, "Thinking") || !strings.Contains(transcript, "Because.") {
		t.Fatalf("resumed thinking header or answer missing:\n%s", transcript)
	}
	if strings.Contains(transcript, "because of the invariant") {
		t.Fatalf("resumed thinking should start folded:\n%s", transcript)
	}

	m.setVerbose(true)
	m.rebuild()
	if transcript := strings.Join(m.plainFull, "\n"); !strings.Contains(transcript, "because of the invariant") {
		t.Fatalf("ctrl+o did not expand the resumed thinking:\n%s", transcript)
	}
}

func TestReadNextAgentEventMapsReasoning(t *testing.T) {
	ch := make(chan any, 1)
	ch <- testStreamEvent{typ: "reasoning", content: "hmm"}
	msg, ok := readNextAgentEvent(ch, rootSessionID)().(agentReasoningMsg)
	if !ok || msg.Content != "hmm" || msg.Session != rootSessionID {
		t.Fatalf("reasoning event mapped to %#v", msg)
	}
}

// Steering emits user_note, which the TUI draws itself; returning nil for it
// would stop the pump and leave the turn showing as running for good.
func TestReadNextAgentEventSkipsEventsItDoesNotRender(t *testing.T) {
	ch := make(chan any, 2)
	ch <- testStreamEvent{typ: "user_note", content: "also the tests"}
	ch <- testStreamEvent{typ: "chunk", content: "ok"}
	msg, ok := readNextAgentEvent(ch, rootSessionID)().(agentStreamChunkMsg)
	if !ok || msg.Content != "ok" {
		t.Fatalf("the event after user_note mapped to %#v", msg)
	}
}

type testStreamEvent struct {
	typ     string
	content string
}

func (e testStreamEvent) GetType() string      { return e.typ }
func (e testStreamEvent) GetContent() string   { return e.content }
func (e testStreamEvent) GetName() string      { return "" }
func (e testStreamEvent) GetArgs() string      { return "" }
func (e testStreamEvent) GetResult() string    { return "" }
func (e testStreamEvent) GetIsError() bool     { return false }
func (e testStreamEvent) GetIters() int        { return 0 }
func (e testStreamEvent) GetID() string        { return "" }
func (e testStreamEvent) GetBackground() bool  { return false }
func (e testStreamEvent) GetColor() string     { return "" }
func (e testStreamEvent) GetAgentType() string { return "" }
func (e testStreamEvent) GetInterim() bool     { return false }
func (e testStreamEvent) GetStartLine() int    { return 0 }
func (e testStreamEvent) GetInterrupted() bool { return false }

func TestFSThinkingDurationCountsFromRequestStart(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)
	m.cur().requestStart = time.Now().Add(-5 * time.Second)

	next, _ := m.Update(agentReasoningMsg{Content: "summary arriving in a burst"})
	m = next.(FSModel)
	th := m.cur().thinking
	_, _ = m.Update(agentStreamChunkMsg{Content: "the answer"})

	if th.duration < 5*time.Second {
		t.Fatalf("duration = %v, want at least the wait since the request started", th.duration)
	}
	if got := th.label(); !strings.HasPrefix(got, "Thought for 5s") {
		t.Fatalf("label = %q", got)
	}
}

func TestFSThinkingOpensBeforeAnySummaryText(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	next, _ := m.Update(agentReasoningMsg{Content: ""})
	m = next.(FSModel)
	th := m.cur().thinking
	if th == nil || !th.streaming {
		t.Fatalf("empty reasoning signal did not open a thinking block: %+v", th)
	}
	if lines := th.render(76); len(lines) != 0 {
		t.Fatalf("an open block with no summary yet must render nothing, got %q", lines)
	}
	before := len(m.plainFull)
	m.rebuild()
	if len(m.plainFull) != before {
		t.Fatalf("an empty block changed the transcript height from %d to %d", before, len(m.plainFull))
	}

	next, _ = m.Update(agentReasoningMsg{Content: "the summary"})
	m = next.(FSModel)
	if m.cur().thinking != th || th.raw != "the summary" {
		t.Fatalf("summary text did not land in the open block: %+v", m.cur().thinking)
	}
	if lines := th.render(76); len(lines) != 1 || !strings.Contains(ansi.Strip(lines[0]), "the summary") {
		t.Fatalf("streaming block should show only its body, got %q", lines)
	}

	_, _ = m.Update(agentStreamChunkMsg{Content: "the answer"})
	if th.streaming || !strings.HasPrefix(th.label(), "Thought for") {
		t.Fatalf("block did not fold when the answer started: %+v", th)
	}
}

func TestFSThinkingRendersMarkdown(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	next, _ := m.Update(agentReasoningMsg{Content: "**Formulating** a plan"})
	m = next.(FSModel)
	ticked, _ := m.Update(fsBatchTickMsg{})
	m = ticked.(FSModel)
	transcript := strings.Join(m.plainFull, "\n")
	if !strings.Contains(transcript, "Formulating a plan") || strings.Contains(transcript, "**") {
		t.Fatalf("streaming reasoning should render its markdown:\n%s", transcript)
	}

	next, _ = m.Update(agentStreamChunkMsg{Content: "the answer"})
	m = next.(FSModel)
	m.setVerbose(true)
	m.rebuild()
	transcript = strings.Join(m.plainFull, "\n")
	if !strings.Contains(transcript, "Formulating a plan") || strings.Contains(transcript, "**") {
		t.Fatalf("folded reasoning should keep its rendered markdown:\n%s", transcript)
	}

	m = NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.seedHistory([]HistoryItem{{Kind: "thinking", Text: "**Mapping** the units"}})
	m.setVerbose(true)
	m.rebuild()
	if transcript := strings.Join(m.plainFull, "\n"); !strings.Contains(transcript, "Mapping the units") || strings.Contains(transcript, "**") {
		t.Fatalf("resumed reasoning should render its markdown:\n%s", transcript)
	}
}

// TestFSArrowsWalkWrappedRowsBeforeHistory: ↑/↓ move through every visual row of a
// draft, soft-wrapped ones included, before reaching history or the agent list.
func TestFSArrowsWalkWrappedRowsBeforeHistory(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", history: []string{"older"}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 40, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	up := tea.KeyPressMsg{Code: tea.KeyUp}
	down := tea.KeyPressMsg{Code: tea.KeyDown}
	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }

	draft := strings.Repeat("x", 90) + "\nsecond"
	m.textarea.SetValue(draft)
	press(up)
	li := m.textarea.LineInfo()
	if m.textarea.Line() != 0 || li.Height < 2 || li.RowOffset != li.Height-1 {
		t.Fatalf("↑ from the second line should land on the last row of the wrapped first line, got line=%d row=%d/%d", m.textarea.Line(), li.RowOffset, li.Height)
	}
	for range li.Height - 1 {
		press(up)
		if m.textarea.Value() != draft {
			t.Fatalf("↑ inside the wrapped first line recalled history: %q", m.textarea.Value())
		}
	}
	if !m.cursorOnFirstRow() {
		t.Fatalf("↑×%d did not reach the first row, got line=%d row=%d", li.Height-1, m.textarea.Line(), m.textarea.LineInfo().RowOffset)
	}
	press(up)
	if m.textarea.Value() != "older" || m.textarea.Column() != len("older") {
		t.Fatalf("↑ from the first row should recall history with the cursor at the end, got %q col=%d", m.textarea.Value(), m.textarea.Column())
	}

	press(down)
	if m.textarea.Value() != draft || m.textarea.Line() != 0 || m.textarea.Column() != 0 {
		t.Fatalf("↓ should restore the draft with the cursor at the start, got %q line=%d col=%d", m.textarea.Value(), m.textarea.Line(), m.textarea.Column())
	}
	for i := 0; !m.cursorOnLastRow(); i++ {
		if i > 10 {
			t.Fatalf("↓ never reached the last row, stuck at line=%d row=%d", m.textarea.Line(), m.textarea.LineInfo().RowOffset)
		}
		press(down)
		if m.inAgentList || m.textarea.Value() != draft {
			t.Fatalf("↓ inside the draft left the input: inList=%v value=%q", m.inAgentList, m.textarea.Value())
		}
	}
	press(down)
	if !m.inAgentList || m.textarea.Value() != draft {
		t.Fatalf("↓ from the last row should enter the agent list with the draft kept, got inList=%v value=%q", m.inAgentList, m.textarea.Value())
	}
}

// TestFSRecallScrollsToCursor: recalling an entry taller than the input box scrolls
// to the cursor, so ↑ shows where typing lands and not the entry's first rows.
func TestFSRecallScrollsToCursor(t *testing.T) {
	tall := strings.Repeat("line\n", maxInputHeight*2) + "end"
	stub := &stubAgent{mode: "accept-edits", history: []string{tall}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 40, 24)

	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	m = next.(FSModel)

	if m.textarea.Value() != tall {
		t.Fatalf("↑ did not recall the tall entry, got %q", m.textarea.Value())
	}
	top, h := m.textarea.ScrollYOffset(), m.textarea.Height()
	if row := m.textarea.Line(); row < top || row > top+h-1 {
		t.Fatalf("cursor row %d is outside the visible rows [%d,%d]", row, top, top+h-1)
	}
}

func TestFSInputClickMovesCaret(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.textarea.SetValue("fix the bug")
	m.relayout()
	y := m.inputBoxTop + 1

	click, _ := m.Update(tea.MouseClickMsg{X: inputPromptWidth + 4, Y: y, Button: tea.MouseLeft})
	m = click.(FSModel)
	rel, _ := m.Update(tea.MouseReleaseMsg{X: inputPromptWidth + 4, Y: y, Button: tea.MouseLeft})
	m = rel.(FSModel)

	if got := m.textarea.Column(); got != 4 {
		t.Errorf("caret column = %d, want 4", got)
	}
	m.textarea.InsertString("X")
	if got := m.textarea.Value(); got != "fix Xthe bug" {
		t.Errorf("value after typing = %q, want %q", got, "fix Xthe bug")
	}
}

func TestFSInputClickMovesCaretOnWrappedRow(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.textarea.SetValue("first line\nsecond line")
	m.relayout()
	if m.inputBoxLines != 2 {
		t.Fatalf("inputBoxLines = %d, want 2", m.inputBoxLines)
	}
	y := m.inputBoxTop + 2 // second textarea row

	click, _ := m.Update(tea.MouseClickMsg{X: inputPromptWidth + 6, Y: y, Button: tea.MouseLeft})
	m = click.(FSModel)
	rel, _ := m.Update(tea.MouseReleaseMsg{X: inputPromptWidth + 6, Y: y, Button: tea.MouseLeft})
	m = rel.(FSModel)

	if got := m.textarea.Line(); got != 1 {
		t.Errorf("caret line = %d, want 1", got)
	}
	if got := m.textarea.Column(); got != 6 {
		t.Errorf("caret column = %d, want 6", got)
	}
}
