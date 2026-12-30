package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func sizedFS(t *testing.T, m FSModel, w, h int) FSModel {
	t.Helper()
	updated, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return updated.(FSModel)
}

// surfaceTop is the screen row of a footer surface's first line, under the host's rule.
func surfaceTop(m FSModel) int { return m.transcript.vp.Height() + 1 }

// pickerRowY is the absolute screen row of a footer picker's row at the given
// item offset, mirroring the click mapping (the "↑ more" hint shifts rows down).
func pickerRowY(m FSModel, moreAbove, offset int) int {
	y := surfaceTop(m) + searchPickerFirstRow()
	if moreAbove > 0 {
		y++
	}
	return y + offset
}

func TestFSViewSetsWindowTitle(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})

	if got := m.View().WindowTitle; got != "piko" {
		t.Fatalf("window title = %q, want piko", got)
	}
}

// The label is what tells two piko tabs apart.
func TestFSViewWindowTitleNamesTheSession(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionLabel: "Session lease takeover"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})

	if got := m.View().WindowTitle; got != "Session lease takeover" {
		t.Fatalf("window title = %q, want the session label", got)
	}
}

func TestFSViewWindowTitleNamesTheAgentsList(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionLabel: "Session lease takeover"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 100, 30)
	steps := []struct {
		key  tea.KeyPressMsg
		want string
	}{
		{tea.KeyPressMsg{Code: tea.KeyLeft}, "pw agents"},
		{tea.KeyPressMsg{Code: 'o', Text: "o"}, "pw agents"},
		{tea.KeyPressMsg{Code: tea.KeyEscape}, "pw agents"},
		{tea.KeyPressMsg{Code: tea.KeyEscape}, "Session lease takeover"},
	}
	for i, s := range steps {
		updated, _ := m.Update(s.key)
		m = updated.(FSModel)
		if got := m.View().WindowTitle; got != s.want {
			t.Fatalf("step %d: window title = %q, want %q", i, got, s.want)
		}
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

func TestFSClaudeModelShowsItsNameInStatusLineNotReplies(t *testing.T) {
	agent := &stubAgent{model: "claude-code/default", modelName: "Opus 5.5", effort: "high"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 100, 24)
	if line := ansi.Strip(m.statusLine()); !strings.Contains(line, "Opus 5.5 high") || strings.Contains(line, "claude-code/") {
		t.Fatalf("status line %q, want the model's name in place of its ID", line)
	}
	m.appendStreamTo(m.cur(), "Fixed the parser.")
	if text := rootTranscriptText(m); strings.Contains(text, "Opus 5.5") || strings.Contains(text, "claude-code/") {
		t.Fatalf("transcript %q, want the reply with no model line over it", text)
	}
}

// An overflowing status line is clipped by View() with no ellipsis, silently
// losing its tail, so the line has to fit the terminal at every width.
func TestFSStatusLineFitsEveryWidth(t *testing.T) {
	for w := 0; w <= 120; w++ {
		agent := &stubAgent{mode: "accept-edits", effort: "high", toolCallingMode: "emulated", remoteControl: true}
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, SessionWorkspace: "/ws/core"}), w, 24)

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
	agent := &stubAgent{mode: "accept-edits", remoteControl: true, remoteTunnel: &serverapi.RemoteTunnel{State: serverapi.RemoteTunnelConnected}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
	if line := ansi.Strip(m.statusLine()); !strings.HasSuffix(line, "  /rc") {
		t.Errorf("status line = %q, want a bare /rc at its right end", line)
	}
	if row := ansi.Strip(m.permissionLine()); strings.Contains(row, "/rc") {
		t.Errorf("permission row = %q, want /rc only on the status line", row)
	}
}

// A session the web app can't reach says so after /rc; a bare /rc means it can.
func TestStatusLineRemoteControlBadgeFollowsTheTunnel(t *testing.T) {
	tunnel := func(state, detail string) *serverapi.RemoteTunnel {
		return &serverapi.RemoteTunnel{State: state, Detail: detail}
	}
	for _, tc := range []struct {
		name   string
		mode   string
		tunnel *serverapi.RemoteTunnel
		want   string
	}{
		{"connected", "accept-edits", tunnel(serverapi.RemoteTunnelConnected, ""), "/rc"},
		{"connecting", "accept-edits", tunnel(serverapi.RemoteTunnelConnecting, ""), "/rc connecting"},
		{"reconnecting", "accept-edits", tunnel(serverapi.RemoteTunnelConnecting, "reconnecting"), "/rc connecting"},
		{"refused", "accept-edits", tunnel(serverapi.RemoteTunnelOff, "rejected; retrying in 4m0s"), "/rc offline"},
		{"offline outranks view-only", "bypass-permissions", tunnel(serverapi.RemoteTunnelOff, ""), "/rc offline"},
		{"above the ceiling", "bypass-permissions", tunnel(serverapi.RemoteTunnelConnected, ""), "/rc view-only"},
		{"no tunnel to report", "accept-edits", nil, "/rc ?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &stubAgent{mode: tc.mode, remoteControl: true, remoteTunnel: tc.tunnel}
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 100, 24)
			if line := ansi.Strip(m.statusLine()); !strings.HasSuffix(line, "  "+tc.want) {
				t.Errorf("status line = %q, want it to end in %q", line, tc.want)
			}
		})
	}

	off := &stubAgent{mode: "accept-edits", remoteTunnel: tunnel(serverapi.RemoteTunnelOff, "")}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: off}), 100, 24)
	if line := ansi.Strip(m.statusLine()); strings.Contains(line, "/rc") {
		t.Errorf("status line = %q, want no badge while remote control is off", line)
	}
}

// Narrowing sheds the cycle hint, then the key hint, before the mode, which carries live
// state; the model row cuts its tail and shows it was cut.
func TestFSFooterShedsHintsThenTruncates(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}, SessionWorkspace: "/ws/core"})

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

	m.cur().beginTurn(func() {})
	if got := m.View().MouseMode; got != tea.MouseModeAllMotion {
		t.Errorf("streaming MouseMode = %v, want AllMotion", got)
	}
	m.cur().endTurn()

	// Every overlay picker enables click/wheel/hover selection (AllMotion so hover
	// motion is reported without a button held).
	if got := askOnScreen(t, m, AskUserRequestMsg{Questions: oneQuestion("which?")}).View().MouseMode; got != tea.MouseModeAllMotion {
		t.Errorf("ask MouseMode = %v, want AllMotion", got)
	}
	if got := submitFS(t, m, "/settings").View().MouseMode; got != tea.MouseModeAllMotion {
		t.Errorf("settings MouseMode = %v, want AllMotion", got)
	}

	// The permission dialog reports the wheel only: approving is a keystroke,
	// never a hover or click.
	if got := confirmOnScreen(t, m, ConfirmRequestMsg{Command: "rm -rf build"}).View().MouseMode; got != tea.MouseModeCellMotion {
		t.Errorf("confirm MouseMode = %v, want CellMotion", got)
	}

	// With clicks off nothing hovers, so only the wheel and drags report.
	m.mouseClicks = false
	if got := m.View().MouseMode; got != tea.MouseModeCellMotion {
		t.Errorf("clicks-off MouseMode = %v, want CellMotion", got)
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
	listY := m.transcript.vp.Height() + 3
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
	m.catalog.models = make([]parallelworks.ModelEntry, 30)
	for i := range m.catalog.models {
		m.catalog.models[i] = parallelworks.ModelEntry{ID: fmt.Sprintf("org:OpenAI/m%d", i), Provider: &openai}
	}
	m = submitFS(t, m, "/model")
	p := requireSurface[*modelPickerSurface](t, m)
	m.transcript.follow = true
	m.rebuild()
	m.relayout()
	bottom := m.transcript.vp.YOffset()
	if bottom == 0 {
		t.Fatal("need a scrolled transcript; YOffset is 0")
	}

	// Wheel over the footer list scrolls the list window, leaving the transcript put.
	list, _ := m.Update(tea.MouseWheelMsg{Y: m.transcript.vp.Height() + 3, Button: tea.MouseWheelDown})
	m = list.(FSModel)
	if p.scroll == 0 {
		t.Error("wheel over list did not scroll the list window")
	}
	if m.transcript.vp.YOffset() != bottom {
		t.Errorf("wheel over list scrolled the transcript (%d → %d)", bottom, m.transcript.vp.YOffset())
	}

	// Wheel over the transcript scrolls the chat, leaving the list window put.
	scroll := p.scroll
	chat, _ := m.Update(tea.MouseWheelMsg{Y: 0, Button: tea.MouseWheelUp})
	m = chat.(FSModel)
	if m.transcript.vp.YOffset() >= bottom {
		t.Errorf("wheel over transcript did not scroll up (%d → %d)", bottom, m.transcript.vp.YOffset())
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
	listY := m.transcript.vp.Height() + 3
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

func TestFSViewNeverExceedsBounds(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	for _, dim := range [][2]int{{80, 24}, {40, 12}, {120, 40}, {30, 8}} {
		w, h := dim[0], dim[1]
		m = sizedFS(t, m, w, h)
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
	body := (&userItem{text: long}).render(40)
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
	command, args := "/reviewed", "high --fix https://github.com/example/repo/pull/19630"
	text := command + " " + args
	body := strings.Join(messageBandLines(text, 120), "\n")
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

	for _, plain := range []string{"cat /usr/local/bin/pw", "either/or", "https://github.com/example/repo"} {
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
	req := AskUserRequestMsg{Questions: []AskQuestion{{
		Header:   "Choosing an authentication and authorization approach",
		Question: "Which authentication and authorization strategy should we adopt for this multi-tenant deployment?",
		Options: []AskOption{{
			Label:       "Delegate every request to the upstream identity provider over OAuth",
			Description: "Slower but avoids storing any long-lived credentials on our side",
		}},
	}}}
	m = askOnScreen(t, m, req)

	lines := strings.Split(m.View().Content, "\n")
	for i, ln := range lines {
		if w := ansi.StringWidth(ln); w > 40 {
			t.Errorf("ask line %d width %d exceeds 40: %q", i, w, ansi.Strip(ln))
		}
	}
	squashed := squashSpace(ansi.Strip(strings.Join(lines, "\n")))
	q := req.Questions[0]
	for _, want := range []string{q.Header, q.Question, q.Options[0].Label, q.Options[0].Description} {
		if !strings.Contains(squashed, squashSpace(want)) {
			t.Errorf("wrapped ask output dropped %q; got:\n%s", want, squashed)
		}
	}
}

func TestFSConfirmWrapsLongCommand(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 44, 24)
	req := ConfirmRequestMsg{
		Reason:  "This rewrites the entire repository history so it needs explicit approval before it runs",
		Command: "git filter-branch --force --index-filter cat --prune-empty --tag-name-filter cat -- --all",
	}
	m = confirmOnScreen(t, m, req)

	lines := strings.Split(m.View().Content, "\n")
	for i, ln := range lines {
		if w := ansi.StringWidth(ln); w > 44 {
			t.Errorf("confirm line %d width %d exceeds 44: %q", i, w, ansi.Strip(ln))
		}
	}
	squashed := squashSpace(ansi.Strip(strings.Join(lines, "\n")))
	for _, want := range []string{req.Reason, req.Command} {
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
	var cmd strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&cmd, "echo \"=== %d ===\"; ls /workspaces/core/packages;\n", i)
	}
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: cmd.String(), Reason: "command is destructive"})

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
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "echo safe\n\x1b[2J\x1b[Hrm -rf /"})

	// The panel's own styling is escape codes; only the command's are the bug.
	body := confirmShown(m).view(80, m.host.budget(24))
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
		{"rm -rf build", "recursive or forced deletion with rm", confirmDeny},
		{"ReadFile /tmp/x", "MCP tool", confirmDeny},
		{"ReadFile /tmp/x", serverapi.OutsideFileConfirmReason, confirmAllowDir},
		{"cp x /tmp/x", serverapi.OutsideWriteConfirmReason + `: "/tmp/x" is not under "/ws"`, confirmDeny},
		{"go test ./...", permissions.ShellConfirmReason, confirmAllowRules},
		{"make help", "read-only mode: make is not a known read-only command", confirmAllowRules},
		{"echo $(x)", permissions.ShellConfirmReason, confirmDeny},
	}
	for _, c := range cases {
		want := []confirmRow{confirmAllow, confirmDeny, confirmFeedback}
		if c.second != confirmDeny {
			want = []confirmRow{confirmAllow, c.second, confirmDeny, confirmFeedback}
		}
		// Through Update, so the picker is sized after the reason lands.
		updated, _ := approvalFS(t).Update(ConfirmRequestMsg{Command: c.command, Reason: c.reason, Result: make(chan ConfirmResult, 1)})
		p := requireSurface[*confirmPrompt](t, updated.(FSModel))
		if rows := p.rows(); !slices.Equal(rows, want) {
			t.Errorf("rows() for %q / %q = %v, want %v", c.command, c.reason, rows, want)
		}
		if p.picker.count != len(want) {
			t.Errorf("picker for %q / %q holds %d rows, want %d", c.command, c.reason, p.picker.count, len(want))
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
	return model.(FSModel), res
}

func TestFSConfirmRuleFieldEditsAndSaves(t *testing.T) {
	m, res := ruleRowFS(t, "make --version")
	if got := confirmShown(m).rowLabel(confirmAllowRules); got != confirmRuleLead+"make *" {
		t.Fatalf("seeded row = %q", got)
	}
	for _, r := range " -k" {
		model, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = model.(FSModel)
	}
	if got := confirmShown(m).rules.Value(); got != "make * -k" {
		t.Fatalf("typing on the rule row must edit the field, j/k included: %q", got)
	}
	for range 3 {
		model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
		m = model.(FSModel)
	}
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = model.(FSModel)
	if got := <-res; !slices.Equal(got.AllowRules, []string{"Bash(make *)"}) || !got.Allowed {
		t.Errorf("enter answered %+v", got)
	}
	if m.host.prompting() {
		t.Error("the dialog must close once the rules are answered")
	}
}

func TestFSConfirmRuleFieldRefusesARuleCopiedFromAHiddenCharactersName(t *testing.T) {
	filler := string(rune(0x3164))
	m, res := ruleRowFS(t, "make --version"+filler)
	confirmShown(m).rules.SetValue("make --version‹U+3164›")
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = model.(FSModel)
	if confirmShown(m) == nil || len(res) != 0 {
		t.Fatal("a rule matching the command as shown, not as it runs, must keep the dialog open")
	}
}

func TestFSConfirmRuleFieldRefusesRulesThatMissTheCommand(t *testing.T) {
	m, res := ruleRowFS(t, "make --version")
	confirmShown(m).rules.SetValue("git status *")
	model, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = model.(FSModel)
	if confirmShown(m) == nil || len(res) != 0 {
		t.Fatal("a rule that does not cover the command must keep the dialog open")
	}
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "does not cover any part of this command") {
		t.Errorf("the panel must say why the rule was refused:\n%s", view)
	}
	confirmShown(m).rules.SetValue("")
	model, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := <-res; !got.Allowed || got.AllowRules != nil {
		t.Errorf("an empty field must answer a plain allow, got %+v", got)
	}
	if model.(FSModel).host.prompting() {
		t.Error("the dialog must close on a plain allow")
	}
}

func TestFSConfirmRuleFieldTakesPasteAndScrolls(t *testing.T) {
	m, _ := ruleRowFS(t, "make --version")
	model, _ := m.Update(tea.PasteMsg{Content: " run lint --filter=web"})
	m = model.(FSModel)
	if got, want := confirmShown(m).rules.Value(), "make * run lint --filter=web"; got != want {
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
	if lipgloss.Width(row) > 80 || strings.Contains(row, "make") {
		t.Errorf("the field must scroll the typed tail into view, not keep showing the seed: %q", row)
	}
}

func TestFSConfirmRowsSurviveAResize(t *testing.T) {
	updated, _ := approvalFS(t).Update(ConfirmRequestMsg{Command: "go test ./... && git status --short", Reason: permissions.ShellConfirmReason, Result: make(chan ConfirmResult, 1)})
	m := updated.(FSModel)
	p := requireSurface[*confirmPrompt](t, m)
	want := p.rows()
	if !slices.Contains(want, confirmAllowRules) {
		t.Fatalf("rows at 80 columns = %v, want the rule row", want)
	}
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 40, Height: 24})
	p = requireSurface[*confirmPrompt](t, updated.(FSModel))
	if rows := p.rows(); !slices.Equal(rows, want) || p.picker.count != len(want) {
		t.Errorf("rows after narrowing = %v (picker %d), want %v: the cursor would answer a different row", rows, p.picker.count, want)
	}
}

func TestFSConfirmSecondRowAnswersItsKind(t *testing.T) {
	cases := []struct {
		name    string
		command string
		reason  string
		want    ConfirmResult
	}{
		{"destructive", "rm -rf build", "recursive or forced deletion with rm", ConfirmResult{}},
		{
			"outside write",
			"cp build/report.txt /data/shared/report.txt",
			serverapi.OutsideWriteConfirmReason + `: "/data/shared/report.txt" is not under "/ws"`,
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
		p := newConfirmPrompt(ConfirmRequestMsg{Command: c.command, Reason: c.reason}, "", &stubAgent{mode: "accept-edits"})
		if got := confirmToolLabel("", c.command, c.reason); got != c.tool {
			t.Errorf("confirmToolLabel(%q, %q) = %q, want %q", c.command, c.reason, got, c.tool)
		}
		if got := p.rowLabel(confirmAllowDir); got != c.option {
			t.Errorf("rowLabel(confirmAllowDir) for %q = %q, want %q", c.command, got, c.option)
		}
		body := ansi.Strip(p.view(80, 22))
		if !strings.Contains(body, "Path          "+c.shown+"\n") {
			t.Errorf("view for %q does not show the path as %q:\n%s", c.command, c.shown, body)
		}
	}
}

func TestFSConfirmLabelsNotebookRun(t *testing.T) {
	if got := confirmToolLabel("", "print(1)", permissions.KernelConfirmReason); got != "NotebookRun" {
		t.Errorf("confirmToolLabel(kernel code) = %q, want NotebookRun", got)
	}
}

// A hook can force a prompt for any tool, so the dialog names the tool the request
// carries instead of guessing Bash from the command text.
func TestFSConfirmNamesTheRequestedTool(t *testing.T) {
	cases := []struct{ tool, command, field, allow, deny string }{
		{"Bash", "go test ./...", "Command", "Yes, allow this command", "No, deny this command"},
		{"NotebookRun", "df.describe()", "Code", "Yes, run this code", "No, don't run this code"},
		{"mcp__github__create_issue", `mcp__github__create_issue {"title":"x"}`, "Call", "Yes, allow this call", "No, deny this call"},
		{"WebFetch", `WebFetch {"url":"https://example.com"}`, "Call", "Yes, allow this call", "No, deny this call"},
	}
	for _, c := range cases {
		p := newConfirmPrompt(ConfirmRequestMsg{Tool: c.tool, Command: c.command, Reason: "requested by PreToolUse hook"}, "", &stubAgent{mode: "accept-edits"})
		body := ansi.Strip(p.view(100, 22))
		for _, want := range []string{"Tool          " + c.tool + "\n", fmt.Sprintf("%-14s", c.field) + c.command + "\n", c.allow, c.deny} {
			if !strings.Contains(body, want) {
				t.Errorf("%s prompt lacks %q:\n%s", c.tool, want, body)
			}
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

	tl := callNamed(m.cur().items, "Bash")
	if tl == nil || !tl.collapsed {
		t.Fatalf("large tool block should start collapsed: %+v", tl)
	}
	collapsedLines := len(tl.render(m.contentWidth()))

	k, _ := m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	m = k.(FSModel)
	if tl.collapsed {
		t.Error("ctrl+o did not expand the tool block")
	}
	if got := len(tl.render(m.contentWidth())); got <= collapsedLines {
		t.Errorf("expanded block (%d lines) not larger than collapsed (%d)", got, collapsedLines)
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
	if m.transcript.repaintedThisTurn {
		t.Fatal("turn start should clear repaintedThisTurn")
	}

	s, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"echo hi"}`})
	m = s.(FSModel)
	e, _ := m.Update(agentToolEndMsg{Name: "Bash", Result: "hi"})
	m = e.(FSModel)
	if !m.transcript.repaintedThisTurn {
		t.Error("first tool end of a turn should force a stray-write repaint")
	}
}

func TestFSStickyHeader(t *testing.T) {
	// With mouse clicks off, the pinned-header jump must still work.
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = append(m.cur().items,
		&userItem{text: "refactor the config loader"},
		&assistantItem{rendered: strings.Repeat("body line\n", 60)},
	)
	m.rebuild()

	m.transcript.vp.GotoTop()
	if h, anchor := m.transcript.stickyHeader(m.cur().items, m.contentWidth()); h != "" || anchor != -1 {
		t.Errorf("no header should pin at the top, got %q anchor=%d", ansi.Strip(h), anchor)
	}

	m.transcript.vp.GotoBottom()
	h, anchor := m.transcript.stickyHeader(m.cur().items, m.contentWidth())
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
	if m.transcript.vp.YOffset() != anchor {
		t.Errorf("click did not scroll to the message start: offset=%d anchor=%d", m.transcript.vp.YOffset(), anchor)
	}
	if m.transcript.follow {
		t.Error("scrolling to the pinned message should leave the tail")
	}
	if _, a := m.transcript.stickyHeader(m.cur().items, m.contentWidth()); a != -1 {
		t.Errorf("header should clear once its message is in view, anchor=%d", a)
	}
}

func TestFSJumpToBottom(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	for range 40 {
		m.cur().items = append(m.cur().items, &noticeItem{text: "filler line", style: lipgloss.NewStyle()})
	}
	m.rebuild()

	up, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m = up.(FSModel)
	if !m.transcript.scrolledUp() {
		t.Fatal("pgup did not leave the tail")
	}
	pill := strings.TrimSpace(jumpPillLabel)
	if !strings.Contains(ansi.Strip(m.View().Content), pill) {
		t.Error("jump pill not shown while scrolled up")
	}

	k, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
	m = k.(FSModel)
	if !m.transcript.follow || !m.transcript.vp.AtBottom() {
		t.Errorf("ctrl+end did not re-follow the tail: follow=%v atBottom=%v", m.transcript.follow, m.transcript.vp.AtBottom())
	}
	if strings.Contains(ansi.Strip(m.View().Content), pill) {
		t.Error("jump pill still shown after ctrl+end")
	}

	up2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m = up2.(FSModel)
	click, _ := m.Update(tea.MouseClickMsg{X: m.jumpPillPad() + 1, Y: m.transcript.vp.Height(), Button: tea.MouseLeft})
	m = click.(FSModel)
	if !m.transcript.follow || !m.transcript.vp.AtBottom() {
		t.Error("clicking the pill did not re-follow the tail")
	}
}

func repaints(cmd tea.Cmd) bool {
	return slices.Contains(drainBatch(cmd), tea.ClearScreen())
}

// A stray terminal write can strand the jump pill on screen, which the renderer's diff never repaints.
func TestFSReturningToTheTailRepaintsTheScreen(t *testing.T) {
	scrolledUp := func(t *testing.T) FSModel {
		t.Helper()
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
		for range 40 {
			m.cur().items = append(m.cur().items, &noticeItem{text: "filler line", style: lipgloss.NewStyle()})
		}
		m.rebuild()
		next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
		m = next.(FSModel)
		if !m.transcript.scrolledUp() {
			t.Fatal("pgup did not leave the tail")
		}
		if repaints(cmd) {
			t.Error("leaving the tail repainted the screen")
		}
		return m
	}
	for name, back := range map[string]func(m FSModel) (tea.Model, tea.Cmd){
		"ctrl+end": func(m FSModel) (tea.Model, tea.Cmd) {
			return m.Update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
		},
		"pill click": func(m FSModel) (tea.Model, tea.Cmd) {
			return m.Update(tea.MouseClickMsg{X: m.jumpPillPad() + 1, Y: m.transcript.vp.Height(), Button: tea.MouseLeft})
		},
		"wheel": func(m FSModel) (tea.Model, tea.Cmd) {
			var next tea.Model = m
			var cmd tea.Cmd
			for i := 0; next.(FSModel).transcript.scrolledUp() && i < 20; i++ {
				next, cmd = next.(FSModel).Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown, X: 5, Y: 3})
			}
			return next, cmd
		},
		"send": func(m FSModel) (tea.Model, tea.Cmd) {
			m.composer.textarea.SetValue("what if the session isn't connected?")
			return m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		},
	} {
		t.Run(name, func(t *testing.T) {
			next, cmd := back(scrolledUp(t))
			m := next.(FSModel)
			if m.transcript.scrolledUp() {
				t.Fatal("did not return to the tail")
			}
			if !repaints(cmd) {
				t.Error("returning to the tail did not repaint the screen")
			}
			if _, cmd := m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"}); repaints(cmd) {
				t.Error("a key at the tail repainted the screen")
			}
		})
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
	if m.transcript.follow || !m.transcript.vp.AtTop() {
		t.Errorf("ctrl+home did not jump to the top: follow=%v atTop=%v", m.transcript.follow, m.transcript.vp.AtTop())
	}
	if !strings.Contains(ansi.Strip(m.View().Content), strings.TrimSpace(jumpPillLabel)) {
		t.Error("jump pill not shown after ctrl+home")
	}

	k2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
	m = k2.(FSModel)
	if !m.transcript.follow || !m.transcript.vp.AtBottom() {
		t.Errorf("ctrl+end after ctrl+home did not re-follow: follow=%v atBottom=%v", m.transcript.follow, m.transcript.vp.AtBottom())
	}
}

func TestFSDragSelectCopy(t *testing.T) {
	var captured string
	orig := clipboardWrite
	clipboardWrite = func(s string) error { captured = s; return nil }
	defer func() { clipboardWrite = orig }()

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = []transcriptItem{&noticeItem{text: "hello world", style: lipgloss.NewStyle()}}
	m.transcript.follow = true
	m.rebuild()

	click, _ := m.Update(tea.MouseClickMsg{X: stepIndent, Y: 0, Button: tea.MouseLeft})
	m = click.(FSModel)
	motion, _ := m.Update(tea.MouseMotionMsg{X: stepIndent + 5, Y: 0, Button: tea.MouseLeft})
	m = motion.(FSModel)
	// The selection is visibly highlighted during the drag.
	if !strings.Contains(m.View().Content, reverseOn) {
		t.Error("drag selection not highlighted")
	}
	rel, cmd := m.Update(tea.MouseReleaseMsg{X: stepIndent + 5, Y: 0, Button: tea.MouseLeft})
	m = rel.(FSModel)
	if cmd == nil {
		t.Fatal("release produced no copy command")
	}
	copied, _ := m.Update(msgFrom[clipboardCopyMsg](t, cmd))
	m = copied.(FSModel)

	if captured != "hello" {
		t.Errorf("copied %q, want %q", captured, "hello")
	}
	if m.keyNote != "copied 5 chars" {
		t.Errorf("keyNote = %q, want %q", m.keyNote, "copied 5 chars")
	}
}

func TestFSInputDragSelectCopy(t *testing.T) {
	var captured string
	orig := clipboardWrite
	clipboardWrite = func(s string) error { captured = s; return nil }
	defer func() { clipboardWrite = orig }()

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)
	m.composer.textarea.SetValue("fix the bug")
	m.relayout() // recompute the input box bounds for the new value

	if m.inputBoxTop < 0 || m.inputBoxLines != 1 {
		t.Fatalf("input box bounds not tracked: top=%d lines=%d", m.inputBoxTop, m.inputBoxLines)
	}
	y := m.inputBoxTop + 1 // first textarea row, below the top rule

	// Drag over "fix" — content starts past the 2-col "> " prompt prefix.
	click, _ := m.Update(tea.MouseClickMsg{X: inputPromptWidth, Y: y, Button: tea.MouseLeft})
	m = click.(FSModel)
	if !m.composer.sel.dragging {
		t.Fatal("click in input box did not start an input selection")
	}
	motion, _ := m.Update(tea.MouseMotionMsg{X: inputPromptWidth + 3, Y: y, Button: tea.MouseLeft})
	m = motion.(FSModel)
	if !strings.Contains(m.inputView(), selectionOn+"fix") {
		t.Error("input drag selection not highlighted in blue")
	}
	rel, cmd := m.Update(tea.MouseReleaseMsg{X: inputPromptWidth + 3, Y: y, Button: tea.MouseLeft})
	m = rel.(FSModel)
	if cmd == nil {
		t.Fatal("release produced no copy command")
	}
	copied, _ := m.Update(msgFrom[clipboardCopyMsg](t, cmd))
	m = copied.(FSModel)
	if captured != "fix" {
		t.Errorf("copied %q, want %q", captured, "fix")
	}
	if m.keyNote != "copied 3 chars" {
		t.Errorf("keyNote = %q, want %q", m.keyNote, "copied 3 chars")
	}
}

func TestFSInputSelectionSurvivesAGrowingReply(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.composer.textarea.SetValue("fix the bug")
	m.relayout()
	y := m.inputBoxTop + 1
	for _, msg := range []tea.Msg{
		tea.MouseClickMsg{X: inputPromptWidth, Y: y, Button: tea.MouseLeft},
		tea.MouseMotionMsg{X: inputPromptWidth + 3, Y: y, Button: tea.MouseLeft},
		tea.MouseReleaseMsg{X: inputPromptWidth + 3, Y: y, Button: tea.MouseLeft},
	} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}

	m.cur().cancelTurn = func() {}
	for _, msg := range []tea.Msg{
		agentStartedMsg{events: make(chan any)},
		agentStreamChunkMsg{Content: "first paragraph"},
		fsBatchTickMsg{},
		agentStreamChunkMsg{Content: "\n\nsecond paragraph"},
		fsBatchTickMsg{},
	} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	if !strings.Contains(m.inputView(), selectionOn+"fix") {
		t.Fatal("a reply growing a line dropped the selection in the input box")
	}
}

func TestFSRecalledInputShowsNoOldSelection(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.composer.textarea.SetValue("fix the bug")
	m.relayout()
	y := m.inputBoxTop + 1
	for _, msg := range []tea.Msg{
		tea.MouseClickMsg{X: inputPromptWidth, Y: y, Button: tea.MouseLeft},
		tea.MouseMotionMsg{X: inputPromptWidth + 3, Y: y, Button: tea.MouseLeft},
		tea.MouseReleaseMsg{X: inputPromptWidth + 3, Y: y, Button: tea.MouseLeft},
		tea.KeyPressMsg{Code: tea.KeyEnter},
		tea.KeyPressMsg{Code: tea.KeyUp},
	} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	if m.composer.value() != "fix the bug" {
		t.Fatalf("↑ recalled %q, want the sent message", m.composer.value())
	}
	if strings.Contains(m.inputView(), selectionOn+"fix") {
		t.Fatal("the recalled message showed the selection made before it was sent")
	}
}

func TestFSInputClickNoDragDoesNotCopy(t *testing.T) {
	var copied bool
	orig := setClipboard
	setClipboard = func(s string) tea.Cmd { copied = true; return orig(s) }
	defer func() { setClipboard = orig }()

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.composer.textarea.SetValue("fix the bug")
	m.relayout()
	y := m.inputBoxTop + 1

	click, _ := m.Update(tea.MouseClickMsg{X: inputPromptWidth, Y: y, Button: tea.MouseLeft})
	m = click.(FSModel)
	rel, cmd := m.Update(tea.MouseReleaseMsg{X: inputPromptWidth, Y: y, Button: tea.MouseLeft})
	m = rel.(FSModel)
	if cmd != nil || copied {
		t.Error("a click without a drag in the input box should not copy")
	}
	if m.composer.sel.shown {
		t.Error("no selection should be shown after a bare click")
	}
}

func TestFSInputDoubleClickCopiesWord(t *testing.T) {
	now := time.Unix(0, 0)
	clickClock = func() time.Time { return now }
	t.Cleanup(func() { clickClock = time.Now })

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.composer.textarea.SetValue("fix the bug")
	m.relayout()
	y := m.inputBoxTop + 1

	var cmd tea.Cmd
	for range 2 {
		click, _ := m.Update(tea.MouseClickMsg{X: inputPromptWidth + 5, Y: y, Button: tea.MouseLeft})
		m = click.(FSModel)
		var rel tea.Model
		rel, cmd = m.Update(tea.MouseReleaseMsg{X: inputPromptWidth + 5, Y: y, Button: tea.MouseLeft})
		m = rel.(FSModel)
		now = now.Add(100 * time.Millisecond)
	}
	if cmd == nil || !m.composer.sel.shown || m.composer.sel.text != "the" {
		t.Fatalf("double click selected %q (shown=%v, copy=%v), want the word", m.composer.sel.text, m.composer.sel.shown, cmd != nil)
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
// stays idle and the phase gate skipped the working line entirely. It must
// render on the child's own clock, tokens, and spinner.
func TestFSActivityLineForViewedSubagentTask(t *testing.T) {
	m := viewedRunningChild(t)

	requirePhase(t, m, phaseIdle)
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

// Enter queues into a working child, so the status line offers the recall once something is queued.
func TestFSStatusLineWhileViewedChildWorks(t *testing.T) {
	m := viewedRunningChild(t)

	if hint := m.statusHint(); hint != "" || !m.escStopsViewedChild() {
		t.Errorf("status hint = %q (escStops=%v), want none and esc stopping the child", hint, m.escStopsViewedChild())
	}

	m.cur().queued = []string{"also check the defaults"}
	if row := ansi.Strip(m.permissionLine()); !strings.Contains(row, "1 queued · ↑: edit") {
		t.Errorf("permission row = %q, want the queued recall hint", row)
	}

	// A draft gives esc back to the two-press clear, and ↑ no longer recalls the queue.
	m.composer.textarea.SetValue("wait")
	if line := ansi.Strip(m.activityView()); m.escStopsViewedChild() || strings.Contains(line, "to interrupt") {
		t.Errorf("activity line = %q (escStops=%v), want no stop key while a draft arms the clear", line, m.escStopsViewedChild())
	}
	if hint := m.statusHint(); hint != "1 queued" {
		t.Errorf("status hint = %q, want the count without ↑", hint)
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
	m.cur().items = []transcriptItem{&assistantItem{raw: strings.Repeat("word ", 50)}}

	m = sizedFS(t, m, 40, 20)
	narrow := fsMaxWidth(m.transcript.plainLines)
	m = sizedFS(t, m, 120, 20)
	// The resize reflow is debounced; fire its timer.
	r, _ := m.Update(fsReflowMsg{gen: m.reflowGen})
	m = r.(FSModel)
	wide := fsMaxWidth(m.transcript.plainLines)

	if wide <= narrow {
		t.Errorf("markdown did not reflow wider on resize: narrow=%d wide=%d", narrow, wide)
	}
	if wide <= 76 {
		t.Errorf("wide render still capped near the fallback width: %d", wide)
	}
}

// A terminal can apply a resize after the redraw for it arrives, leaving rows shifted that the renderer's diff never repaints.
func TestFSSettledResizeRepaintsTheScreen(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m = sizedFS(t, m, 100, 30)

	if _, cmd := m.Update(fsReflowMsg{gen: m.reflowGen - 1}); repaints(cmd) {
		t.Error("a tick from earlier in the drag repainted the screen")
	}
	if _, cmd := m.Update(fsReflowMsg{gen: m.reflowGen}); !repaints(cmd) {
		t.Error("the resize settled without repainting the screen")
	}
}

func TestFSCtrlLRepaintsTheScreen(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'l', Mod: tea.ModCtrl}); !repaints(cmd) {
		t.Error("ctrl+l did not repaint the screen")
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
	for _, cluster := range []string{"👩‍💻", "🇺🇸", "👍🏽"} {
		if got := sliceCols(cluster+"abc", 0, 2); got != cluster {
			t.Errorf("sliceCols kept %q, want whole cluster %q", got, cluster)
		}
		if got := sliceCols(cluster+"abc", 2, -1); got != "abc" {
			t.Errorf("sliceCols after %q = %q, want abc", cluster, got)
		}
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
		if got := ansi.Strip(ln); !strings.HasPrefix(got, strings.Repeat(" ", stepIndent)+"echo") {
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
	// A long out-of-workspace reason is the tallest a three-row Bash confirm gets.
	m = confirmOnScreen(t, m, ConfirmRequestMsg{
		Command: "rm -rf /tmp/scratch",
		Reason:  serverapi.OutsideWriteConfirmReason + `: "` + strings.Repeat("deep/", 200) + `x" is not under "/ws"`,
	})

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
	text := strings.Join(strings.Fields(ansi.Strip(strings.Join(lines, "\n"))), " ")
	if !strings.Contains(text, `echo "=== step 6 ==="`) {
		t.Errorf("the header kept its old wrap instead of the rewritten args:\n%s", text)
	}
	if !strings.HasSuffix(text, ") (args rewritten by hook)") {
		t.Errorf("the hook marker did not follow the wrapped args: %q", text)
	}
	for i, ln := range lines {
		if w := ansi.StringWidth(ln); w > 80 {
			t.Errorf("header row %d is %d cells wide, past the 80 it was given", i, w)
		}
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

// A tool name wider than the window wraps with its arguments instead of leaving
// them a one-cell budget, one character per row.
func TestFSNarrowToolBlockWraps(t *testing.T) {
	tl := &toolItem{name: "mcp__linear-server__get_issue", args: `{"id":"ABC-123"}`, result: `{"title":"rollup names its server"}`, done: true, collapsed: true}

	var got []string
	for _, ln := range tl.render(24) {
		got = append(got, ansi.Strip(ln))
	}
	want := []string{
		"● mcp__linear-",
		`  server__get_issue(id:`,
		`  "ABC-123")`,
		`  ⎿ {"title":"rollup`,
		`    names its server"}`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("block at 24 columns:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Headers arrive with the palette and change on mcp_status, so a block drawn
// before its tool's header registered must pick it up.
func TestFSHeaderFollowsToolHeaderChange(t *testing.T) {
	tl := &toolItem{name: "Probe", args: `{"command":"ls"}`, done: true}
	if got := ansi.Strip(tl.render(80)[0]); got != `● Probe(command: "ls")` {
		t.Fatalf("test setup: header before registration = %q", got)
	}

	headers := maps.Clone(testToolHeaders)
	headers["Probe"] = ToolHeader{Label: "Run", Arg: "command"}
	SetToolHeaders(headers)
	t.Cleanup(func() { SetToolHeaders(testToolHeaders) })

	if got := ansi.Strip(tl.render(80)[0]); got != "● Run(ls)" {
		t.Errorf("header after registration = %q, want the registered label and bare arg", got)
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

// dimSGR is dim text's faint fallback, which tests get: they never detect the terminal's colors.
const dimSGR = "\x1b[2m"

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

	tl := callNamed(m.cur().items, "EditFile")
	if got := tl.startLine; got != 4 {
		t.Fatalf("startLine = %d, want 4", got)
	}
	if body := ansi.Strip(strings.Join(tl.render(m.contentWidth()), "\n")); !strings.Contains(body, "4  - ") {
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

// A rejected edit, or one nobody could approve, was never written, so its diff keeps its text but draws dim, not in an applied edit's colors.
func TestFSRejectedEditDiffIsDim(t *testing.T) {
	args := `{"path":"a.go","old_string":"old","new_string":"new"}`
	diff := strings.Split(renderEditDiff("EditFile", args, 80, 0), "\n")
	for _, result := range []string{serverapi.RejectedToolUse(""), serverapi.UnattendedToolUse("EditFile a.go (file is outside the workspace)")} {
		rendered := (&toolItem{name: "EditFile", args: args, result: result, done: true}).render(80)
		if len(rendered) < len(diff) {
			t.Fatalf("rendered %d lines, fewer than the %d-line diff", len(rendered), len(diff))
		}
		for i, line := range rendered[len(rendered)-len(diff):] {
			if want := dimStyle.Render(ansi.Strip(diff[i])); line != want {
				t.Errorf("diff line %d = %q, want %q", i, line, want)
			}
		}
	}
}

// A call nobody could approve draws as a failure, live and resumed, never as the user's answer or a result it didn't produce.
func TestFSUnattendedDenialReadsAsAFailure(t *testing.T) {
	cases := []struct {
		name, tool, args, what string
	}{
		{"a read", "ReadFile", `{"path":"/etc/hosts"}`, "ReadFile /etc/hosts (file is outside the workspace)"},
		{"an edit", "EditFile", `{"path":"/etc/hosts","old_string":"a","new_string":"b"}`, "EditFile /etc/hosts (file is outside the workspace)"},
		{"a command", "Bash", `{"command":"touch hello.txt"}`, "touch hello.txt (shell command)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := serverapi.UnattendedToolUse(tc.what)
			agent := &stubAgent{mode: "accept-edits", username: "bob"}
			live := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
			live.cur().items = append(live.cur().items, &userItem{text: "clean up"})
			live = runTools(t, live, [3]string{tc.tool, tc.args, result})
			resumed := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
			resumed.seedHistory([]HistoryItem{
				{Kind: "user", Text: "clean up"},
				{Kind: "tool_call", ToolName: tc.tool, ToolArgs: tc.args},
				{Kind: "tool_result", Text: result},
			})
			resumed.rebuild()

			got := itemTexts(live, live.cur())
			if want := itemTexts(resumed, resumed.cur()); got != want {
				t.Errorf("live transcript:\n%s\nresumed transcript:\n%s", got, want)
			}
			blk := callNamed(live.cur().items, tc.tool)
			if blk == nil {
				t.Fatalf("no %s call in the transcript:\n%s", tc.tool, got)
			}
			if line := resultGutter() + errorStyle.Render(unattendedText); !slices.Contains(blk.render(live.contentWidth()), line) {
				t.Errorf("block does not end in the failure %q:\n%s", unattendedText, got)
			}
		})
	}
}

// A denial reads as the user's answer, live, resumed, and replayed from an older session's text.
func TestFSRejectedToolReadsAsARejection(t *testing.T) {
	cases := []struct {
		name, tool, args, result, recorded, want string
	}{
		{"a command with feedback", "Bash", `{"command":"rm -rf build"}`, serverapi.RejectedToolUse("keep the build dir"), "Error: user denied execution of destructive command: keep the build dir", "Tool use rejected: keep the build dir"},
		{"a subagent's command", "Bash", `{"command":"make deploy"}`, serverapi.SubagentRejectedToolUse("use the staging bucket"), "Error: user denied command execution: use the staging bucket", "Tool use rejected: use the staging bucket"},
		{"an MCP call", "mcp__github__create_issue", `{"title":"x"}`, serverapi.RejectedToolUse("not yet"), "Error: user denied MCP tool call: not yet", "Tool use rejected: not yet"},
		{"a call a hook asked about", "WebFetch", `{"url":"https://x"}`, serverapi.RejectedToolUse(""), "Error: user denied WebFetch", "Tool use rejected"},
		{"an edit", "EditFile", `{"path":"notes/todo.md","old_string":"a","new_string":"b"}`, serverapi.RejectedToolUse("keep it in the repo"), "Error: user denied writing outside the workspace: keep it in the repo", "User rejected update to notes/todo.md: keep it in the repo"},
		{"a write", "WriteFile", `{"path":"notes/todo.md","content":"b"}`, serverapi.RejectedToolUse(""), "Error: user denied writing outside the workspace", "User rejected write to notes/todo.md"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent := &stubAgent{mode: "accept-edits", username: "bob"}
			live := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
			live.cur().items = append(live.cur().items, &userItem{text: "clean up"})
			live = runTools(t, live, [3]string{tc.tool, tc.args, tc.result})
			resumed := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
			resumed.seedHistory([]HistoryItem{
				{Kind: "user", Text: "clean up"},
				{Kind: "tool_call", ToolName: tc.tool, ToolArgs: tc.args},
				{Kind: "tool_result", Text: tc.recorded},
			})
			resumed.rebuild()

			got := itemTexts(live, live.cur())
			if want := itemTexts(resumed, resumed.cur()); got != want {
				t.Errorf("live transcript:\n%s\nresumed transcript:\n%s", got, want)
			}
			blk := callNamed(live.cur().items, tc.tool)
			if blk == nil {
				t.Fatalf("no %s call in the transcript:\n%s", tc.tool, got)
			}
			if line := resultGutter() + toolResultStyle.Render(tc.want); !slices.Contains(blk.render(live.contentWidth()), line) {
				t.Errorf("block does not end in the dim rejection %q:\n%s", tc.want, got)
			}
		})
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
	if !strings.Contains(view, strings.TrimSpace(interruptedNotice)) {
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

// A clear denies the prompts of the sessions it stops, and their late resolution finds nothing.
func TestFSSessionClearedTakesItsPromptsWithIt(t *testing.T) {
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
	result := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Agent: "audit", Session: "task-1", Result: result, Done: done})
	m = next.(FSModel)
	next, _ = m.Update(SessionClearedMsg{Text: "Conversation cleared. Starting fresh."})
	m = next.(FSModel)
	if strings.Contains(footer(m), "rm -rf build") {
		t.Fatalf("the cleared session's prompt stayed up:\n%s", footer(m))
	}
	select {
	case r := <-result:
		if r.Allowed {
			t.Errorf("the clear approved its session's prompt: %+v", r)
		}
	default:
		t.Error("the clear left its session's prompt unanswered")
	}

	close(done)
	next, _ = m.Update(approvalResolvedMsg{done: done})
	m = next.(FSModel)
	next, _ = m.Update(ConfirmRequestMsg{Command: "go vet ./...", Reason: "shell", Result: make(chan ConfirmResult, 1)})
	m = next.(FSModel)
	if !strings.Contains(footer(m), "go vet ./...") {
		t.Errorf("a prompt after the clear never showed:\n%s", footer(m))
	}
}

type countedTranscriptItem struct{ renders int }

func (i *countedTranscriptItem) render(int) []string {
	i.renders++
	return []string{"old transcript row"}
}

func TestFSStreamingRepaintDoesNotRenderPriorTranscript(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 40, 12)
	old := &countedTranscriptItem{}
	m.cur().items = append(m.cur().items, old)
	m.appendStreamTo(m.cur(), "short")
	m.refreshStreaming()
	m.rebuild()
	before := old.renders

	m.appendStreamTo(m.cur(), strings.Repeat(" growing", 80))
	next, _ := m.Update(fsBatchTickMsg{})
	m = next.(FSModel)
	if old.renders != before {
		t.Fatalf("streaming repaint re-rendered prior transcript item %d time(s)", old.renders-before)
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "growing") {
		t.Fatal("streaming repaint did not update the active message")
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
	if !m.transcript.sel.shown {
		t.Fatal("drag did not produce a shown selection")
	}

	// Streaming appends below, so a selection of prior content must survive — you
	// can select/copy while the agent streams.
	m.cur().cancelTurn = func() {}
	s, _ := m.Update(agentStartedMsg{events: make(chan any)})
	m = s.(FSModel)
	ch, _ := m.Update(agentStreamChunkMsg{Content: "new streamed text"})
	m = ch.(FSModel)
	if !m.transcript.sel.shown {
		t.Error("selection was wrongly cleared by streaming (should survive an append)")
	}

	// A resize rewraps every line, so the selection's stored rows are invalid.
	r, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = r.(FSModel)
	if m.transcript.sel.shown {
		t.Error("selection was not cleared on resize")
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

	pad := len(m.transcript.plainLines) + 1 // a blank row below the transcript, still above the footer
	if pad >= m.transcript.vp.Height() {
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
	if !m.transcript.sel.shown {
		t.Fatal("no selection after drag")
	}

	// The selected line's content changes (a re-wrap analog); the highlight must
	// not repaint onto the now-different text.
	note.text = "goodbye world"
	m.rebuild()
	if m.transcript.sel.shown {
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
	if !m.transcript.sel.dragging {
		t.Fatal("not in a drag after click+motion")
	}

	ch := make(chan AskAnswer, 1)
	m.cur().events = make(chan any)
	a, _ := m.Update(AskUserRequestMsg{Questions: oneQuestion("?"), Response: ch})
	m = a.(FSModel)
	if m.transcript.sel.dragging {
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
	if len(m.cur().running) != 0 {
		t.Fatal("a hidden tool should not count as a running call")
	}

	respCh := make(chan AskAnswer, 1)
	a, _ := m.Update(AskUserRequestMsg{Questions: []AskQuestion{{Question: "Which auth method?", Header: "Auth", Options: []AskOption{{Label: "OAuth"}, {Label: "JWT"}}}}, Response: respCh})
	m = fsKey(t, a.(FSModel), tea.KeyPressMsg{Code: tea.KeyEnter})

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
	if ans.lines[0].question != "Which auth method?" || ans.lines[0].answer != "OAuth" {
		t.Fatalf("unexpected answer block: %+v", ans)
	}
}

// A recorded answer rebuilds every question from the record, whatever the model's result reads.
func TestFSSeedHistoryRebuildsRecordedAnswers(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	answers := []serverapi.AskQuestionAnswer{{Question: "Which auth method?", Picked: []string{"OAuth"}}, {Question: "Which regions?", Picked: []string{"us"}, Text: "apac too"}}
	m.seedHistory([]HistoryItem{
		{Kind: "tool_call", ToolName: "AskUserQuestion", Decision: &serverapi.ToolDecision{By: serverapi.DecisionByUser, Status: serverapi.DecisionApproved, Answers: answers}},
		{Kind: "tool_result", Text: `Your questions have been answered: "Which auth method?"="OAuth", "Which regions?"="us, apac too".`},
		{Kind: "tool_call", ToolName: "AskUserQuestion", Decision: &serverapi.ToolDecision{By: serverapi.DecisionByUser, Status: serverapi.DecisionDenied, Answers: answers[:1]}},
		{Kind: "tool_result", Text: serverapi.AskChatResultPrefix},
	})
	var got [][]askAnswerLine
	for _, it := range m.cur().items {
		if a, ok := it.(*askAnswerItem); ok {
			got = append(got, a.lines)
		}
	}
	want := [][]askAnswerLine{
		{{question: "Which auth method?", answer: "OAuth"}, {question: "Which regions?", answer: "us, apac too"}},
		{{question: "Which auth method?", answer: askChatLabel}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("answer blocks = %+v, want %+v", got, want)
	}
}

// A call with no record, such as one interrupted, still names the first question it asked.
func TestFSSeedHistoryNamesTheFirstQuestionOfAnUnrecordedAsk(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.seedHistory([]HistoryItem{
		{Kind: "tool_call", ToolName: "AskUserQuestion", ToolArgs: `{"questions":[{"question":"Which auth method?"},{"question":"Which regions?"}]}`},
		{Kind: "tool_result", Text: "The user interrupted before answering the question."},
	})
	if a := findAskAnswer(m.cur().items); a == nil || a.lines[0].question != "Which auth method?" {
		t.Errorf("answer block = %+v, want the first question named", a)
	}
}

// A window that opens while a question waits shows only its prompt, not an answered block above it.
func TestFSSeedHistoryLeavesAWaitingQuestionToItsPrompt(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.seedHistory([]HistoryItem{
		{Kind: "assistant", Text: "Let me confirm."},
		{Kind: "tool_call", ToolName: "AskUserQuestion", ToolArgs: `{"questions":[{"question":"Which auth method?"}]}`},
	})
	if a := findAskAnswer(m.cur().items); a != nil {
		t.Errorf("a waiting question drew an answered block: %+v", a)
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
	if ans.lines[0].question != "Which auth method?" || ans.lines[0].answer != "OAuth" {
		t.Fatalf("unexpected resumed answer block: %+v", ans)
	}
}

func TestFSPasteWhileSearchingGoesToTheQuery(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = []transcriptItem{&noticeItem{text: "the build failed on lint", style: lipgloss.NewStyle()}}
	m.rebuild()
	for _, msg := range []tea.Msg{
		tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl},
		tea.PasteMsg{Content: "failed\ton\rthe next line\r"},
		tea.PasteMsg{Content: imagePasteMarkerPrefix + "/tmp/shot.png"},
	} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	if got := ansi.Strip(m.View().Content); !strings.Contains(got, "search: failed on (1/1)") {
		t.Fatalf("the paste's first line did not become the query:\n%s", got)
	}
	if m.composer.value() != "" || len(m.composer.images) != 0 || len(m.cur().items) != 1 {
		t.Fatalf("a paste during search reached the input box: %q, %d images, %d items", m.composer.value(), len(m.composer.images), len(m.cur().items))
	}
}

func TestFSSearchTakesTheInputsCaret(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = next.(FSModel)
	if m.composer.textarea.Focused() {
		t.Fatal("the input box kept its caret while search has the keys")
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(FSModel)
	if !m.composer.textarea.Focused() {
		t.Fatal("closing search did not hand the caret back to the input box")
	}
}

// A stop hands back what waited on the turn, ahead of the draft, so the user rethinks it instead of it
// sending as the next turn; a steered message the model already has stays sent.
func TestStoppedTurnHandsPendingMessagesBack(t *testing.T) {
	stops := map[string]func(m FSModel) FSModel{
		"esc": func(m FSModel) FSModel { return endStoppedTurn(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})) },
		"stopped elsewhere": func(m FSModel) FSModel {
			u, _ := m.Update(agentErrorMsg{Err: errors.New("interrupted"), Session: rootSessionID, Interrupted: true})
			return u.(FSModel)
		},
		"failed": func(m FSModel) FSModel {
			u, _ := m.Update(agentErrorMsg{Err: errors.New("gateway timeout"), Session: rootSessionID})
			return u.(FSModel)
		},
	}
	for name, stop := range stops {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{mode: "accept-edits", notesTaken: []string{"read already"}}
			m := tailFS(t, stub)
			s := m.cur()
			s.steered = []steeredNote{{text: "read already", sent: "read already", id: "read already"}, {text: "also the tests", sent: "also the tests", id: "also the tests"}}
			s.queued = []string{"/compact"}
			m.composer.textarea.SetValue("and the docs")

			m = stop(m)

			requirePhase(t, m, phaseIdle)
			if got, want := m.composer.textarea.Value(), "also the tests\n/compact\nand the docs"; got != want {
				t.Errorf("composer = %q, want %q", got, want)
			}
			if !slices.Equal(stub.withdrawn, []string{"also the tests"}) {
				t.Errorf("withdrawn = %v, want only the note the model had not read", stub.withdrawn)
			}
			if m.cur().pendingCount() != 0 {
				t.Errorf("still pending: %v", m.cur().pendingTexts())
			}
			if !slices.ContainsFunc(m.cur().items, func(it transcriptItem) bool {
				u, ok := it.(*userItem)
				return ok && u.text == "read already"
			}) {
				t.Error("the note the model already had is not shown as sent")
			}
		})
	}
}

// ↑ during a running turn pulls the queued messages back into the composer for editing — the unqueue gesture.
func TestUpArrowRecallsQueuedMessages(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().beginTurn(func() {})
	m.cur().queued = []string{"first queued", "second queued"}

	u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	m = u.(FSModel)

	requirePhase(t, m, phaseTurn)
	if got := m.composer.textarea.Value(); got != "first queued\nsecond queued" {
		t.Errorf("↑ recalled %q, want every queued message", got)
	}
	if m.cur().pendingCount() != 0 {
		t.Errorf("queue after recall = %v, want it empty", m.cur().pendingTexts())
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
	if !m.transcript.sel.dragging {
		t.Fatal("not in a drag")
	}
	// A keyboard-triggered model picker opens; mouse reporting goes off.
	m = submitFS(t, m, "/model")
	if m.transcript.sel.dragging {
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
		running bool
		want    string
	}{
		{false, "accept-edits"},
		{true, "auto"},
		{true, "plan"},
		{false, "read-only"},
	} {
		if tc.running {
			m.cur().beginTurn(func() {})
		} else {
			m.cur().endTurn()
		}
		u, _ := m.Update(shiftTab)
		m = u.(FSModel)
		if stub.mode != tc.want {
			t.Errorf("shift+tab with a turn running %v: mode = %q, want %q", tc.running, stub.mode, tc.want)
		}
	}

	// A modal picker owns its keys — shift+tab must not cycle there.
	stub.mode = "read-only"
	m = submitFS(t, m, "/model")
	m.Update(shiftTab)
	if stub.mode != "read-only" {
		t.Errorf("shift+tab in model-select should not cycle, mode = %q", stub.mode)
	}
}

func TestFSShiftArrowsStepEffort(t *testing.T) {
	shiftUp := tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift}
	shiftDown := tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift}
	stub := &stubAgent{mode: "accept-edits", effort: "medium", supportedEfforts: []string{"low", "medium", "high"}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 100, 24)
	m = typeFS(t, m, "first")
	m, _ = pressFS(t, m, tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
	m = typeFS(t, m, "second")

	m, _ = pressFS(t, m, shiftUp)
	if stub.effort != "high" {
		t.Fatalf("shift+↑ from medium: effort = %q, want high", stub.effort)
	}
	if got := m.composer.value(); got != "first\nsecond" || m.composer.textarea.HasSelection() {
		t.Errorf("shift+↑ reached the input: value %q, selection %v", got, m.composer.textarea.HasSelection())
	}
	// The session says a saved level in the transcript, so the mode line doesn't say it too.
	if m.keyNote != "" {
		t.Errorf("a saved level noted on the mode line: %q", m.keyNote)
	}

	// A level the model lacks is still a stop, which the model runs as its nearest.
	m, _ = pressFS(t, m, shiftUp)
	if stub.effort != "xhigh" || m.keyNote != "" {
		t.Errorf("shift+↑ past the model's top level: effort %q, note %q", stub.effort, m.keyNote)
	}

	m, _ = pressFS(t, m, shiftUp, shiftUp)
	if stub.effort != "max" || m.keyNote != "Effort already at max" {
		t.Errorf("shift+↑ at the top: effort %q, note %q", stub.effort, m.keyNote)
	}

	m = typeFS(t, m, "x")
	if m.keyNote != "" {
		t.Errorf("the note outlived the next key: %q", m.keyNote)
	}

	m = beginTurn(t, m, "refactor the parser")
	m, _ = pressFS(t, m, shiftDown, shiftDown, shiftDown)
	if stub.effort != "medium" || m.keyNote != "" {
		t.Errorf("shift+↓ three times mid-turn: effort %q, note %q", stub.effort, m.keyNote)
	}
}

// A note on the mode line clears itself, and a key that says the same again outlives the earlier timer.
func TestFSKeyNoteClearsItself(t *testing.T) {
	shiftUp := tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift}
	stub := &stubAgent{mode: "accept-edits", effort: "max"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 100, 24)

	m, _ = pressFS(t, m, shiftUp)
	first := m.keyNoteGen
	m, _ = pressFS(t, m, shiftUp)
	next, _ := m.Update(keyNoteExpiredMsg{gen: first})
	m = next.(FSModel)
	if m.keyNote != "Effort already at max" {
		t.Fatalf("the first press's timer cleared the second's note: %q", m.keyNote)
	}
	next, _ = m.Update(keyNoteExpiredMsg{gen: m.keyNoteGen})
	m = next.(FSModel)
	if m.keyNote != "" || strings.Contains(footerText(m), "Effort already") {
		t.Errorf("the note outlived its timer: %q", m.keyNote)
	}
}

// The slider leaves saying the level it saved to the session's transcript notice, as shift+↑/↓ does.
func TestFSEffortSliderPickLeavesTheModeLine(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", effort: "medium", supportedEfforts: []string{"low", "medium", "high"}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 100, 24)
	m = submitFS(t, m, "/effort")
	requireSurface[*effortSurface](t, m)

	m, _ = pressFS(t, m, tea.KeyPressMsg{Code: tea.KeyRight}, tea.KeyPressMsg{Code: tea.KeyEnter})
	if stub.effort != "high" || m.keyNote != "" {
		t.Errorf("effort %q, note %q; want high saved and no mode line note", stub.effort, m.keyNote)
	}
}

func TestFSSettingsTogglesReachTheLiveModel(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", autoScrollDisabled: true}}), 80, 20)
	for i := range 40 {
		m.addNotice(fmt.Sprintf("line %d", i), dimStyle)
	}
	m.rebuild()
	m.transcript.vp.GotoTop()
	m = submitFS(t, m, "/settings")
	s := requireSettingsList(t, m)

	cursorOn(t, s, rowToggleAutoScroll)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.transcript.follow || !m.transcript.vp.AtBottom() {
		t.Errorf("turning auto-scroll on: follow %v, at bottom %v; want both", m.transcript.follow, m.transcript.vp.AtBottom())
	}
	cursorOn(t, s, rowToggleReduceMotion)
	if m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}); !m.reduceMotion {
		t.Error("reduce motion did not reach the spinner line")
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
	if !strings.Contains(footerText(m), "Switching session...") {
		t.Fatalf("the session switch is not running; footer:\n%s", footerText(m))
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
	m.transcript.follow = true
	m.rebuild()
	m.relayout()
	before := m.transcript.vp.YOffset()
	if before == 0 {
		t.Fatalf("test needs a scrolled transcript; YOffset is 0")
	}

	m.composer.textarea.SetValue("/settings")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*settingsSurface](t, m)
	if got := m.transcript.vp.YOffset(); got != before {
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
	m.transcript.follow = true
	m.rebuild()
	m.relayout()
	before := m.transcript.vp.YOffset()
	if before == 0 {
		t.Fatalf("test needs a scrolled transcript; YOffset is 0")
	}

	m.composer.textarea.SetValue("/")
	if !m.paletteActive() {
		t.Fatalf("typing / should activate the slash palette")
	}
	m.relayout()
	if got := m.transcript.vp.YOffset(); got != before {
		t.Errorf("opening the slash palette scrolled the transcript: YOffset %d → %d", before, got)
	}
}

// Esc closes the slash palette without clearing or arming a clear of the
// draft; any input change brings the palette back.
func TestFSPaletteEscapeDismissesWithoutClearingDraft(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent, Commands: []SlashCommandInfo{{Name: "model"}, {Name: "mcp"}}})
	m = sizedFS(t, m, 80, 20)

	m.composer.textarea.SetValue("/m")
	if !m.paletteActive() {
		t.Fatal("typing /m should open the palette")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.paletteActive() {
		t.Error("esc did not close the palette")
	}
	if got := m.composer.textarea.Value(); got != "/m" {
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

	m.composer.textarea.SetValue("explain /go")
	if !m.paletteActive() {
		t.Fatal("a slash token after ordinary text should open the palette")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.composer.textarea.Value(); got != "explain /goal " {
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
	m.composer.textarea.SetValue("/de")
	if !m.paletteActive() {
		t.Fatal("palette should be active")
	}
	view := ansi.Strip(renderPaletteList(m.composer.filteredCommands(), &m.composer.palettePicker, m.width))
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

	m.composer.textarea.SetValue("/deploy prod")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if transcriptHas(m.cur().items, "activated skill /deploy") {
		t.Fatal("activation notice appeared before the authoritative agent event")
	}
	m.cur().events = make(chan any)
	next, _ := m.Update(agentNoticeMsg{Content: "⚡ activated skill /deploy · project skill", Session: rootSessionID})
	m = next.(FSModel)
	transcript := strings.Join(m.transcript.plainFull, "\n")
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
	requireSurface[*spinnerSurface](t, m)
	if cmd == nil {
		t.Fatal("/skills returned no command, want a nonblocking load")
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
	requireSurface[*spinnerSurface](t, m)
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
	requireIdle(t, m)
	if !slices.ContainsFunc(m.composer.commands, func(command SlashCommandInfo) bool { return command.Name == "review" }) {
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
	// The daemon accepts a steer mid-compaction, though nothing reads it.
	agent := &stubAgent{
		mode: "accept-edits", slashStarted: started, slashWait: release,
		slashResult: "Compacted 40 messages into a summary.", steerDelivered: true,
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
	requirePhase(t, m, phaseIdle)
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
	if !slices.Equal(m.cur().queued, []string{"q"}) || len(agent.steered) > 0 {
		t.Errorf("input sent during compaction queued %v and steered %v, want it queued", m.cur().queued, agent.steered)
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
	if !transcriptHas(m.cur().items, "Compacted (ctrl+o to see full summary)") {
		t.Error("the progress block did not close out as the compaction's outcome")
	}
	if len(m.cur().queued) > 0 || m.cur().phase() != phaseTurn {
		t.Errorf("the queued input did not start a turn once compaction ended: queued %v", m.cur().queued)
	}
	if transcriptHas(m.cur().items, "Compacted 40 messages into a summary.") {
		t.Error("the summary was printed into the transcript instead of folded under ctrl+o")
	}
	m.setVerbose(true)
	m.rebuild()
	if !transcriptHas(m.cur().items, "Compacted 40 messages into a summary.") {
		t.Error("ctrl+o did not open the summary")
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
	if transcriptHas(m.cur().items, "Compacted (ctrl+o") {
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

	if transcriptHas(m.cur().items, "Compacted (ctrl+o") {
		t.Error("a refused compaction was rendered as a completed one")
	}
	if transcriptHas(m.cur().items, "Compacting conversation") {
		t.Error("the progress block should be dropped when nothing was compacted")
	}
	if !transcriptHas(m.cur().items, "Not enough messages to compact.") {
		t.Error("the agent's reason was not shown")
	}
}

// A child's /compact compacts main, which rebuilds once opened; the child keeps its /compact line.
func TestFSCompactFromChildWindow(t *testing.T) {
	m, _ := childViewing(t, oneReadHistory)
	m.session(rootSessionID).agent.(*stubAgent).convHistory = []HistoryItem{{Kind: "compaction", ToolName: "/compact", Text: "summary"}}
	child := m.cur()
	child.compaction = &compactItem{start: time.Now()}
	child.items = append(child.items, &userItem{text: "/compact"}, child.compaction)
	next, _ := m.Update(compactCommandResultMsg{item: child.compaction, session: child.id, result: "summary", compacted: true})
	m = next.(FSModel)

	m.switchSession(0)
	if !transcriptHas(m.cur().items, "Compacted (ctrl+o to see full summary)") {
		t.Error("the main window kept drawing the conversation from before the compaction")
	}
	m.switchSession(1)
	if !transcriptHas(m.cur().items, "Compacted (ctrl+o to see full summary)") {
		t.Error("the child's window lost its /compact outcome")
	}
}

// A resume rebuilds a /compact as it looked live and an automatic compaction as one line.
func TestCompactionRebuildsFromHistory(t *testing.T) {
	items := buildTranscriptItems([]HistoryItem{
		{Kind: "compaction", ToolName: "/compact keep the API", Text: "## Manual summary"},
		{Kind: "compaction", Text: "## Automatic summary"},
	}, 80, "", nil)
	for _, want := range []string{"/compact keep the API", "Compacted (ctrl+o to see full summary)", "Conversation compacted"} {
		if !transcriptHas(items, want) {
			t.Errorf("rebuilt transcript lacks %q", want)
		}
	}
	summaries := []string{"Manual summary", "Automatic summary"}
	for _, summary := range summaries {
		if transcriptHas(items, summary) {
			t.Errorf("%q was printed instead of folded under ctrl+o", summary)
		}
	}
	collapseChoices{}.applyTo(items, false)
	for _, summary := range summaries {
		if !transcriptHas(items, summary) {
			t.Errorf("ctrl+o did not open %q", summary)
		}
	}
	if transcriptHas(items, "## ") {
		t.Error("an opened summary shows its markdown unrendered")
	}
}

// A notice reads at the steps' text column; a mark such as compaction's ✻ takes the dots' column ahead of it.
func TestNoticeLinesUpWithTheStepText(t *testing.T) {
	const width = 20
	compaction := buildTranscriptItems([]HistoryItem{{Kind: "compaction", Text: "summary"}}, width, "", nil)
	for _, tc := range []struct {
		name string
		item transcriptItem
		want []string
	}{
		{"a wrapped notice", &noticeItem{text: `Session renamed to "disk-clean-up"`, style: dimStyle}, []string{"  Session renamed to", `  "disk-clean-up"`}},
		{"a replayed compaction", compaction[0], []string{"✻ Conversation", "  compacted"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, ok := tc.item.(*noticeItem)
			if !ok {
				t.Fatalf("item = %T, want a notice", tc.item)
			}
			rows := n.render(width)
			for i, row := range rows {
				rows[i] = ansi.Strip(row)
			}
			if !slices.Equal(rows, tc.want) {
				t.Errorf("rows = %q, want %q", rows, tc.want)
			}
			if got := n.headerRows(width); got != len(tc.want) {
				t.Errorf("headerRows = %d, want %d, or a click on the notice misses its rows", got, len(tc.want))
			}
		})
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
	m.composer.commands = agent.paletteCommands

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

	m.composer.textarea.SetValue("/lint /test src")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requirePhase(t, m, phaseIdle)
	transcript := strings.Join(m.transcript.plainFull, "\n")
	if !strings.Contains(transcript, "not supported") {
		t.Errorf("no rejection notice:\n%s", transcript)
	}
	if len(agent.turnPrompts) != 0 {
		t.Errorf("a turn ran despite the rejection: %v", agent.turnPrompts)
	}
	if got := m.composer.value(); got != "/lint /test src" {
		t.Errorf("rejected input = %q, want the original invocation", got)
	}

	// A slash-leading path argument is not a stacked invocation.
	m.composer.textarea.SetValue("/lint /src/main.go")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requirePhase(t, m, phaseTurn)
}

func TestFSSkillInvocationRejectsMalformedArguments(t *testing.T) {
	agent := &stubAgent{
		mode:               "accept-edits",
		slashPrompts:       map[string]string{"review": ""},
		slashValidationErr: errors.New(`invalid arguments for /review: unterminated double quote`),
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	m.composer.textarea.SetValue(`/review "unterminated`)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requirePhase(t, m, phaseIdle)
	if len(agent.resolvedSkills) != 0 || len(agent.turnPrompts) != 0 {
		t.Fatalf("malformed invocation ran: resolved=%v prompts=%v", agent.resolvedSkills, agent.turnPrompts)
	}
	if !transcriptHas(m.cur().items, "unterminated double quote") {
		t.Error("malformed argument diagnostic missing")
	}
	if got := m.composer.value(); got != `/review "unterminated` {
		t.Errorf("rejected input = %q, want the original invocation", got)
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

	requireSurface[*confirmPrompt](t, m)
	if transcript := strings.Join(m.transcript.plainFull, "\n"); strings.Contains(transcript, "Permission approval required") {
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
	for _, tc := range []struct {
		name   string
		open   func(m FSModel) FSModel
		cursor func(m FSModel) int
	}{
		{
			name: "confirm",
			open: func(m FSModel) FSModel {
				return fsKey(t, confirmOnScreen(t, m, ConfirmRequestMsg{Command: "rm -rf build"}), tea.KeyPressMsg{Code: tea.KeyDown})
			},
			cursor: func(m FSModel) int { return confirmShown(m).picker.cursor },
		},
		{
			name: "ask",
			open: func(m FSModel) FSModel {
				m = askOnScreen(t, m, AskUserRequestMsg{Questions: oneQuestion("which?", AskOption{Label: "yes"}, AskOption{Label: "no"})})
				return fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
			},
			cursor: func(m FSModel) int { return askShown(m).questions[0].picker.cursor },
		},
	} {
		st := tc.name
		m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
		m = sizedFS(t, m, 80, 20)
		for i := range 40 {
			m.addNotice(fmt.Sprintf("line %d", i), dimStyle)
		}
		m.transcript.follow = true
		m.rebuild()
		m = tc.open(m)
		bottom := m.transcript.vp.YOffset()
		if bottom == 0 {
			t.Fatalf("%s: need a scrolled transcript; YOffset is 0", st)
		}

		up := fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp})
		if up.transcript.vp.YOffset() >= bottom {
			t.Errorf("%s: pgup did not scroll the transcript up (%d → %d)", st, bottom, up.transcript.vp.YOffset())
		}
		if up.transcript.follow {
			t.Errorf("%s: pgup left follow enabled", st)
		}
		if got := tc.cursor(up); got != 1 {
			t.Errorf("%s: pgup moved the option cursor to %d", st, got)
		}

		down := up
		for range 10 {
			if down.transcript.vp.AtBottom() {
				break
			}
			down = fsKey(t, down, tea.KeyPressMsg{Code: tea.KeyPgDown})
		}
		if !down.transcript.vp.AtBottom() || !down.transcript.follow {
			t.Errorf("%s: paging back to the tail did not re-follow: atBottom=%v follow=%v", st, down.transcript.vp.AtBottom(), down.transcript.follow)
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
	m.transcript.follow = true
	m.rebuild()
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "rm -rf build"})
	for range 2 {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	bottom := m.transcript.vp.YOffset()
	if bottom == 0 {
		t.Fatal("need a scrolled transcript; YOffset is 0")
	}

	up, _ := m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	m = up.(FSModel)
	if m.transcript.vp.YOffset() >= bottom {
		t.Errorf("wheel-up did not scroll the transcript (%d → %d)", bottom, m.transcript.vp.YOffset())
	}
	if got := confirmShown(m).picker.cursor; got != 2 {
		t.Errorf("wheel-up moved the option cursor to %d", got)
	}

	click, _ := m.Update(tea.MouseClickMsg{X: 2, Y: 0, Button: tea.MouseLeft})
	m = click.(FSModel)
	if m.transcript.sel.dragging {
		t.Error("clicking during a prompt started a transcript selection")
	}
}

// A typed command the turn doesn't tolerate queues mid-turn and runs after it.
func TestFSSlashCommandQueuesDuringTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)
	requirePhase(t, m, phaseTurn)

	for _, r := range "/autocompact 200k" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = u.(FSModel)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	requirePhase(t, m, phaseTurn)
	if len(m.cur().queued) != 1 || m.cur().queued[0] != "/autocompact 200k" {
		t.Errorf("expected /autocompact 200k queued, got %v", m.cur().queued)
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

	requirePhase(t, m, phaseTurn)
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

	if got := m.composer.textarea.Value(); got != "pasted mid-turn" {
		t.Errorf("paste during streaming dropped: textarea = %q", got)
	}
}

// A slash command queued mid-turn runs once the turn finishes.
func TestFSTurnDoneDrainsQueuedSlashCommand(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", slashResult: "Auto-compact window set to 200k tokens"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	for _, r := range "/autocompact 200k" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = u.(FSModel)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.cur().queued) != 1 || m.cur().queued[0] != "/autocompact 200k" {
		t.Fatalf("expected /autocompact 200k queued, got %v", m.cur().queued)
	}

	done, _ := m.Update(agentTurnDoneMsg{Content: "done", Iterations: 1})
	m = done.(FSModel)

	if !transcriptHas(m.cur().items, "Auto-compact window set to 200k tokens") {
		t.Error("the queued command did not run when the turn finished")
	}
	if len(m.cur().queued) != 0 {
		t.Errorf("queue not drained: %v", m.cur().queued)
	}
}

// A read-only command such as /version answers at once during a turn instead of queueing.
func TestFSReadOnlyCommandRunsDuringTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	for _, r := range "/version" {
		u, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = u.(FSModel)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if len(m.cur().queued) != 0 {
		t.Errorf("expected /version to run immediately, not queue; queued=%v", m.cur().queued)
	}
	requirePhase(t, m, phaseTurn)
	transcript := ansi.Strip(m.View().Content)
	if !strings.Contains(transcript, "ok") {
		t.Errorf("expected /version result in transcript, got:\n%s", transcript)
	}
}

// /rename only relabels the session, so it runs during a turn instead of
// waiting the turn out behind it.
func TestFSRenameRunsDuringTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", slashResult: `Session renamed to "fix it"`}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	m = submitFS(t, m, "/rename fix it")

	if len(m.cur().queued) != 0 {
		t.Fatalf("expected /rename to run immediately, not queue; queued=%v", m.cur().queued)
	}
	requirePhase(t, m, phaseTurn)
	if transcript := ansi.Strip(m.View().Content); !strings.Contains(transcript, `Session renamed to "fix it"`) {
		t.Errorf("expected the rename result in the transcript, got:\n%s", transcript)
	}
}

// Commands a running turn tolerates run during it instead of queueing behind it.
func TestFSMidTurnCommandsRunDuringTurn(t *testing.T) {
	for _, text := range []string{"/model o:p/next", "/effort high", "/allocation research", "/hooks reload", "/permissions add Bash(ls *)"} {
		stub := &stubAgent{mode: "accept-edits", slashResult: "ran " + text}
		m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
		m = sizedFS(t, m, 80, 24)
		ch := make(chan any)
		m.cur().cancelTurn = func() {}
		started, _ := m.Update(agentStartedMsg{events: ch})
		m = started.(FSModel)

		m = submitFS(t, m, text)

		if len(m.cur().queued) != 0 {
			t.Errorf("%s: queued %v, want it run during the turn", text, m.cur().queued)
		}
		if !transcriptHas(m.cur().items, "ran "+text) {
			t.Errorf("%s: its result is not in the transcript", text)
		}
		requirePhase(t, m, phaseTurn)
	}
}

// In an idle window a round-trip command counts as a turn: the activity line shows it, typing queues behind it, and esc stops it.
func TestFSRoundTripCommandHoldsAnIdleWindowsTurn(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop bool
		want string
	}{
		{name: "the answer arrives", want: "⎿ the answer"},
		{name: "esc stops it", stop: true, want: "(interrupted)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			stub := &stubAgent{mode: "accept-edits", slashResult: "the answer", slashWait: release}
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
			m.composer.textarea.SetValue("/recap")
			next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			m = next.(FSModel)
			// busy keeps the spinner ticking and the elapsed time counting.
			if !m.activityVisible() || !m.busy() {
				t.Fatal("the window doesn't show /recap working")
			}
			m.composer.textarea.SetValue("next")
			next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			m = next.(FSModel)
			if len(stub.steered) != 0 || !slices.Equal(m.cur().queued, []string{"next"}) {
				t.Fatalf("steered %q and queued %q, want the message queued behind /recap", stub.steered, m.cur().queued)
			}
			if tc.stop {
				next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
				m = next.(FSModel)
			} else {
				close(release)
			}
			for _, msg := range collectCmdMsgs(cmd) {
				if _, ok := msg.(offLoopCommandResultMsg); ok {
					next, _ = m.Update(msg)
					m = next.(FSModel)
				}
			}
			text := rootTranscriptText(m)
			echo, answer := strings.Index(text, "> /recap"), strings.Index(text, tc.want)
			if echo < 0 || answer < echo || tc.stop && strings.Contains(text, "⎿") {
				t.Fatalf("want /recap echoed with %q under it:\n%s", tc.want, text)
			}
			// What queued runs once the answer lands, or goes back to the input when the stop takes the slot.
			if tc.stop && m.composer.value() != "next" || !tc.stop && (len(m.cur().queued) != 0 || m.cur().phase() != phaseTurn) {
				t.Fatalf("input %q, queued %q, phase %v", m.composer.value(), m.cur().queued, m.cur().phase())
			}
		})
	}
}

func TestFSStoppingARoundTripCommandLeavesTheGoalRunning(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	stub := &stubAgent{mode: "accept-edits", slashResult: "the answer", slashWait: release, goalState: "active", goalCondition: "tests pass"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.composer.textarea.SetValue("/recap")
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(FSModel)
	collectCmdMsgs(cmd)
	if len(stub.goalCommands) != 0 || hasNotice(m.sessions[0].items, goalPausedNote) {
		t.Fatalf("esc on /recap sent goal commands %q:\n%s", stub.goalCommands, rootTranscriptText(m))
	}
}

// A `!` reply streams in the window, so a command typed while the `!` runs must not take the turn slot from it.
func TestFSRoundTripCommandDuringAShellLeavesItsReplyLive(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	stub := &stubAgent{mode: "accept-edits", slashResult: "the answer", slashWait: release}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.cur().beginShell("make", func() {})
	m.composer.textarea.SetValue("/recap")
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	reply := make(chan any)
	next, _ = m.Update(TurnStartedMsg{Session: rootSessionID, Events: reply})
	m = next.(FSModel)
	if m.cur().events == nil || m.cur().historyStale {
		t.Fatal("the `!` reply was drained behind /recap instead of streaming")
	}
}

// A turn that starts while a command holds the slot streams in the window, and the command's answer still lands under its echo.
func TestFSTurnThatStartsDuringACommandStreamsInTheWindow(t *testing.T) {
	release := make(chan struct{})
	stub := &stubAgent{mode: "accept-edits", slashResult: "the answer", slashWait: release}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.composer.textarea.SetValue("/recap")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	next, _ = m.Update(TurnStartedMsg{Session: rootSessionID, Events: make(chan any)})
	m = next.(FSModel)
	if m.cur().events == nil || m.cur().historyStale {
		t.Fatal("the turn was drained behind /recap instead of streaming")
	}

	close(release)
	for _, msg := range collectCmdMsgs(cmd) {
		if _, ok := msg.(offLoopCommandResultMsg); ok {
			next, _ = m.Update(msg)
			m = next.(FSModel)
		}
	}
	requireWorking(t, m)
	text := rootTranscriptText(m)
	if echo, answer := strings.Index(text, "> /recap"), strings.Index(text, "⎿ the answer"); echo < 0 || answer < echo {
		t.Fatalf("want /recap with its answer under it:\n%s", text)
	}
}

// /recap runs off the update loop, so a slow answer freezes neither the transcript nor a prompt the turn raises.
func TestFSRoundTripCommandRunsOffTheLoop(t *testing.T) {
	command := "/recap"
	release := make(chan struct{})
	stub := &stubAgent{mode: "accept-edits", slashResult: "the answer", slashWait: release}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	m.composer.textarea.SetValue(command)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	if len(m.cur().queued) != 0 {
		t.Fatalf("queued %v, want %s run during the turn", m.cur().queued, command)
	}
	if !strings.Contains(rootTranscriptText(m), "> "+command) {
		t.Fatalf("%s is not echoed while it runs:\n%s", command, rootTranscriptText(m))
	}
	// The reply streams on below the echo while the command runs.
	next, _ = m.Update(agentStreamChunkMsg{Content: "The reply goes on.", Session: rootSessionID})
	m = next.(FSModel)

	close(release)
	for _, msg := range collectCmdMsgs(cmd) {
		if _, ok := msg.(offLoopCommandResultMsg); ok {
			next, _ = m.Update(msg)
			m = next.(FSModel)
		}
	}
	text := rootTranscriptText(m)
	echo, answer, reply := strings.Index(text, "> "+command), strings.Index(text, "⎿ the answer"), strings.Index(text, "The reply goes on.")
	if echo < 0 || answer < echo || reply < answer {
		t.Errorf("want %s echoed with its answer under it, above the rest of the reply:\n%s", command, text)
	}
	requirePhase(t, m, phaseTurn)
}

// A child's agent holds a model, effort or allocation until its task ends, so
// in a child's window they run during the task as they do in main's.
func TestFSTurnSettingCommandsRunInRunningChild(t *testing.T) {
	for _, text := range []string{"/model o:p/next", "/effort high", "/allocation research"} {
		childAgent := &stubAgent{mode: "accept-edits", slashResult: "held"}
		m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}})
		m = sizedFS(t, m, 80, 24)
		next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
		m = next.(FSModel)
		m.switchSession(len(m.sessions) - 1)

		m = submitFS(t, m, text)

		if q := m.cur().queued; len(q) != 0 {
			t.Errorf("%s: queued = %v, want it run during the task", text, q)
		}
		if !transcriptHas(m.cur().items, "held") {
			t.Errorf("%s: the child's answer did not reach its window", text)
		}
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

// TestFSAuthInlineCredentialNotStored verifies inline credentials are ignored
// and not persisted through the normal prompt history path.
func TestFSAuthInlineCredentialNotStored(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	secret := "my-secret-token"
	m.composer.textarea.SetValue("/auth " + secret)
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = u.(FSModel)
	if cmd == nil {
		t.Fatal("expected /auth with inline args to still sign in")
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
// is wiped and routed to sign-in before it can be submitted.
func TestFSAuthPasteInlineCredentialNotStored(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	secret := "tok_pasted_secret_value"
	u, cmd := m.Update(tea.PasteMsg{Content: "/auth " + secret})
	m = u.(FSModel)
	if cmd == nil {
		t.Fatal("expected pasted inline /auth to sign in")
	}
	if len(agent.appended) != 0 {
		t.Fatalf("pasted inline /auth should not be persisted to input history, got %v", agent.appended)
	}
	view := m.View().Content
	if strings.Contains(view, secret) {
		t.Errorf("pasted credential leaked plaintext:\n%s", view)
	}
	if m.composer.textarea.Value() != "" {
		t.Fatalf("expected pasted inline credential to be cleared, got %q", m.composer.textarea.Value())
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
	// main has a turn running (as it does while subagents run); child is idle.
	m.sessions[0].beginTurn(func() {})
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	up := tea.KeyPressMsg{Code: tea.KeyUp}
	down := tea.KeyPressMsg{Code: tea.KeyDown}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }

	// walk presses k until done, failing if the recalled entry changes on the way.
	walk := func(label string, k tea.KeyPressMsg, done func() bool) {
		want := m.composer.textarea.Value()
		for i := 0; !done(); i++ {
			if i > 10 {
				t.Fatalf("%s: arrow never reached the edge of %q", label, want)
			}
			press(k)
			if m.composer.textarea.Value() != want {
				t.Fatalf("%s: arrow inside a recalled entry changed it to %q", label, m.composer.textarea.Value())
			}
		}
	}
	// recallDeep walks back to the oldest prompt then forward to the empty draft,
	// row by row through multi-row entries (↑ lands at the end, ↓ at the start).
	recallDeep := func(label string) {
		n := len(stub.history)
		for i := n - 1; i >= 0; i-- {
			press(up)
			if m.composer.textarea.Value() != stub.history[i] {
				t.Fatalf("%s: ↑ did not recall %q, got %q (idx=%d)", label, stub.history[i], m.composer.textarea.Value(), m.composer.historyIdx)
			}
			multiRow := m.composer.textarea.LineCount() > 1 || m.composer.textarea.LineInfo().Height > 1
			if multiRow && m.composer.cursorOnFirstRow() {
				t.Fatalf("%s: ↑ recalled %q with the cursor on its first row; it must land at the end", label, stub.history[i])
			}
			walk(label, up, func() bool { return m.composer.cursorOnFirstRow() })
		}
		press(up)
		if m.composer.textarea.Value() != stub.history[0] {
			t.Fatalf("%s: ↑ at the oldest prompt must be a no-op, got %q", label, m.composer.textarea.Value())
		}
		for i := 1; i <= n; i++ {
			press(down)
			want := ""
			if i < n {
				want = stub.history[i]
			}
			if m.composer.textarea.Value() != want || m.composer.textarea.Line() != 0 || m.composer.textarea.Column() != 0 {
				t.Fatalf("%s: ↓ should show %q with the cursor at the start, got %q line=%d col=%d (idx=%d)", label, want, m.composer.textarea.Value(), m.composer.textarea.Line(), m.composer.textarea.Column(), m.composer.historyIdx)
			}
			walk(label, down, func() bool { return m.composer.cursorOnLastRow() })
		}
		if m.composer.historyIdx != n {
			t.Fatalf("%s: history cursor not reset after returning to the draft, idx=%d", label, m.composer.historyIdx)
		}
	}
	// switchViaList uses the real key path: ↓ from the empty input enters the
	// agent list (caret on the active row), ↑/↓ move the caret, Enter switches
	// and keeps the caret in the list, esc returns to the input.
	esc := tea.KeyPressMsg{Code: tea.KeyEscape}
	switchViaList := func(target int) {
		press(down)
		if !m.switcher.focused {
			t.Fatalf("↓ from empty input did not enter the agent list (idx=%d)", m.composer.historyIdx)
		}
		for m.switcher.cursor < target {
			press(down)
		}
		for m.switcher.cursor > target {
			press(up)
		}
		press(enter)
		if m.active != target {
			t.Fatalf("switch to %d failed, active=%d", target, m.active)
		}
		if !m.switcher.focused || m.switcher.cursor != target {
			t.Fatalf("enter left the agent list (in=%v cursor=%d); the caret must stay on the selected row", m.switcher.focused, m.switcher.cursor)
		}
		press(esc)
		if m.switcher.focused {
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
	m.composer.textarea.SetValue("half-typed draft")
	press(down)
	if !m.switcher.focused {
		t.Fatalf("↓ with a draft did not enter the agent list (stuck): idx=%d", m.composer.historyIdx)
	}
	press(up) // at the top row → back to the input
	if m.switcher.focused {
		t.Fatal("↑ from the top row did not return to the input")
	}
	if m.composer.textarea.Value() != "half-typed draft" {
		t.Fatalf("draft was lost entering/leaving the agent list, got %q", m.composer.textarea.Value())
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
	got := historyTexts(seedFromConversation(nil, items, ""))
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

// The terminal's own file holds the shell commands the user typed; the conversation holds a record of each, and may hold text that opens like one and that nobody typed.
func TestRecallAfterAResumeLeavesOutTextNobodyTyped(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", history: []string{"!make test", "/review the diff"}, convHistory: []HistoryItem{
		{Kind: "user", Text: "<shell-input>make test</shell-input>\n<shell-stdout>ok</shell-stdout>"},
		{Kind: "user", Text: "/deploy staging"},
		{Kind: "user", Text: "/review the diff", Untyped: true},
		{Kind: "user", Text: "/review !`touch ran`", Untyped: true},
		// An older daemon marks nothing.
		{Kind: "user", Text: "!touch ran"},
		{Kind: "user", Text: "\n !touch ran"},
	}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, ResumeHistory: true}), 80, 24)
	for _, want := range []struct {
		text  string
		shell bool
	}{{"/deploy staging", false}, {"/review the diff", false}, {"!make test", true}, {"!make test", true}} {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
		if got := m.composer.value(); got != want.text || m.composer.shell != want.shell {
			t.Fatalf("recalled %q in shell mode %v, want %q in %v", got, m.composer.shell, want.text, want.shell)
		}
	}
}

func TestSeedFromConversationKeepsAPasteFromAnotherSession(t *testing.T) {
	const text = "[Pasted text #1 +2 lines] and [Pasted text #2 +3 lines]"
	here := serverapi.PasteRef{Placeholder: "[Pasted text #1 +2 lines]", Id: 1, Session: "here"}
	elsewhere := serverapi.PasteRef{Placeholder: "[Pasted text #2 +3 lines]", Id: 2, Session: "elsewhere"}
	named := PasteView{Placeholder: here.Placeholder, Id: here.Id}
	typed := []InputEntry{{Text: text, Pastes: []serverapi.PasteRef{here, elsewhere}}}
	got := seedFromConversation(typed, []HistoryItem{{Kind: "user", Text: text, Pastes: []PasteView{named}}}, "here")
	require.Equal(t, []InputEntry{{Text: text, Pastes: []serverapi.PasteRef{here, elsewhere}}}, got)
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

	for _, h := range historyTexts(m.composer.inputHistory) {
		if strings.HasPrefix(h, "<command-input>") || strings.HasPrefix(h, "<shell-input>") {
			t.Errorf("recorded block leaked into recall history: %q (all: %v)", h, m.composer.inputHistory)
		}
	}
	found := false
	for _, h := range historyTexts(m.composer.inputHistory) {
		if h == "real prompt" {
			found = true
		}
	}
	if !found {
		t.Errorf("real prompt missing from recall history, got %v", m.composer.inputHistory)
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
	requirePhase(t, m, phaseIdle)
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
	requirePhase(t, m, phaseTurn)
}

// The allocation picked for a prompt that waited on the picker lands above that prompt, where the session files it.
func TestFSAllocationNoticeLandsAboveThePromptThatWaitedOnIt(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	u, _ := deferredTurnFS(t, stub, "audit the config loader").Update(prodAllocation)
	u, _ = u.(FSModel).Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	u, _ = u.(FSModel).Update(SessionNoticeMsg{Text: "Allocation: prod"})
	m := u.(FSModel)
	text := itemTexts(m, m.sessions[0])
	if notice, prompt := strings.Index(text, "Allocation: prod"), strings.Index(text, "audit the config loader"); notice < 0 || notice > prompt {
		t.Errorf("want the allocation above the prompt it was picked for:\n%s", text)
	}
}

// A turn started under the allocation picker keeps running; the waiting prompt goes back to the input.
func TestFSAllocationPickLeavesATurnThatStartedUnderIt(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	u, _ := deferredTurnFS(t, stub, "audit the config loader").Update(prodAllocation)
	m := u.(FSModel)
	u, _ = m.Update(TurnStartedMsg{Session: rootSessionID, Events: make(chan any), Cancel: func() {}})
	u, cmd := u.(FSModel).Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = u.(FSModel)
	collectCmdMsgs(cmd)
	if len(stub.turnPrompts) != 0 {
		t.Fatalf("turn prompts = %v, want no second turn over the running one", stub.turnPrompts)
	}
	if got := m.composer.textarea.Value(); got != "audit the config loader" {
		t.Errorf("input = %q, want the waiting prompt back", got)
	}
	if !transcriptHas(m.cur().items, "main is still working; wait for its turn to finish.") {
		t.Error("no notice that main is still working")
	}
}

// A turn a closing surface starts takes typed keys, as any turn does.
func TestFSTurnStartedByASurfaceTakesTypedKeys(t *testing.T) {
	for name, start := range map[string]func(t *testing.T) FSModel{
		"allocation pick": func(t *testing.T) FSModel {
			u, _ := deferredTurnFS(t, &stubAgent{mode: "accept-edits"}, "audit the config loader").Update(prodAllocation)
			return fsKey(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyEnter})
		},
		"mcp prompt": func(t *testing.T) FSModel {
			m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24), "/mcp__github__pr_review 456")
			next, _ := m.Update(mcpPromptResultMsg{from: requireSurface[*mcpPromptSpinner](t, m), echo: "/mcp__github__pr_review 456", prompt: "Review PR 456"})
			return next.(FSModel)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := start(t)
			requirePhase(t, m, phaseTurn)
			m = fsKey(t, m, tea.KeyPressMsg{Code: 'h', Text: "h"})
			if got := m.composer.textarea.Value(); got != "h" {
				t.Errorf("input = %q, want the key typed during the turn", got)
			}
		})
	}
}

func TestFSAllocationDismissReturnsTheDeferredPrompt(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	u, _ := deferredTurnFS(t, stub, "audit the config loader").Update(prodAllocation)
	m := fsKey(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.host.owner() != nil {
		t.Fatalf("owner = %T, want the picker closed", m.host.owner())
	}
	if got := m.composer.textarea.Value(); got != "audit the config loader" {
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
		if got := m.composer.textarea.Value(); got != "audit the config loader" {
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
	m.catalog.models = []parallelworks.ModelEntry{{ID: "org:OpenAI/gpt-5"}}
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
	if p := requireSurface[*modelPickerSurface](t, m); !p.loading() || m.startup == nil {
		t.Errorf("the startup picker should fetch its list from Init: loading %v", p.loading())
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
	m.composer.textarea.SetValue("/model")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = u.(FSModel)
	p := requireSurface[*modelPickerSurface](t, m)
	if p.loading() || cmd != nil {
		t.Fatalf("expected the list from the catalog, got loading %v and a command", p.loading())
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
	if m.catalog.models == nil {
		t.Fatal("catalog not populated after fetch")
	}
	updated, _ := m.Update(authResultMsg{result: "Re-authenticated as user."})
	m = updated.(FSModel)
	if m.catalog.models != nil {
		t.Fatal("catalog should be cleared after re-authentication")
	}
}

// Regression: a stopped turn's end event must clear the session's snapshot (the event
// handlers guard on s.events), and the stop must reflect onto running children at once,
// or late events leak back in and the spinner never stops.
func TestFSInterruptClearsSessionState(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any, 1)
	m.cur().events = ch
	m.cur().cancelTurn = func() {}
	root := m.sessions[0]
	root.events = ch
	root.cancelTurn = m.cur().cancelTurn
	child := &agentSession{id: "task-1", name: "child", taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	next, _ := m.interruptTurn()
	m = endStoppedTurn(t, next.(FSModel))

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
	requirePhase(t, m, phaseIdle)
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

func TestStoppingAChildsShellLeavesItsRowUnstopped(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "a", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, background: true}
	child.beginShell("make test", func() {})
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	before := len(m.sessions[0].items)

	m.stopSession(1)

	if child.stopped {
		t.Error("stopping the user's own `!` in a child's window marked the agent's run stopped")
	}
	if len(m.sessions[0].items) != before {
		t.Errorf("stopping a child's `!` drew a line in the main transcript: %#v", m.sessions[0].items[before:])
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
	requireSurface[*switchSpinner](t, m)
	if rootStub.clearedCount != 0 {
		t.Fatal("/clear ran on the update loop instead of the command goroutine")
	}
	m.relayout()
	if !strings.Contains(ansi.Strip(m.View().Content), "Switching session...") {
		t.Error("the switching state should render a progress line")
	}
	m = completeSessionSwitch(t, m, cmd)
	requireIdle(t, m)
	if rootStub.clearedCount != 1 {
		t.Errorf("ClearSubagents calls after completion = %d, want 1", rootStub.clearedCount)
	}

	next, cmd = m.resumeSelected(SessionInfo{Id: "saved-1"}, false)
	m = next.(FSModel)
	requireSurface[*switchSpinner](t, m)
	if rootStub.resumedSession != "" {
		t.Fatal("the resume ran on the update loop instead of the command goroutine")
	}
	m = completeSessionSwitch(t, m, cmd)
	if rootStub.resumedSession != "saved-1" {
		t.Fatalf("resumedSession after completion = %q, want saved-1", rootStub.resumedSession)
	}
	requirePhase(t, m, phaseIdle)
	if !m.composer.textarea.Focused() {
		t.Error("completion should restore the composer's focus")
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

	m.composer.textarea.SetValue("root draft")
	m.switchSession(1)
	if got := m.composer.textarea.Value(); got != "" {
		t.Errorf("child textarea = %q, want empty", got)
	}
	m.composer.textarea.SetValue("child draft")
	m.switchSession(0)
	if got := m.composer.textarea.Value(); got != "root draft" {
		t.Errorf("root draft lost: %q", got)
	}
	m.switchSession(1)
	if got := m.composer.textarea.Value(); got != "child draft" {
		t.Errorf("child draft lost: %q", got)
	}
}

// A peer's turn on a session the window isn't viewing moves that session's phase.
func TestBackgroundEventsMoveTheirOwnPhase(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "c", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)

	next, _ := m.Update(TurnStartedMsg{Session: rootSessionID, Events: make(chan any)})
	m = next.(FSModel)
	m.switchSession(0)
	requireWorking(t, m)

	m.switchSession(1)
	next, _ = m.Update(agentTurnDoneMsg{Content: "done", Session: rootSessionID})
	m = next.(FSModel)
	m.switchSession(0)
	requireIdle(t, m)
}

// Another client's turn that starts while this window's message is on its way is drained, so ours reseeds it in at its end.
func TestFSForeignTurnBehindOurSubmitShowsWhenOursEnds(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.composer.textarea.SetValue("hello")
	next, submit := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)

	foreign := make(chan any)
	next, _ = m.Update(TurnStartedMsg{Session: rootSessionID, Events: foreign})
	m = next.(FSModel)
	close(foreign)

	stub.convHistory = []HistoryItem{
		{Kind: "assistant", Text: "The build agent finished: all green."},
		{Kind: "user", Text: "hello"},
		{Kind: "assistant", Text: "hi"},
	}
	m = deliverStart(t, m, submit)
	next, _ = m.Update(agentTurnDoneMsg{Content: "hi", Session: rootSessionID})
	m = next.(FSModel)
	if got := itemTexts(m, m.cur()); !strings.Contains(got, "The build agent finished: all green.") {
		t.Fatalf("the drained turn never reached the transcript:\n%s", got)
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
	requireConfirm(t, m, "rm -rf build")
	if got := promptField(m, "Agent"); got != "audit" {
		t.Errorf("confirm agent = %q, want the child's name", got)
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
	msg := nextStreamMsg(ch, rootSessionID)
	cm, ok := msg.(ConfirmRequestMsg)
	if !ok {
		t.Fatalf("got %T, want ConfirmRequestMsg", msg)
	}
	if cm.Session != "task-5" {
		t.Errorf("session = %q, want the pre-stamped task-5", cm.Session)
	}

	ch <- ConfirmRequestMsg{Command: "c", Result: make(chan ConfirmResult, 1)}
	cm = nextStreamMsg(ch, rootSessionID).(ConfirmRequestMsg)
	if cm.Session != rootSessionID {
		t.Errorf("unstamped confirm session = %q, want the channel's root", cm.Session)
	}
}

// Background subagent events arrive out-of-band via SubagentEventMsg with no
// turn channel at all; they must drive the same session lifecycle, and a root
// interrupt must not mark a background child as interrupted. On the transcript
// a detached child is a launch notice and, later, a finished line, never a block.
func TestFSBackgroundSubagentLifecycle(t *testing.T) {
	root := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-8": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: root})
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

	m = beginTurn(t, m, "keep scanning")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if root.turnCtxs[0].Err() == nil {
		t.Fatal("esc did not stop the root turn")
	}
	if !s.taskRunning || strings.Contains(agentRowOf(t, m, "long scan"), errorStyle.Render("○")) {
		t.Error("root interrupt wrongly stopped the background child")
	}

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-8", Summary: "5 tool uses"})
	m = next.(FSModel)
	if s.taskRunning || !strings.Contains(agentRowOf(t, m, "long scan"), dimStyle.Render("○")) {
		t.Error("background end not applied to the session")
	}
	next, _ = m.Update(deliveredMsg("task-8", "long scan", "completed", "Scanned 40 files."))
	m = next.(FSModel)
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
	next, _ = m.Update(deliveredMsg("task-1", "scan repo", "completed", "Done."))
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
		{Kind: "tool_result", Text: "The user sent a message while subagent task-2 (scan pkg) ran, so it moved to the background and keeps working."},
		{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"description":"inline check","prompt":"p"}`},
		{Kind: "tool_result", Text: "all clear\n\n(subagent_id: task-3 — pass it as task_id for follow-up work in the same context)"},
	}, 80, "", nil)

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

	if command, agent := promptField(m, "Command"), promptField(m, "Agent"); command != "make deploy-a" || agent != "worker-a" {
		t.Fatalf("dialog shows %q/%q, want the FIRST child's request kept on screen", command, agent)
	}
	if n := waitingRequests(m); n != 1 {
		t.Fatalf("requests waiting = %d, want 1", n)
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
	if command, agent := promptField(m, "Command"), promptField(m, "Agent"); command != "make deploy-b" || agent != "worker-b" {
		t.Fatalf("after answering, dialog = %q/%q, want the queued child's request replayed", command, agent)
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
	if command := promptField(m, "Command"); command != "" {
		t.Errorf("queue not drained: %q still on screen", command)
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
	if m.host.prompting() {
		t.Error("a prompt survived the interrupt")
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

	p := requireSurface[*confirmPrompt](t, m)
	for name, s := range map[string]string{"command": p.command, "reason": p.reason} {
		if strings.ContainsAny(s, "\x1b\r\x07") {
			t.Errorf("%s kept control characters: %q", name, s)
		}
	}
	if !strings.Contains(p.command, "rm -rf ~") {
		t.Errorf("sanitizing hid part of the command: %q", p.command)
	}
}

func TestConfirmNamesHiddenCharacters(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	rlo := string(rune(0x202e))
	next, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf ./build/" + rlo + "gnp.daolpu", Reason: "shell", Result: make(chan ConfirmResult, 1)})
	m = next.(FSModel)

	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "rm -rf ./build/‹U+202E›gnp.daolpu") {
		t.Errorf("want the override named so the command reads in the order it runs:\n%s", view)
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

	next, cmd := m.resumeSelected(SessionInfo{Id: "saved-1"}, false)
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
	m.sessions[0].draft.text = "half-typed prompt"

	next, cmd := m.resumeSelected(SessionInfo{Id: "saved-1"}, false)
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
	if m.sessions[0].draft.text != "half-typed prompt" {
		t.Errorf("the draft must survive a refused resume, got %q", m.sessions[0].draft.text)
	}
	requirePhase(t, m, phaseIdle)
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

	next, cmd := m.resumeSelected(SessionInfo{Id: "saved-1"}, false)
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

	next, cmd := m.resumeSelected(SessionInfo{Id: "saved-1"}, false)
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
	for _, name := range serverapi.AgentColorNames {
		if _, ok := agentColorStyle(name); !ok {
			t.Errorf("AgentColorNames entry %q has no color code", name)
		}
	}
	if _, ok := agentColorStyle("mauve"); ok {
		t.Error("unknown colors must fall back to default styling")
	}
}

// enter keeps the caret in the list, so ↑ right after moves it rather than recalling history.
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
	if !m.switcher.focused || m.switcher.cursor != 0 {
		t.Fatalf("↓ did not enter the list at the active row (in=%v cursor=%d)", m.switcher.focused, m.switcher.cursor)
	}
	press(down)
	press(enter)
	if m.active != 1 || !m.switcher.focused || m.switcher.cursor != 1 {
		t.Fatalf("enter: active=%d in=%v cursor=%d, want caret kept on the selected child", m.active, m.switcher.focused, m.switcher.cursor)
	}
	press(up)
	if !m.switcher.focused || m.switcher.cursor != 0 {
		t.Fatalf("↑ after enter: in=%v cursor=%d, want caret moved up the list", m.switcher.focused, m.switcher.cursor)
	}
	if got := m.composer.textarea.Value(); got != "" {
		t.Fatalf("↑ after enter recalled history into the input: %q", got)
	}
	press(up) // past the top row → back to the input
	if m.switcher.focused {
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
	if !m.switcher.focused || m.switcher.cursor != 1 {
		t.Fatalf("in=%v cursor=%d, want the caret on the viewed child's row", m.switcher.focused, m.switcher.cursor)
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
	if promptField(m, "Command") != "find . | wc -l" || m.activeID() != rootSessionID {
		t.Fatalf("confirm not shown in place: active=%q footer:\n%s", m.activeID(), footerText(m))
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // approve
	m = next.(FSModel)
	if r := <-resp; !r.Allowed {
		t.Fatal("approve did not allow the command")
	}
	requireIdle(t, m)

	// Denying an out-of-band confirm returns to the composer the same way.
	respDeny := make(chan ConfirmResult, 1)
	next, _ = m.Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Agent: "audit", Session: "task-3", Result: respDeny})
	m = next.(FSModel)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(FSModel)
	if r := <-respDeny; r.Allowed {
		t.Fatal("esc did not deny the out-of-band confirm")
	}
	requireIdle(t, m)

	// The same prompt during a live turn still returns to the running turn.
	m = beginTurn(t, m, "clean up")
	resp2 := make(chan ConfirmResult, 1)
	next, _ = m.Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Session: rootSessionID, Result: resp2})
	m = next.(FSModel)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape}) // deny
	m = next.(FSModel)
	if r := <-resp2; r.Allowed {
		t.Fatal("esc did not deny")
	}
	requireWorking(t, m)
}

// A switch lets go of the outgoing turns only once the resume has moved on, so
// their sessions keep running them.
func TestFSResumeLetsGoOfTurnsOnlyOnceItSucceeds(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	cancelled := false
	next, _ := m.Update(TurnStartedMsg{Session: "task-1", Events: make(chan any), Cancel: func() { cancelled = true }})
	m = next.(FSModel)

	next, _ = m.resumeSelected(SessionInfo{Id: "20240101-000000-abcd"}, false)
	m = next.(FSModel)
	switching := requireSurface[*switchSpinner](t, m)
	if cancelled || !child.turnInFlight() {
		t.Fatal("the switch let go of the child's turn before the resume moved on")
	}
	next, _ = m.Update(resumeSessionResultMsg{from: switching, sel: SessionInfo{Id: "20240101-000000-abcd"}, resumed: ResumedSession{StartFeed: func() {}}})
	m = next.(FSModel)
	if !cancelled {
		t.Fatal("the resumed window still holds the outgoing child's turn")
	}
}

// A refused resume leaves every outgoing turn as it was.
func TestFSRefusedResumeKeepsOutgoingTurns(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	cancelled := false
	next, _ := m.Update(TurnStartedMsg{Session: "task-1", Events: make(chan any), Cancel: func() { cancelled = true }})
	m = next.(FSModel)

	next, _ = m.resumeSelected(SessionInfo{Id: "20240101-000000-abcd"}, false)
	m = next.(FSModel)
	switching := requireSurface[*switchSpinner](t, m)
	next, _ = m.Update(resumeSessionResultMsg{from: switching, err: errors.New("session is live in another process")})
	m = next.(FSModel)

	if cancelled || !child.turnInFlight() {
		t.Fatal("a refused resume stopped the child's turn")
	}
}

// The session's history ends a running turn with the reply streamed before the window opened; the turn's next
// chunks continue that reply, while a turn another window starts begins its own.
func TestAdoptedTurnContinuesTheReplyItStreamed(t *testing.T) {
	replies := func(m FSModel) []string {
		var out []string
		for _, item := range m.sessions[0].items {
			if reply, ok := item.(*assistantItem); ok {
				out = append(out, reply.raw)
			}
		}
		return out
	}
	for _, adopted := range []bool{true, false} {
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
		m.seedHistory([]HistoryItem{{Kind: "user", Text: "run the release checklist"}, {Kind: "assistant", Text: "Running the release "}})
		started := TurnStartedMsg{Session: RootSessionID, Events: make(chan any), Cancel: func() {}}
		if adopted {
			started.StartedAt = time.Now()
		}
		m, _ = updated(m, started)
		m, _ = updated(m, agentStreamChunkMsg{Content: "checklist.", Session: rootSessionID})
		want := []string{"Running the release ", "checklist."}
		if adopted {
			want = []string{"Running the release checklist."}
		}
		if got := replies(m); !slices.Equal(got, want) {
			t.Errorf("adopted=%v: replies %q, want %q", adopted, got, want)
		}
	}
}

// A window opened mid-thought continues the thought its history ended with, with no seam, and counts the time it ran
// before; a thought that had finished takes the next one as a part of its own.
func TestAdoptedTurnContinuesTheThoughtItStreamed(t *testing.T) {
	for _, tc := range []struct {
		thinking bool
		raw      string
	}{
		{thinking: true, raw: "**Designing favicon state sync**\n\n**Finishing the tab change**"},
		{thinking: false, raw: "**Designing favicon state sync**\n\n**Finishing the tab\n\n change**"},
	} {
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
		m.seedHistory([]HistoryItem{{Kind: "user", Text: "yes"}, {Kind: "thinking", Text: "**Designing favicon state sync**\n\n**Finishing the tab", DurationMs: 180_000}})
		m, _ = updated(m, TurnStartedMsg{Session: RootSessionID, Events: make(chan any), Cancel: func() {}, StartedAt: time.Now(), Thinking: tc.thinking})
		m, _ = updated(m, agentReasoningMsg{Content: " change**", Session: rootSessionID})
		m, _ = updated(m, agentToolStartMsg{Name: "Bash", Args: `{"command":"pnpm test"}`, CallID: "c1", Session: rootSessionID})

		var thoughts []*thinkingItem
		for _, it := range m.cur().items {
			if th, ok := it.(*thinkingItem); ok {
				thoughts = append(thoughts, th)
			}
		}
		if len(thoughts) != 1 || thoughts[0].streaming || thoughts[0].raw != tc.raw || thoughts[0].duration < 3*time.Minute {
			t.Errorf("thinking=%v: thoughts %+v, want one finished thought %q", tc.thinking, thoughts, tc.raw)
		}
	}
}

// A turn already running when the window opened the session counts from when it began.
func TestAdoptedTurnCountsFromWhenItBegan(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	next, _ := m.Update(TurnStartedMsg{Session: RootSessionID, Events: make(chan any), Cancel: func() {}, StartedAt: time.Now().Add(-2 * time.Hour)})
	m = next.(FSModel)
	if view := m.activityView(); !strings.Contains(view, "2h0m") {
		t.Fatalf("the activity line reads %q, want the turn's two hours", view)
	}
}

// The resumed session's prompts and events wait on the window, which takes them
// once it has reset onto the session.
func TestResumeStartsTheResumedSessionsFeed(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	next, _ := m.resumeSelected(SessionInfo{Id: "20240101-000000-abcd"}, false)
	m = next.(FSModel)
	switching := requireSurface[*switchSpinner](t, m)
	started := 0
	m.Update(resumeSessionResultMsg{from: switching, sel: SessionInfo{Id: "20240101-000000-abcd"}, resumed: ResumedSession{StartFeed: func() { started++ }}})
	if started != 1 {
		t.Fatalf("the resume started the session's feed %d times, want once", started)
	}
}

// A session opened in another project shows that project: its banner and path,
// its input history, and its settings.
func TestResumeShowsTheResumedSessionsProject(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", history: []string{"deploy here"}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Workspace: "/launch", Banner: Banner{Note: "launch banner"}}), 120, 24)
	next, _ := m.resumeSelected(SessionInfo{Id: "20240101-000000-abcd", Workspace: "/elsewhere"}, false)
	m = next.(FSModel)
	switching := requireSurface[*switchSpinner](t, m)
	agent.history, agent.reduceMotion, agent.mouseClicks = []string{"deploy elsewhere"}, true, true
	next, _ = m.Update(resumeSessionResultMsg{from: switching, sel: SessionInfo{Id: "20240101-000000-abcd", Workspace: "/elsewhere"},
		resumed: ResumedSession{Workspace: "/elsewhere", Banner: Banner{Note: "elsewhere banner"}, StartFeed: func() {}}})
	m = next.(FSModel)

	if !transcriptHas(m.cur().items, "elsewhere banner") || transcriptHas(m.cur().items, "launch banner") {
		t.Error("the transcript keeps the launch project's banner")
	}
	if place := ansi.Strip(m.footerPlace()); !strings.Contains(place, "/elsewhere") {
		t.Errorf("the status line reads %q, want the resumed project's path", place)
	}
	if texts := historyTexts(m.composer.inputHistory); !slices.Contains(texts, "deploy elsewhere") || slices.Contains(texts, "deploy here") {
		t.Errorf("input history = %v, want the resumed project's", m.composer.inputHistory)
	}
	if !m.reduceMotion || !m.mouseClicks {
		t.Error("reduce motion and mouse clicks ignore the resumed project's settings")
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
	root.streaming = &assistantItem{streaming: true, raw: "half-written"}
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
	rootAgent, childAgent := &stubAgent{mode: "accept-edits"}, &stubAgent{mode: "accept-edits"}
	rootAgent.subagentsByID = map[string]AgentRunner{"task-1": childAgent}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootAgent})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: childAgent, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m = beginTurn(t, m, "deploy the service")
	m.switchSession(1) // view the child
	m = beginTurn(t, m, "audit the config")
	m = submitFS(t, m, "keep me")

	resp := make(chan ConfirmResult, 1)
	u, _ := m.Update(ConfirmRequestMsg{Command: "make deploy", Reason: "shell", Session: rootSessionID, Result: resp}) // the root's own turn owns this prompt
	m = u.(FSModel)
	requireConfirm(t, m, "make deploy")

	u, _ = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = u.(FSModel)

	if rootAgent.turnCtxs[0].Err() == nil {
		t.Error("ctrl+c on a root-owned confirm did not stop the root turn")
	}
	if childAgent.turnCtxs[0].Err() != nil {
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
	m = beginTurn(t, m, "ship it") // root turn runs in the background
	m.switchSession(1)

	resp := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "make deploy", Reason: "shell", Session: rootSessionID, Result: resp})
	m = next.(FSModel)
	if promptField(m, "Command") != "make deploy" || m.activeID() != "task-1" {
		t.Fatalf("active=%q footer:\n%s\nwant the dialog in place over the child view", m.activeID(), footerText(m))
	}
	if got := promptField(m, "Agent"); got != "main" {
		t.Errorf("confirm agent = %q, want the owning session's name", got)
	}
}

// The moment a child's report enters the main conversation must be visible in
// the root transcript, whichever session the user is viewing.
func TestFSSubagentDeliveredNoticeAppendsToRoot(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(deliveredMsg("task-1", "probe", "completed", "438 Go files"))
	m = next.(FSModel)
	var found bool
	for _, it := range m.cur().items {
		if n, ok := it.(*taskNoticeItem); ok && strings.Contains(ansi.Strip(strings.Join(n.render(80), "\n")), `Agent "probe" finished`) {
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
	next, _ = m.Update(messageMsg("task-2", "child", "hit a blocker"))
	m = next.(FSModel)
	found = false
	for _, it := range m.sessions[0].items {
		if n, ok := it.(*taskNoticeItem); ok && strings.Contains(ansi.Strip(strings.Join(n.render(80), "\n")), "Message from child") {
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

// The composer's cursor hides while the caret is in the agent list, after enter too, and returns on every way out.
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
	if !m.switcher.focused || m.composer.textarea.Focused() {
		t.Fatalf("in list: focused=%v, want the composer cursor hidden", m.composer.textarea.Focused())
	}
	press(up) // past the top row → input
	if m.switcher.focused || !m.composer.textarea.Focused() {
		t.Fatalf("↑ exit: in=%v focused=%v, want the cursor back", m.switcher.focused, m.composer.textarea.Focused())
	}

	press(down)
	press(esc)
	if m.switcher.focused || !m.composer.textarea.Focused() {
		t.Fatalf("esc exit: in=%v focused=%v, want the cursor back", m.switcher.focused, m.composer.textarea.Focused())
	}

	press(down)
	press(down)
	press(enter) // view the child; the caret stays in the list
	if !m.switcher.focused || m.composer.textarea.Focused() {
		t.Fatalf("after enter: in=%v focused=%v, want the cursor still hidden", m.switcher.focused, m.composer.textarea.Focused())
	}
	press(tea.KeyPressMsg{Code: 'h', Text: "h"}) // typing falls through to the input
	if m.switcher.focused || !m.composer.textarea.Focused() {
		t.Fatalf("typing exit: in=%v focused=%v, want the cursor back", m.switcher.focused, m.composer.textarea.Focused())
	}
	if got := m.composer.textarea.Value(); got != "h" {
		t.Fatalf("typed rune lost on the way out of the list: %q", got)
	}
}

// A turn ending under the agent list leaves the caret there.
func TestFSTurnEndingInTheAgentListKeepsTheCaretThere(t *testing.T) {
	m := beginTurn(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24), "review the parser")
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})

	next, _ := m.Update(agentTurnDoneMsg{Session: rootSessionID, Content: "done", Iterations: 1})
	m = next.(FSModel)
	if !m.switcher.focused || m.composer.textarea.Focused() {
		t.Fatalf("turn done: in=%v focused=%v, want the caret still in the list", m.switcher.focused, m.composer.textarea.Focused())
	}
}

// A paste in the agent list takes the caret back and lands in the composer, as a typed key does.
func TestFSPasteInTheAgentListLandsInTheComposer(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if !m.switcher.focused {
		t.Fatal("↓ did not enter the agent list")
	}

	next, _ := m.Update(tea.PasteMsg{Content: "hello"})
	m = next.(FSModel)
	if m.switcher.focused || !m.composer.textarea.Focused() || m.composer.textarea.Value() != "hello" {
		t.Fatalf("in=%v focused=%v value=%q, want the paste in the composer with the caret back", m.switcher.focused, m.composer.textarea.Focused(), m.composer.textarea.Value())
	}
}

// Approvals say who approved what for which agent, by the authenticated username.
func TestFSUsernameIdentity(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", username: "bob"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	child := &agentSession{id: "task-3", name: "audit", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true, color: "blue"}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-3"] = child
	resp := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "find . | wc -l", Reason: "shell", Agent: "audit", Session: "task-3", Result: resp})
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
	if !strings.Contains(decision, dimStyle.Render(textutil.Clip("find . | wc -l", 70))) {
		t.Errorf("command line is not dimmed: %q", decision)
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
	if !m.switcher.focused {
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
	if m.switcher.focused {
		t.Fatal("ctrl+x did not return to the input")
	}
}

func TestFSStoppedTaskEndsOnOneInterruptedLine(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(m *FSModel)
	}{
		{name: "stopped here", stop: func(m *FSModel) { m.stopSession(1) }},
		{name: "stopped from another window"},
		{name: "every agent stopped here", stop: (*FSModel).stopAllAgents},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
			next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "long scan", Background: true})
			m = next.(FSModel)
			if tc.stop != nil {
				tc.stop(&m)
				if s := m.sessionByID["task-1"]; s != nil && s.taskRunning {
					t.Fatal("the stop left the task running")
				}
			}
			next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "3 tool uses", IsError: true, Interrupted: true})
			m = next.(FSModel)
			got := rootTranscriptText(m)
			if strings.Count(got, `Agent "long scan" interrupted`) != 1 || strings.Contains(strings.ToLower(got), "failed") {
				t.Fatalf("want one interrupted line and no failure:\n%s", got)
			}
			if s := m.sessionByID["task-1"]; s != nil && (s.failed || !strings.Contains(agentRowOf(t, m, "long scan"), errorStyle.Render("○"))) {
				t.Fatalf("want the row's dot red for the stop, not the task failed: failed=%v", s.failed)
			}
		})
	}
}

func TestFSStoppedTaskBlockReadsInterrupted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		child   bool
		history []HistoryItem
	}{
		{name: "a block drawn before /clear, with no session"},
		{name: "a block rebuilt from history while its task runs", child: true, history: []HistoryItem{{Kind: "user", Text: "scan it"}, {Kind: "tool_call", ToolName: "Task", ToolArgs: `{"description":"long scan"}`}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubAgent{mode: "accept-edits", convHistory: tc.history}
			if tc.child {
				stub.subagentsByID = map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}
			}
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
			next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "long scan"})
			m = next.(FSModel)
			if tc.history != nil {
				m.reseedFromHistory(m.sessions[0])
			}
			next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "3 tool uses", IsError: true, Interrupted: true})
			m = next.(FSModel)
			if got := rootTranscriptText(m); strings.Contains(got, "working") || strings.Contains(got, "Done") || !strings.Contains(got, "interrupted") {
				t.Fatalf("the stopped task doesn't read as stopped:\n%s", got)
			}
		})
	}
}

// x on a child's prompted turn freezes that turn's run time, not the hour since its task began.
func TestStoppingAChildsTurnKeepsItsOwnRunTime(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}, started: time.Now().Add(-time.Hour), doneAt: time.Now().Add(-59 * time.Minute), ranFor: time.Minute}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	child.beginTurn(func() {})
	child.openTurn(make(chan any))
	m.stopSession(1)
	row := agentRowOf(t, m, "scan")
	if !strings.Contains(row, errorStyle.Render("○")) || strings.Contains(ansi.Strip(row), "1h") || strings.Contains(ansi.Strip(row), "1m") {
		t.Errorf("row = %q, want a red dot and the stopped turn's own few seconds", ansi.Strip(row))
	}
}

// A stop that races the task's own end gives way to the daemon's word that it finished.
func TestATaskThatFinishesDespiteAStopReadsDone(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = next.(FSModel)
	m.stopSession(1)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "2 tool uses"})
	m = next.(FSModel)
	if row := agentRowOf(t, m, "scan"); !strings.Contains(row, dimStyle.Render("○")) {
		t.Errorf("row = %q, want a plain dot, not a stop's red, once the daemon says the task finished", row)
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

	next, _ = m.Update(deliveredMsg("task-1", "audit", "failed", "Error: provider overloaded"))
	m = next.(FSModel)
	rendered := rootTranscriptText(m)
	if !strings.Contains(rendered, `Agent "audit" failed`) || strings.Contains(rendered, `Agent "audit" finished`) {
		t.Fatalf("failed task rendered as:\n%s", rendered)
	}
	if row := agentRowOf(t, m, "audit"); !strings.Contains(row, errorStyle.Render("○")) {
		t.Fatalf("the failed agent's dot isn't red: %q", row)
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
		t.Fatal("rerun did not clear the failed mark; the new run's dot would stay red")
	}
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "2 tool uses"})
	m = next.(FSModel)
	if row := agentRowOf(t, m, "audit"); !strings.Contains(row, dimStyle.Render("○")) {
		t.Fatalf("a successful rerun's dot isn't plain again: %q", row)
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

// x dismisses a finished child's row without relabelling it interrupted, and stops a running child in place.
func TestFSStopKeyDismissesFinishedChild(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "2 tool uses"})
	m = next.(FSModel)
	next, _ = m.Update(deliveredMsg("task-1", "scan", "completed", "Done."))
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
	if !slices.Equal(stub.dismissed, []string{"task-1"}) {
		t.Errorf("dismissed on the daemon = %v, want task-1, so other windows drop it too", stub.dismissed)
	}
	if m.switcher.focused {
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
	if s == nil || !strings.Contains(agentRowOf(t, m, "scan"), errorStyle.Render("○")) || len(stub.stopped) != 1 {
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

// Another window's dismissal drops the row here, but not the one being viewed, one at work, or one holding a draft.
func TestFSDismissalFromAnotherWindow(t *testing.T) {
	m := idleChildrenFS(t, 4)
	m.switchSession(slices.IndexFunc(m.sessions, func(s *agentSession) bool { return s.id == "task-2" }))
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-3", Description: "scout 3", Background: true})
	m = next.(FSModel)
	m.sessionByID["task-4"].draft.text = "also check go.mod before you finish"

	for _, id := range []string{"task-1", "task-2", "task-3", "task-4"} {
		next, _ = m.Update(SubagentEventMsg{Type: serverapi.EventSubagentDismissed, ID: id})
		m = next.(FSModel)
	}
	if m.sessionByID["task-1"] != nil || slices.ContainsFunc(m.sessions, func(s *agentSession) bool { return s.id == "task-1" }) {
		t.Error("the idle child another window dismissed is still listed")
	}
	if m.activeID() != "task-2" || m.sessionByID["task-2"] == nil {
		t.Errorf("active=%q: the child being viewed was taken out from under the reader", m.activeID())
	}
	if m.sessionByID["task-3"] == nil {
		t.Error("a running child was dropped")
	}
	if m.sessionByID["task-4"] == nil {
		t.Error("a child holding an unsent draft was dropped, and the draft with it")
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
		next, _ = m.Update(deliveredMsg(id, fmt.Sprintf("scout %d", i), "completed", "Done."))
		m = next.(FSModel)
	}
	return m
}

func fireEvict(t *testing.T, m FSModel) FSModel {
	t.Helper()
	next, _ := m.Update(idleEvictMsg{gen: m.switcher.evictGen})
	return next.(FSModel)
}

func switcherText(m FSModel) string { return ansi.Strip(m.switcherView()) }

func caretToAnchor(t *testing.T, m FSModel, id string) FSModel {
	t.Helper()
	for range len(m.sessions) + 2 {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
		if m.switcher.focused && m.switcher.anchor == id {
			return m
		}
	}
	t.Fatalf("caret never reached %s", id)
	return m
}

// Eviction hides the idle rows; their sessions stay registered.
func TestFSIdleRowsEvictAfterDelay(t *testing.T) {
	m := idleChildrenFS(t, 2)
	if got := switcherText(m); !strings.Contains(got, "scout 1") {
		t.Fatalf("finished child missing from the switcher before the timer:\n%s", got)
	}
	m = fireEvict(t, m)

	if m.switcher.visible(m.sessions, m.active) {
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

// A resume restores no status for finished children, so their rows start hidden until they run again.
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
	if m.switcher.visible(m.sessions, m.active) {
		t.Fatalf("switcher renders after a resume:\n%s", switcherText(m))
	}
	if m.switcher.evictArmed {
		t.Fatal("armed the idle timer for rows that are already hidden")
	}

	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan repo"})
	m = next.(FSModel)
	if m.sessionByID["task-1"].hidden || !m.switcher.visible(m.sessions, m.active) {
		t.Fatal("rerunning a resumed child did not bring its row back")
	}
}

// The countdown arms once every agent is idle, and a child starting again voids its pending tick.
func TestFSIdleEvictArmsAndDisarms(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})

	m = sizedFS(t, m, 80, 24)
	if m.switcher.evictArmed {
		t.Fatal("armed with no children to evict")
	}

	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = next.(FSModel)
	if m.switcher.evictArmed {
		t.Fatal("armed while the child was still running")
	}

	next, cmd := m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "2 tool uses"})
	m = next.(FSModel)
	if !m.switcher.evictArmed || cmd == nil {
		t.Fatalf("armed=%v cmd=%v, want the countdown started once the panel went idle", m.switcher.evictArmed, cmd != nil)
	}
	gen := m.switcher.evictGen

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m = next.(FSModel)
	if m.switcher.evictArmed || m.switcher.evictGen == gen {
		t.Fatalf("armed=%v gen=%d, want the pending fire invalidated by the rerun", m.switcher.evictArmed, m.switcher.evictGen)
	}
	// The superseded fire must now be inert.
	next, _ = m.Update(idleEvictMsg{gen: gen})
	if next.(FSModel).sessionByID["task-1"].hidden {
		t.Fatal("the invalidated fire still evicted the row")
	}
}

// Eviction waits on the whole panel, so an idle row stays while a sibling works.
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

// A failed row is the only route to its notice and the viewed row holds the window, so neither is evicted.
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

// Browsing doesn't hold off eviction: enter keeps the caret in the list, so waiting on the list's focus would stall it.
func TestFSIdleEvictProceedsWhileBrowsing(t *testing.T) {
	m := idleChildrenFS(t, 2)
	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	press(tea.KeyPressMsg{Code: tea.KeyDown})
	if !m.switcher.focused {
		t.Fatal("↓ did not enter the agent list")
	}
	m = fireEvict(t, m)

	if !m.sessionByID["task-1"].hidden {
		t.Fatal("browsing the list suspended eviction")
	}
	// Evicting empties the switcher under the caret, which must leave the list so the composer shows its cursor.
	if m.switcher.focused {
		t.Fatal("the agent list stayed focused after its last row was evicted")
	}
	if !m.composer.textarea.Focused() {
		t.Fatal("composer left blurred with no switcher on screen")
	}
	press(tea.KeyPressMsg{Code: 'h', Text: "h"})
	if m.composer.textarea.Value() != "h" {
		t.Fatalf("keystroke dropped after eviction; composer holds %q", m.composer.textarea.Value())
	}
}

// A child's row is the only way back to its unsent draft, so it stays.
func TestFSEvictKeepsChildWithUnsentDraft(t *testing.T) {
	m := idleChildrenFS(t, 2)
	m.sessionByID["task-1"].draft.text = "also check go.mod before you finish"
	m = fireEvict(t, m)

	if m.sessionByID["task-1"].hidden {
		t.Fatal("evicted a child holding an unsent draft")
	}
	if !m.sessionByID["task-2"].hidden {
		t.Fatal("the draft exemption leaked to a child with no draft")
	}
}

// Dismissing a row can dissolve the fold, and the caret must not land on an agent that was folded out of sight.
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

	if foldable(m.sessions, m.active) {
		t.Fatal("the fold survived; this no longer covers rows re-inserting above the caret")
	}
	row := m.switcher.rows(m.sessions, m.active)[m.switcher.cursor]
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

// A dismissed agent's id coming back must not pull the caret onto the rerun.
func TestFSAnchorDoesNotSurviveItsAgent(t *testing.T) {
	m := idleChildrenFS(t, 3)
	stub := m.sessions[0].agent.(*stubAgent)
	m = caretToAnchor(t, m, "task-2")

	press := func(k tea.KeyPressMsg) { next, _ := m.Update(k); m = next.(FSModel) }
	press(tea.KeyPressMsg{Code: 'x', Text: "x"}) // dismisses task-2
	if m.switcher.anchor == "task-2" {
		t.Fatal("anchor still names the dismissed agent")
	}
	held := m.switcher.anchor

	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-2", Description: "scout 2", Background: true})
	m = next.(FSModel)
	if m.switcher.anchor != held {
		t.Fatalf("anchor moved to %q when task-2 came back; the caret teleported", m.switcher.anchor)
	}
	if len(stub.stopped) != 0 {
		t.Fatalf("unexpected stops: %v", stub.stopped)
	}
}

// A clear from any window takes the caret out of the agent list, and no fold carries into the next conversation.
func TestFSClearLeavesTheAgentList(t *testing.T) {
	for _, tc := range []struct {
		name   string
		window func(t *testing.T) FSModel
	}{
		{"on an expanded fold", func(t *testing.T) FSModel {
			return fsKey(t, caretToAnchor(t, idleChildrenFS(t, 5), summaryAnchor), enterKey)
		}},
		{"on the shells count", func(t *testing.T) FSModel {
			m, _ := pillFS(t, false)
			return fsKey(t, m, downKey)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.window(t)
			if !m.switcher.focused {
				t.Fatal("the caret never reached the agent list")
			}
			next, _ := m.Update(SessionClearedMsg{Text: "Conversation cleared. Starting fresh."})
			m = next.(FSModel)
			if m.switcher.focused || m.switcher.expanded || !m.composer.textarea.Focused() {
				t.Fatalf("in list=%v expanded=%v composer focused=%v, want the caret back in the input", m.switcher.focused, m.switcher.expanded, m.composer.textarea.Focused())
			}
		})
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
	advance := holdGrace(t)
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "bg", Background: true})
	m = next.(FSModel)
	m = submitFS(t, m, "/settings")

	ch := make(chan ConfirmResult, 1)
	next, _ = m.Update(ConfirmRequestMsg{Command: "rm -rf build", Agent: "bg", Session: "task-1", Result: ch})
	m = next.(FSModel)
	if _, ok := m.host.owner().(*settingsSurface); !ok {
		t.Fatalf("confirm takeover destroyed the open modal: owner = %T", m.host.owner())
	}
	select {
	case r := <-ch:
		t.Fatalf("confirm not queued behind the modal: answered %+v", r)
	default:
	}
	if !strings.Contains(footerText(m), "1 request waiting while this panel is open") {
		t.Errorf("nothing says a request waits behind the open panel; footer:\n%s", footerText(m))
	}

	advance(time.Second)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	next, _ = m.Update(m.spinner.Tick())
	m = next.(FSModel)
	if promptField(m, "Command") != "rm -rf build" {
		t.Fatalf("queued confirm not replayed after the modal closed; footer:\n%s", footerText(m))
	}
	if n := waitingRequests(m); n != 0 {
		t.Errorf("queue not drained: %d left", n)
	}
	if strings.Contains(footerText(m), "waiting while this panel is open") {
		t.Errorf("the badge outlived the panel; footer:\n%s", footerText(m))
	}
	// Shown only now, so its grace holds a keystroke already in flight.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	select {
	case r := <-ch:
		t.Fatalf("a keystroke answered the dialog the moment the modal closed: %+v", r)
	default:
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
			live.cur().items = append(live.cur().items, &userItem{text: "check it"})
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
		})
	}
}

func TestFSUnviewedSessionToolLandsInItsOwnTranscript(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}, cancelTurn: func() {}}
	child.items = append(child.items, &userItem{text: "vet it"})
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	next, _ := m.Update(agentStartedMsg{events: make(chan any), session: "task-1"})
	m = next.(FSModel)
	next, _ = m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"go vet"}`, Session: "task-1"})
	m = next.(FSModel)

	if got, want := itemTypes(child.items), []string{"user", "group"}; !equalStrings(got, want) {
		t.Errorf("unviewed child items = %v, want %v", got, want)
	}
	if got := itemTypes(m.sessions[0].items); slices.Contains(got, "group") {
		t.Errorf("the child's tool call landed in the viewed window: %v", got)
	}
}

// The band marks a turn's prompt whoever wrote it: a leader's relayed prompt in
// a child window is shaded like the user's own.
func TestFSUserMessageBackgroundBand(t *testing.T) {
	banded := func(t *testing.T, lines []string, text string) {
		t.Helper()
		if len(lines) != 1 {
			t.Fatalf("lines = %d, want just the band", len(lines))
		}
		if !strings.Contains(lines[0], "\x1b[48;") {
			t.Fatalf("band line has no background: %q", lines[0])
		}
		if w := ansi.StringWidth(lines[0]); w != 40 {
			t.Fatalf("band line width = %d, want edge-to-edge 40", w)
		}
		if got := strings.TrimSpace(ansi.Strip(lines[0])); got != text {
			t.Fatalf("band changed the text: %q", got)
		}
	}
	banded(t, (&userItem{text: "hello there"}).render(40), "> hello there")
	banded(t, (&userItem{text: "do the task", fromMain: true}).render(40), "> do the task")
}

// With mouse clicks off, the wheel scrolls and drag-selection copies, and
// activations that leave the app or answer a prompt stay inert. Expanding a
// tool block is the exception — it only changes how much transcript is on
// screen, so it works like scroll does. Toggling the setting turns the rest of
// the activations back on live.
func TestFSMouseClicksOffSelectionStillWorks(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 10)
	tool := &toolItem{name: "Bash", args: `{"command":"ls"}`, result: strings.Repeat("line\n", 30), done: true, collapsed: true}
	m.cur().items = append(m.cur().items, &noticeItem{text: "some transcript text to select", style: dimStyle}, tool)
	m.rebuild()
	m.transcript.vp.GotoBottom()
	m.transcript.follow = true

	next, _ := m.Update(tea.MouseWheelMsg{Y: 2, Button: tea.MouseWheelUp})
	m = next.(FSModel)
	if m.transcript.follow {
		t.Fatal("wheel scroll must still work with clicks off")
	}

	next, _ = m.Update(tea.MouseClickMsg{X: 1, Y: 0, Button: tea.MouseLeft})
	m = next.(FSModel)
	if !m.transcript.sel.dragging {
		t.Fatal("drag-select must still anchor with clicks off")
	}
	next, _ = m.Update(tea.MouseMotionMsg{X: 12, Y: 0, Button: tea.MouseLeft})
	m = next.(FSModel)
	next, _ = m.Update(tea.MouseReleaseMsg{X: 12, Y: 0, Button: tea.MouseLeft})
	m = next.(FSModel)
	if !m.transcript.sel.shown || strings.TrimSpace(m.transcript.sel.text) == "" {
		t.Fatalf("drag-select copied nothing with clicks off: shown=%v text=%q", m.transcript.sel.shown, m.transcript.sel.text)
	}

	collapsedBefore := tool.collapsed
	rowY := -1
	for y := 0; y < m.transcript.vp.Height(); y++ {
		if _, _, ok := m.transcript.collapsibleAt(m.transcript.vp.YOffset()+y, m.cur().items, m.contentWidth()); ok {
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
	m = submitFS(t, m, "/settings")
	cursorOn(t, requireSettingsList(t, m), rowToggleMouseClicks)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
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
	if _, ok := surface(requireSurface[*confirmPrompt](t, m)).(clickable); ok {
		t.Fatal("confirm dialog takes the mouse; approvals must be keystrokes")
	}
	for y := 0; y < m.height; y++ {
		next, _ = m.Update(tea.MouseClickMsg{X: 4, Y: y, Button: tea.MouseLeft})
		m = next.(FSModel)
	}
	if confirmShown(m) == nil {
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
	m = beginTurn(t, m, "launch both")

	resp := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "WriteFile /tmp/x.txt", Reason: serverapi.OutsideFileConfirmReason, Agent: "child", Session: "task-1", Result: resp})
	m = next.(FSModel)
	requireConfirm(t, m, "/tmp/x.txt")

	next, _ = m.Update(agentTurnDoneMsg{Content: "launched both", Session: rootSessionID})
	m = next.(FSModel)
	if promptField(m, "Path") != "/tmp/x.txt" {
		t.Fatalf("root turn-done tore down the child's dialog; footer:\n%s", footerText(m))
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
	requireIdle(t, m)
}

// The same survival guarantee when the root turn ERRORS while a child's
// dialog is up.
func TestFSTurnErrorKeepsOutOfBandConfirmOpen(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	m = beginTurn(t, m, "launch both")

	resp := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "WriteFile /tmp/x.txt", Reason: serverapi.OutsideFileConfirmReason, Agent: "child", Session: "task-1", Result: resp})
	m = next.(FSModel)

	next, _ = m.Update(agentErrorMsg{Err: errors.New("stream cut"), Session: rootSessionID})
	m = next.(FSModel)
	if promptField(m, "Path") != "/tmp/x.txt" {
		t.Fatalf("root turn error tore down the child's dialog; footer:\n%s", footerText(m))
	}
	select {
	case r := <-resp:
		t.Fatalf("dialog answered without the user: %+v", r)
	default:
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	select {
	case r := <-resp:
		if !r.Allowed {
			t.Fatalf("enter on the default option = %+v, want approve", r)
		}
	default:
		t.Fatal("answering the surviving dialog delivered nothing")
	}
	if got := m.composer.textarea.Value(); got != "launch both" {
		t.Fatalf("composer = %q, want the root's unanswered message back to resend", got)
	}
	m.composer.textarea.SetValue("")
	requireIdle(t, m)
}

// A question surfacing while a permission dialog is up must be deferred, not
// steal the footer: stealing it orphans the confirm's channel (wedging every
// later prompt) and, for an in-band confirm, would race a second reader. The
// question shows once the dialog is answered.
func TestAskDefersBehindLiveConfirm(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m = beginTurn(t, m, "deploy it") // a live root turn, so the question isn't dismissed

	resp := make(chan ConfirmResult, 1)
	u, _ := m.Update(ConfirmRequestMsg{Command: "make deploy", Reason: "shell", Session: rootSessionID, Result: resp})
	m = u.(FSModel)

	askResp := make(chan AskAnswer, 1)
	u, _ = m.Update(AskUserRequestMsg{Questions: oneQuestion("which?"), Response: askResp})
	m = u.(FSModel)

	requireConfirm(t, m, "make deploy")
	select {
	case <-resp:
		t.Fatal("the confirm channel was answered (orphaned) instead of left up")
	default:
	}

	// Answering the confirm surfaces the deferred question.
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(footerText(m), "which?") {
		t.Fatalf("the deferred question was not shown after the confirm resolved; footer:\n%s", footerText(m))
	}
	m = answerFS(t, m, "the first one")
	u, _ = m.Update(m.spinner.Tick())
	m = u.(FSModel)
	if strings.Contains(footerText(m), "which?") {
		t.Error("the answered question was shown again")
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
			m.cur().beginTurn(func() {})
			tc.setup(&m)

			resp := make(chan ConfirmResult, 1)
			u, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf x", Agent: "A", Session: "task-1", Result: resp, Done: dead})
			m = u.(FSModel)

			if m.host.prompting() {
				t.Error("a dead child's confirm was shown as a phantom dialog")
			}
			// Its requester watches Done too, so it has already moved on: nothing answers it here.
			if len(resp) != 0 {
				t.Errorf("a dead child's confirm was answered: %+v", <-resp)
			}
		})
	}
}

// A LIVE child's confirm (Done not closed) must be shown, even if the UI has
// transiently cleared its taskRunning — liveness is the context, not the state.
func TestShowConfirmShowsLiveChildRequest(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m = beginTurn(t, m, "fan out")
	child := &agentSession{id: "task-1", name: "A", agent: &stubAgent{mode: "accept-edits"}, taskRunning: false} // marker cleared, but the turn ctx is live
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child

	resp := make(chan ConfirmResult, 1)
	u, _ := m.Update(ConfirmRequestMsg{Command: "rm -rf x", Agent: "A", Session: "task-1", Result: resp, Done: make(chan struct{})})
	m = u.(FSModel)

	requireConfirm(t, m, "rm -rf x")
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
	m = beginTurn(t, m, "fix the build")
	m = submitFS(t, m, "and also fix the imports")
	resp := make(chan ConfirmResult, 1)
	u, _ := m.Update(ConfirmRequestMsg{Command: "go vet ./...", Reason: "shell", Agent: "audit", Session: "task-1", Result: resp})
	m = u.(FSModel)
	u, _ = m.Update(agentTurnDoneMsg{Content: "fixed", Session: rootSessionID})
	m = u.(FSModel)
	if len(m.cur().queued) != 1 {
		t.Fatalf("queued = %v, want the message held behind the dialog", m.cur().queued)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if len(m.cur().queued) != 0 {
		t.Errorf("a viewed session's queue was not drained once the footer freed: %v", m.cur().queued)
	}
	requireWorking(t, m)
}

// A prompt that took the caret from the agent list, once answered, leaves the composer taking keys for the rest of the turn.
func TestFSPromptAnsweredFromTheAgentListRefocusesTheComposer(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.cur().openTurn(make(chan any))
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if !m.switcher.focused || m.composer.textarea.Focused() {
		t.Fatalf("in list: in=%v focused=%v, want the caret in the list", m.switcher.focused, m.composer.textarea.Focused())
	}

	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "ls", Session: "task-1", Agent: "child"})
	if m.composer.textarea.Focused() {
		t.Fatal("the composer is focused under the prompt")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.switcher.focused || !m.composer.textarea.Focused() {
		t.Fatalf("answered: in list=%v focused=%v, want the caret back in the composer", m.switcher.focused, m.composer.textarea.Focused())
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'h', Text: "h"})

	if !m.composer.textarea.Focused() || m.composer.textarea.Value() != "h" {
		t.Fatalf("after answering: focused=%v value=%q, want the composer taking keys", m.composer.textarea.Focused(), m.composer.textarea.Value())
	}
	requirePhase(t, m, phaseTurn)
}

// A late agentStartedMsg (the async gap after startTurn) must not reset the
// state over a permission dialog that took the footer in that gap.
func TestAgentStartedKeepsLiveConfirm(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.sessions[0].cancelTurn = func() {} // else agentStartedMsg is ignored as interrupted
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "rm -rf build"})

	u, _ := m.Update(agentStartedMsg{session: rootSessionID, events: make(chan any)})
	m = u.(FSModel)

	if confirmShown(m) == nil {
		t.Fatalf("owner = %T, want the confirm dialog still up", m.host.owner())
	}
}

// Interrupting the root turn takes the question queued behind its prompt with it, unanswered.
func TestInterruptTakesAQueuedQuestionWithIt(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m = readPrompt(t, beginTurn(t, m, "refactor the parser"))
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "make deploy", Session: rootSessionID})
	resp := make(chan AskAnswer, 1)
	next, _ := m.Update(AskUserRequestMsg{Questions: oneQuestion("which?"), Response: resp})

	m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})

	if m.host.prompting() {
		t.Errorf("the interrupt left a prompt; footer:\n%s", footerText(m))
	}
	requireUnanswered(t, resp)
	if got := m.composer.textarea.Value(); got != "" {
		t.Errorf("composer = %q, want it left empty", got)
	}
}

// A clear takes the abandoned conversation's question with it, so it can't carry into the fresh one.
func TestClearTakesTheQuestionWithIt(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	resp := make(chan AskAnswer, 1)
	m = askOnScreen(t, m, AskUserRequestMsg{Questions: oneQuestion("stale?"), Response: resp})

	next, _ := m.Update(SessionClearedMsg{Text: "Conversation cleared. Starting fresh."})
	m = next.(FSModel)

	if m.host.prompting() {
		t.Errorf("the clear left the question; footer:\n%s", footerText(m))
	}
	requireUnanswered(t, resp)
}

// A question from main's turn shows at once in a child window running a `!`, which runs on under it.
func TestAskShowsWhileTheViewedShellRuns(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m = beginTurn(t, m, "pick an auth method") // live root turn
	child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)
	m = submitFS(t, m, "!make test")

	askResp := make(chan AskAnswer, 1)
	u, _ := m.Update(AskUserRequestMsg{Questions: oneQuestion("which?"), Response: askResp})
	m = u.(FSModel)

	if !strings.Contains(footerText(m), "which?") {
		t.Fatalf("the question waited for the `!`; footer:\n%s", footerText(m))
	}
	if m.cur().phase() != phaseShell {
		t.Errorf("phase = %d under the question, want the `!` still running", m.cur().phase())
	}
}

// A re-auth result completing while a subagent's permission dialog is up must
// not reset the view and orphan the dialog.
func TestAuthResultKeepsLiveConfirm(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "rm -rf build"})

	u, _ := m.Update(authResultMsg{result: "Re-authenticated as x. You can continue chatting."})
	m = u.(FSModel)

	if confirmShown(m) == nil {
		t.Fatalf("owner = %T, want the confirm dialog still up", m.host.owner())
	}
}

// A keystroke already in flight when the dialog swaps in must not answer it;
// after the grace window the same key works.
func TestFSConfirmIgnoresInFlightEnter(t *testing.T) {
	advance := holdGrace(t)
	stub := &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	resp := make(chan ConfirmResult, 1)
	next, _ := m.Update(ConfirmRequestMsg{Command: "WriteFile /tmp/x.txt", Agent: "child", Session: "task-1", Result: resp})
	m = next.(FSModel)
	// Rely on showConfirm's own stamp (the held clock hasn't moved since),
	// so dropping that stamp in production makes this test fail.

	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	select {
	case r := <-resp:
		t.Fatalf("in-flight enter answered the dialog: %+v", r)
	default:
	}
	requireConfirm(t, m, "WriteFile /tmp/x.txt")

	advance(time.Second)
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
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
	m.cur().items = append(m.cur().items, &userItem{text: "please copy this prompt text"})
	for i := range 30 {
		m.cur().items = append(m.cur().items, &noticeItem{text: fmt.Sprintf("transcript line %d with words", i), style: dimStyle})
	}
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "busy child", Background: true})
	m = next.(FSModel)
	m.rebuild()

	// Scroll so the banded prompt line is on screen, as when copying one's own message.
	promptRow := -1
	for i, ln := range m.transcript.plainFull {
		if strings.Contains(ln, "please copy this prompt text") {
			promptRow = i
			break
		}
	}
	if promptRow < 0 {
		t.Fatal("prompt row not found")
	}
	m.transcript.vp.SetYOffset(max(promptRow-1, 0))
	m.transcript.follow = false
	y := promptRow - m.transcript.vp.YOffset()

	tick := func() {
		next, _ := m.Update(m.spinner.Tick())
		m = next.(FSModel)
	}
	tick()
	next, _ = m.Update(tea.MouseClickMsg{X: 1, Y: y, Button: tea.MouseLeft})
	m = next.(FSModel)
	if !m.transcript.sel.dragging {
		t.Fatal("click did not anchor a selection while an agent runs")
	}
	tick()
	next, _ = m.Update(tea.MouseMotionMsg{X: 25, Y: y, Button: tea.MouseLeft})
	m = next.(FSModel)
	if !m.transcript.sel.dragging || !m.transcript.sel.shown {
		t.Fatalf("tick between drag events killed the selection: dragging=%v shown=%v", m.transcript.sel.dragging, m.transcript.sel.shown)
	}
	tick()
	next, _ = m.Update(tea.MouseReleaseMsg{X: 25, Y: y, Button: tea.MouseLeft})
	m = next.(FSModel)
	if !m.transcript.sel.shown || !strings.Contains(m.transcript.sel.text, "copy this prompt") {
		t.Fatalf("release copied %q, want the banded prompt text", m.transcript.sel.text)
	}
	tick()
	if !m.transcript.sel.shown {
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
	}, 80, "", nil)

	var subs []*subagentItem
	for _, it := range built {
		if b, ok := it.(*subagentItem); ok {
			subs = append(subs, b)
		}
	}
	if read := callNamed(built, "ReadFile"); read == nil || read.result != "FILE CONTENTS" {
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
	}, 80, "", nil)

	var ask *askAnswerItem
	for _, it := range built {
		if a, ok := it.(*askAnswerItem); ok {
			ask = a
		}
	}
	if ask == nil || ask.lines[0].answer != "the recursive one" {
		t.Fatalf("ask block = %+v, want the user's answer", ask)
	}
	if read := callNamed(built, "ReadFile"); read == nil || read.result != "FILE CONTENTS" {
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
	}, 80, "", nil)

	if callNamed(built, "TodoWrite") != nil {
		t.Fatal("TodoWrite should leave no transcript block")
	}
	if read := callNamed(built, "ReadFile"); read == nil || read.result != "FILE CONTENTS" {
		t.Fatalf("ReadFile block = %+v, want its own result", read)
	}
}

func TestBuildTranscriptItemsRendersTaskAsSubagentBlock(t *testing.T) {
	built := buildTranscriptItems([]HistoryItem{
		{Kind: "user", Text: "memorize the codeword"},
		{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"background":false,"description":"Memorize user codeword","prompt":"Memorize this exact codeword forever: PELICAN-42"}`},
		{Kind: "tool_result", Text: "Stored codeword: PELICAN-42.\n\n(subagent_id: task-1)"},
		{Kind: "assistant", Text: "stored"},
	}, 80, "", nil)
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
	if row := ansi.Strip(agentRowOf(t, m, "find session writes")); !strings.Contains(row, "○ scout  find session writes") {
		t.Fatalf("switcher row does not name the custom agent: %q", row)
	}

	built := buildTranscriptItems([]HistoryItem{
		{Kind: "tool_call", ToolName: "Task", ToolArgs: `{"description":"find session writes","subagent_type":"scout","prompt":"long prompt"}`},
		{Kind: "tool_result", Text: "found it"},
	}, 80, "", nil)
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
	}, 80, "", nil)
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
	m.cur().items = append(m.cur().items, &shellEchoItem{command: "git status", local: true})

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

	m.composer.textarea.SetValue("/version")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(childAgent.recordedCommands) != 0 {
		t.Fatalf("slash output was recorded into a mid-task child: %v", childAgent.recordedCommands)
	}
	if q := m.cur().queued; len(q) != 1 || q[0] != "/version" {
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
	m.composer.textarea.SetValue("also check the tests")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m.switchSession(0)

	next, cmd := m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)
	child := m.sessionByID["task-1"]
	if len(child.queued) != 0 {
		t.Fatalf("queued input stranded on the background child: %v", child.queued)
	}
	m = deliverStart(t, m, cmd)
	if got := childAgent.turnPrompts; child.cancelTurn == nil || !slices.Equal(got, []string{"also check the tests"}) {
		t.Fatalf("no turn started for the queued input: prompts=%v", got)
	}
	m.switchSession(1)
	requireWorking(t, m)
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
	m.composer.textarea.SetValue(`/review "path with spaces"`)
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

	m.composer.textarea.SetValue("/clear")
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
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)
	m = beginTurn(t, m, "deploy the service")
	m.switchSession(1)
	// The request parks behind an open surface, and another client's turn on the child starts under it.
	m = submitFS(t, m, "/settings")
	childStopped := false
	next, _ = m.Update(TurnStartedMsg{Session: "task-1", Events: make(chan any), Cancel: func() { childStopped = true }})
	m = next.(FSModel)

	resp := make(chan ConfirmResult, 1)
	next, _ = m.Update(ConfirmRequestMsg{Command: "make deploy", Session: rootSessionID, Result: resp})
	m = next.(FSModel)
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !childStopped {
		t.Fatal("Cancel task did not interrupt the viewed child's turn")
	}

	select {
	case r := <-resp:
		t.Fatalf("interrupting the child answered the root's request: %+v", r)
	default:
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	next, _ = m.Update(m.spinner.Tick())
	m = next.(FSModel)
	if promptField(m, "Command") != "make deploy" || promptField(m, "Agent") != "main" {
		t.Fatalf("the root's parked request was not shown; footer:\n%s", footerText(m))
	}
}

func TestFSPickerClosingReturnsToTheSettingsList(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.catalog.models = []parallelworks.ModelEntry{{ID: "me:cheap/model"}}
	// The fifth "subagent" row is the subagent model.
	m = fsType(t, submitFS(t, m, "/settings"), "subagent")
	for range 5 {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*modelPickerSurface](t, m)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	s := requireSettingsList(t, m)
	// Settings comes back as it was left, its row showing the pick.
	if s.query() != "subagent" || s.cursor != 4 {
		t.Errorf("settings came back with query %q and cursor %d, want where it was left", s.query(), s.cursor)
	}
	if out := ansi.Strip(m.View().Content); !strings.Contains(out, "me:cheap/model") {
		t.Errorf("the subagent model row should show the pick:\n%s", out)
	}
}

func TestFSAllocationEscFromSettingsKeepsTheComposerBlurred(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", model: "org:test/model"}}), 80, 24)
	m = fsType(t, submitFS(t, m, "/settings"), "allocation")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*allocationPickerSurface](t, m)
	u, _ := m.Update(prodAllocation)
	m = fsKey(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyEscape})
	requireSurface[*settingsSurface](t, m)
	if m.composer.textarea.Focused() {
		t.Error("esc from the allocation picker handed input to the composer under settings")
	}
}

// A surface opening over the agent list takes its keys, or x would stop the highlighted agent.
func TestFSAgentListYieldsKeysToModal(t *testing.T) {
	childAgent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", subagentsByID: map[string]AgentRunner{"task-1": childAgent}}})
	m = sizedFS(t, m, 80, 24)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = next.(FSModel)
	m.switcher.focused = true
	m.switcher.cursor = 1
	m.openSettings(settingsList)

	m = fsKey(t, m, tea.KeyPressMsg{Code: 'x', Text: "x"})
	if len(m.sessions) != 2 {
		t.Fatal("x killed a subagent while the settings menu was open")
	}
	if m.switcher.focused {
		t.Error("the agent list kept the caret behind the modal")
	}
	if q := requireSettingsList(t, m).query(); q != "x" {
		t.Errorf("settings filter = %q, want the key to reach the menu", q)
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
	m.composer.textarea.SetValue("half a prompt")

	esc := tea.KeyPressMsg{Code: tea.KeyEsc}
	m = fsKey(t, m, esc)
	if len(stub.stopped) != 0 || !m.clearArmed {
		t.Fatalf("first esc stopped the child instead of arming the clear: stopped=%v", stub.stopped)
	}
	m = fsKey(t, m, esc)
	if len(stub.stopped) != 0 || m.composer.textarea.Value() != "" {
		t.Fatalf("second esc did not clear the draft: stopped=%v value=%q", stub.stopped, m.composer.textarea.Value())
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
	if len(m.transcript.lineOwner) != len(m.transcript.plainLines) {
		t.Errorf("owners (%d) and rendered lines (%d) diverged", len(m.transcript.lineOwner), len(m.transcript.plainLines))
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

// The composer is one synced text state across windows: a peer's keystrokes
// become the box's real value without echoing back, local typing mirrors out,
// and either window can edit or send.
func TestSharedComposerAcrossWindows(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	var mirrored []string
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, OnDraft: func(e InputEntry) { mirrored = append(mirrored, e.Text) }})
	m = sizedFS(t, m, 80, 24)
	mirrored = nil

	// A peer draft lands as the box's real value and does not echo back.
	u, _ := m.Update(PeerDraftMsg{Text: "finish this thought"})
	m = u.(FSModel)
	if got := m.composer.textarea.Value(); got != "finish this thought" {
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
	if got := m.composer.textarea.Value(); got != "abcd" {
		t.Fatalf("typing on a peer draft = %q, want %q", got, "abcd")
	}
	if len(mirrored) != 1 || mirrored[0] != "abcd" {
		t.Fatalf("continuation mirrored %v, want the combined text", mirrored)
	}

	// A peer clearing their box clears this one.
	u, _ = m.Update(PeerDraftMsg{Text: ""})
	m = u.(FSModel)
	if m.composer.textarea.Value() != "" {
		t.Fatalf("peer clear left %q in the box", m.composer.textarea.Value())
	}

	// A foreign submit of the shared draft empties the box.
	u, _ = m.Update(PeerDraftMsg{Text: "abcdex"})
	m = u.(FSModel)
	u, _ = m.Update(ForeignMessageMsg{Session: RootSessionID, Text: "abcdex"})
	m = u.(FSModel)
	if m.composer.textarea.Value() != "" {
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

// A scheduled task's prompt isn't the person's message: live and replayed, it is
// a ✻ line naming the task with the prompt behind it,
// a stop doesn't hand it back, and up-arrow doesn't offer it.
func TestScheduledPromptDrawsAsALineNotAMessage(t *testing.T) {
	for _, tc := range []struct {
		run  *serverapi.ScheduledRun
		line string
	}{
		{run: &serverapi.ScheduledRun{TaskId: "a82adb24"}, line: "Started by scheduled task a82adb24"},
		{run: &serverapi.ScheduledRun{}, line: "Started by a /loop wakeup"},
	} {
		t.Run(tc.line, func(t *testing.T) {
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
			u, _ := m.Update(ForeignMessageMsg{Session: RootSessionID, Text: "check the open PRs", Scheduled: tc.run})
			m = u.(FSModel)
			items := m.sessions[0].items
			live, ok := items[len(items)-1].(*noticeItem)
			if !ok {
				t.Fatalf("last item = %#v, want the schedule's line", items[len(items)-1])
			}
			if m.sessions[0].unread != nil {
				t.Error("a scheduled prompt was kept to hand back to this window's composer")
			}
			replayed := buildTranscriptItems([]HistoryItem{{Kind: "user", Text: "check the open PRs", Scheduled: tc.run}}, 80, "", nil)
			if len(replayed) != 1 {
				t.Fatalf("replayed %d items, want the one line", len(replayed))
			}
			for name, item := range map[string]transcriptItem{"live": live, "replayed": replayed[0]} {
				n, ok := item.(*noticeItem)
				if !ok {
					t.Fatalf("%s item = %#v, want a notice", name, item)
				}
				if n.mark != "✻" || n.text != tc.line || n.detail != "check the open PRs" {
					t.Errorf("%s = %q %q behind %q, want ✻ %q behind the prompt", name, n.mark, n.text, n.detail, tc.line)
				}
				if got := ansi.Strip(strings.Join(n.render(80), "\n")); !strings.Contains(got, "✻ "+tc.line) || strings.Contains(got, "check the open PRs") {
					t.Errorf("%s draws %q, want the line with the prompt folded", name, got)
				}
			}
			recalled := seedFromConversation(nil, []HistoryItem{{Kind: "user", Text: "mine"}, {Kind: "user", Text: "check the open PRs", Scheduled: tc.run}}, "s")
			if len(recalled) != 1 || recalled[0].Text != "mine" {
				t.Errorf("up-arrow offers %v, want only what the person typed", recalled)
			}
		})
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
	m.addNotice("You approved rm -rf build", plainStyle)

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

// A session's line stays once where it was filed through a later reseed.
func TestSessionNoticeStaysWhereTheSessionFiledIt(t *testing.T) {
	rootAgent := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootAgent}), 80, 24)
	model, _ := m.Update(SessionNoticeMsg{Text: "Model: o:p/next"})

	rootAgent.convHistory = []HistoryItem{
		{Kind: "notice", Text: "Model: o:p/next"},
		{Kind: "user", Text: "a later prompt"},
		{Kind: "assistant", Text: "the later answer"},
	}
	model, _ = model.(FSModel).Update(HistoryChangedMsg{Session: RootSessionID})
	got := model.(FSModel)
	text := itemTexts(got, got.sessions[0])
	if strings.Count(text, "Model: o:p/next") != 1 || strings.Index(text, "Model: o:p/next") > strings.Index(text, "a later prompt") {
		t.Errorf("the notice did not stay once, above what followed it:\n%s", text)
	}
}

// A reseed draws a turn's notices, a compaction and a daemon warning once in place; only the window's own line moves down.
func TestRecordedTurnNoticesStayInPlaceThroughAReseed(t *testing.T) {
	rootAgent := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootAgent}), 80, 24)
	m = beginTurn(t, m, "refactor the parser")
	model, _ := m.Update(agentNoticeMsg{Session: rootSessionID, Content: "\nThe request failed. Retrying in about 1s…\n", Recorded: true})
	model, _ = model.(FSModel).Update(agentNoticeMsg{Session: rootSessionID, Content: "\n✻ Conversation compacted\n", Recorded: true})
	model, _ = model.(FSModel).Update(SessionNoticeMsg{Text: "hooks: bad matcher", Warn: true})
	model, _ = model.(FSModel).Update(agentTurnDoneMsg{Session: rootSessionID, Content: "done", Iterations: 1})
	m = model.(FSModel)
	m.addNotice("Copied to clipboard", plainStyle)
	live := itemTexts(m, m.sessions[0])

	rootAgent.convHistory = []HistoryItem{
		{Kind: "user", Text: "refactor the parser"},
		{Kind: "notice", Text: "The request failed. Retrying in about 1s…"},
		{Kind: "compaction", Text: "summary"},
		{Kind: "warning", Text: "hooks: bad matcher"},
		{Kind: "assistant", Text: "done"},
		{Kind: "user", Text: "a later prompt"},
		{Kind: "assistant", Text: "a later answer"},
	}
	model, _ = m.Update(HistoryChangedMsg{Session: RootSessionID})
	got := model.(FSModel)
	text := itemTexts(got, got.sessions[0])
	for _, line := range []string{"Retrying in about 1s", "Conversation compacted", "hooks: bad matcher"} {
		if strings.Count(text, line) != 1 || strings.Index(text, line) > strings.Index(text, "a later prompt") {
			t.Errorf("%q is not drawn once, above what followed it:\n%s", line, text)
		}
		if strings.Count(live, line) != 1 {
			t.Errorf("%q is not drawn once live:\n%s", line, live)
		}
	}
	if strings.Index(text, "Copied to clipboard") < strings.Index(text, "a later answer") {
		t.Errorf("the window's own line should stay its own, after the history:\n%s", text)
	}
}

// A line announced while a reply streams lands above the reply, where the session files it.
func TestSessionNoticeMidReplyLandsAboveTheReply(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m = beginTurn(t, m, "refactor the parser")
	model, _ := m.Update(agentStreamChunkMsg{Session: rootSessionID, Content: "Reading the parser now."})
	model, _ = model.(FSModel).Update(SessionNoticeMsg{Text: "Model: o:p/next (applies to the next turn)"})
	got := model.(FSModel)
	text := itemTexts(got, got.sessions[0])
	prompt, notice, reply := strings.Index(text, "refactor the parser"), strings.Index(text, "Model: o:p/next"), strings.Index(text, "Reading the parser now.")
	if prompt < 0 || notice < prompt || reply < notice {
		t.Errorf("want the prompt, the notice, then the streaming reply:\n%s", text)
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
	if confirmShown(model.(FSModel)) == nil {
		t.Errorf("owner = %T, want the dialog to open for a request whose row is gone", model.(FSModel).host.owner())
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
	requirePhase(t, m, phaseTurn)
	ticked, _ := m.Update(fsBatchTickMsg{})
	m = ticked.(FSModel)
	transcript := strings.Join(m.transcript.plainFull, "\n")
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
	transcript = strings.Join(m.transcript.plainFull, "\n")
	if !strings.Contains(transcript, "Thought for") || !strings.Contains(transcript, "the answer") {
		t.Fatalf("folded thinking header or answer missing:\n%s", transcript)
	}
	if strings.Contains(transcript, "weighing the options") {
		t.Fatalf("folded thinking still shows its body:\n%s", transcript)
	}

	m.setVerbose(true)
	m.rebuild()
	if transcript := strings.Join(m.transcript.plainFull, "\n"); !strings.Contains(transcript, "weighing the options") {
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

	transcript := strings.Join(m.transcript.plainFull, "\n")
	if !strings.Contains(transcript, "Thought process") || !strings.Contains(transcript, "Because.") {
		t.Fatalf("resumed thinking header or answer missing:\n%s", transcript)
	}
	if strings.Contains(transcript, "because of the invariant") {
		t.Fatalf("resumed thinking should start folded:\n%s", transcript)
	}

	m.setVerbose(true)
	m.rebuild()
	if transcript := strings.Join(m.transcript.plainFull, "\n"); !strings.Contains(transcript, "because of the invariant") {
		t.Fatalf("ctrl+o did not expand the resumed thinking:\n%s", transcript)
	}
}

func TestFSSeedHistoryShowsRecordedThoughtDuration(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.seedHistory([]HistoryItem{
		{Kind: "user", Text: "why?"},
		{Kind: "thinking", Text: "because of the invariant", DurationMs: 12_400},
		{Kind: "assistant", Text: "Because."},
	})
	m.rebuild()

	if transcript := strings.Join(m.transcript.plainFull, "\n"); !strings.Contains(transcript, "Thought for 12s") {
		t.Fatalf("resumed thought lost its duration:\n%s", transcript)
	}
}

func TestFSThinkingWithNoTextLeavesNoLine(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	ch := make(chan any)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: ch})
	m = started.(FSModel)

	next, _ := m.Update(agentReasoningMsg{Content: "", Session: rootSessionID})
	m = next.(FSModel)
	th := m.cur().thinking
	next, _ = m.Update(agentStreamChunkMsg{Content: "the answer", Session: rootSessionID})
	m = next.(FSModel)
	if th == nil || th.streaming {
		t.Fatalf("hidden reasoning did not open and close a block: %+v", th)
	}
	m.setVerbose(true)
	m.rebuild()
	transcript := strings.Join(m.transcript.plainFull, "\n")
	if strings.Contains(transcript, "Thought") || !strings.Contains(transcript, "the answer") {
		t.Fatalf("a thought with no text should leave no line:\n%s", transcript)
	}
}

func TestReadNextAgentEventMapsReasoning(t *testing.T) {
	ch := make(chan any, 1)
	ch <- testStreamEvent{typ: "reasoning", content: "hmm"}
	msg, ok := nextStreamMsg(ch, rootSessionID).(agentReasoningMsg)
	if !ok || msg.Content != "hmm" || msg.Session != rootSessionID {
		t.Fatalf("reasoning event mapped to %#v", msg)
	}
}

// Returning nil for an event the TUI has no case for would stop the pump and
// leave the turn showing as running for good.
func TestReadNextAgentEventSkipsEventsItDoesNotRender(t *testing.T) {
	ch := make(chan any, 2)
	ch <- testStreamEvent{typ: "not_rendered", content: "also the tests"}
	ch <- testStreamEvent{typ: "chunk", content: "ok"}
	msg, ok := nextStreamMsg(ch, rootSessionID).(agentStreamChunkMsg)
	if !ok || msg.Content != "ok" {
		t.Fatalf("the event after the unrendered one mapped to %#v", msg)
	}
}

// nextStreamMsg reads one event off ch as the window does and returns the message it carries.
func nextStreamMsg(ch <-chan any, session string) tea.Msg {
	return streamed(readNextAgentEvent(ch, session)())
}

// streamed is the message a read off a turn's channel carries, or msg itself when it is no such read.
func streamed(msg tea.Msg) tea.Msg {
	if ev, ok := msg.(streamEventMsg); ok {
		return ev.msg
	}
	return msg
}

type testStreamEvent struct {
	images      []serverapi.ImageContent
	typ         string
	content     string
	interrupted bool
	recorded    bool
}

var _ AgentEvent = testStreamEvent{}

func (e testStreamEvent) GetImages() []serverapi.ImageContent  { return e.images }
func (e testStreamEvent) GetType() string                      { return e.typ }
func (e testStreamEvent) GetContent() string                   { return e.content }
func (e testStreamEvent) GetName() string                      { return "" }
func (e testStreamEvent) GetArgs() string                      { return "" }
func (e testStreamEvent) GetResult() string                    { return "" }
func (e testStreamEvent) GetIsError() bool                     { return false }
func (e testStreamEvent) GetIters() int                        { return 0 }
func (e testStreamEvent) GetID() string                        { return "" }
func (e testStreamEvent) GetBackground() bool                  { return false }
func (e testStreamEvent) GetColor() string                     { return "" }
func (e testStreamEvent) GetAgentType() string                 { return "" }
func (e testStreamEvent) GetNoteID() string                    { return "" }
func (e testStreamEvent) GetNotice() string                    { return "" }
func (e testStreamEvent) GetStartLine() int                    { return 0 }
func (e testStreamEvent) GetCallID() string                    { return "" }
func (e testStreamEvent) GetInterrupted() bool                 { return e.interrupted }
func (e testStreamEvent) GetDecision() *serverapi.ToolDecision { return nil }
func (e testStreamEvent) GetTurnEnd() *serverapi.TurnEnd       { return nil }
func (e testStreamEvent) GetRecorded() bool                    { return e.recorded }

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
	before := len(m.transcript.plainFull)
	m.rebuild()
	if len(m.transcript.plainFull) != before {
		t.Fatalf("an empty block changed the transcript height from %d to %d", before, len(m.transcript.plainFull))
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
	transcript := strings.Join(m.transcript.plainFull, "\n")
	if !strings.Contains(transcript, "Formulating a plan") || strings.Contains(transcript, "**") {
		t.Fatalf("streaming reasoning should render its markdown:\n%s", transcript)
	}

	next, _ = m.Update(agentStreamChunkMsg{Content: "the answer"})
	m = next.(FSModel)
	m.setVerbose(true)
	m.rebuild()
	transcript = strings.Join(m.transcript.plainFull, "\n")
	if !strings.Contains(transcript, "Formulating a plan") || strings.Contains(transcript, "**") {
		t.Fatalf("folded reasoning should keep its rendered markdown:\n%s", transcript)
	}

	m = NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.seedHistory([]HistoryItem{{Kind: "thinking", Text: "**Mapping** the units"}})
	m.setVerbose(true)
	m.rebuild()
	if transcript := strings.Join(m.transcript.plainFull, "\n"); !strings.Contains(transcript, "Mapping the units") || strings.Contains(transcript, "**") {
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
	m.composer.textarea.SetValue(draft)
	press(up)
	li := m.composer.textarea.LineInfo()
	if m.composer.textarea.Line() != 0 || li.Height < 2 || li.RowOffset != li.Height-1 {
		t.Fatalf("↑ from the second line should land on the last row of the wrapped first line, got line=%d row=%d/%d", m.composer.textarea.Line(), li.RowOffset, li.Height)
	}
	for range li.Height - 1 {
		press(up)
		if m.composer.textarea.Value() != draft {
			t.Fatalf("↑ inside the wrapped first line recalled history: %q", m.composer.textarea.Value())
		}
	}
	if !m.composer.cursorOnFirstRow() {
		t.Fatalf("↑×%d did not reach the first row, got line=%d row=%d", li.Height-1, m.composer.textarea.Line(), m.composer.textarea.LineInfo().RowOffset)
	}
	press(up)
	if m.composer.textarea.Value() != "older" || m.composer.textarea.Column() != len("older") {
		t.Fatalf("↑ from the first row should recall history with the cursor at the end, got %q col=%d", m.composer.textarea.Value(), m.composer.textarea.Column())
	}

	press(down)
	if m.composer.textarea.Value() != draft || m.composer.textarea.Line() != 0 || m.composer.textarea.Column() != 0 {
		t.Fatalf("↓ should restore the draft with the cursor at the start, got %q line=%d col=%d", m.composer.textarea.Value(), m.composer.textarea.Line(), m.composer.textarea.Column())
	}
	for i := 0; !m.composer.cursorOnLastRow(); i++ {
		if i > 10 {
			t.Fatalf("↓ never reached the last row, stuck at line=%d row=%d", m.composer.textarea.Line(), m.composer.textarea.LineInfo().RowOffset)
		}
		press(down)
		if m.switcher.focused || m.composer.textarea.Value() != draft {
			t.Fatalf("↓ inside the draft left the input: inList=%v value=%q", m.switcher.focused, m.composer.textarea.Value())
		}
	}
	press(down)
	if !m.switcher.focused || m.composer.textarea.Value() != draft {
		t.Fatalf("↓ from the last row should enter the agent list with the draft kept, got inList=%v value=%q", m.switcher.focused, m.composer.textarea.Value())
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

	if m.composer.textarea.Value() != tall {
		t.Fatalf("↑ did not recall the tall entry, got %q", m.composer.textarea.Value())
	}
	top, h := m.composer.textarea.ScrollYOffset(), m.composer.textarea.Height()
	if row := m.composer.textarea.Line(); row < top || row > top+h-1 {
		t.Fatalf("cursor row %d is outside the visible rows [%d,%d]", row, top, top+h-1)
	}
}

func TestFSInputClickMovesCaret(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.composer.textarea.SetValue("fix the bug")
	m.relayout()
	y := m.inputBoxTop + 1

	click, _ := m.Update(tea.MouseClickMsg{X: inputPromptWidth + 4, Y: y, Button: tea.MouseLeft})
	m = click.(FSModel)
	rel, _ := m.Update(tea.MouseReleaseMsg{X: inputPromptWidth + 4, Y: y, Button: tea.MouseLeft})
	m = rel.(FSModel)

	if got := m.composer.textarea.Column(); got != 4 {
		t.Errorf("caret column = %d, want 4", got)
	}
	m.composer.textarea.InsertString("X")
	if got := m.composer.textarea.Value(); got != "fix Xthe bug" {
		t.Errorf("value after typing = %q, want %q", got, "fix Xthe bug")
	}
}

func TestFSInputClickMovesCaretOnWrappedRow(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.composer.textarea.SetValue("first line\nsecond line")
	m.relayout()
	if m.inputBoxLines != 2 {
		t.Fatalf("inputBoxLines = %d, want 2", m.inputBoxLines)
	}
	y := m.inputBoxTop + 2 // second textarea row

	click, _ := m.Update(tea.MouseClickMsg{X: inputPromptWidth + 6, Y: y, Button: tea.MouseLeft})
	m = click.(FSModel)
	rel, _ := m.Update(tea.MouseReleaseMsg{X: inputPromptWidth + 6, Y: y, Button: tea.MouseLeft})
	m = rel.(FSModel)

	if got := m.composer.textarea.Line(); got != 1 {
		t.Errorf("caret line = %d, want 1", got)
	}
	if got := m.composer.textarea.Column(); got != 6 {
		t.Errorf("caret column = %d, want 6", got)
	}
}

func historyTexts(hist []InputEntry) []string {
	out := make([]string, len(hist))
	for i, e := range hist {
		out[i] = e.Text
	}
	return out
}

func TestFSTranscriptNamesNoSpeaker(t *testing.T) {
	agent := &stubAgent{modelName: "Opus 5.5", username: "bob"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 100, 24)
	m.cur().items = append(m.cur().items, &userItem{text: "why?"})
	m = runTools(t, m)
	m.appendReasoningTo(m.cur(), "Weighing it.")
	m.finalizeThinkingFor(m.cur())
	for _, msg := range []tea.Msg{agentToolStartMsg{Name: "ReadFile", Args: `{"path":"a.ts"}`}, agentToolEndMsg{Name: "ReadFile", Result: "x"}} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	m.appendStreamTo(m.cur(), "Because.")
	live := rootTranscriptText(m)

	replayed := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 100, 24)
	replayed.seedHistory([]HistoryItem{
		{Kind: "user", Text: "why?"},
		{Kind: "thinking", Text: "Weighing it."},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"a.ts"}`},
		{Kind: "tool_result", Text: "     1\tx\n"},
		{Kind: "assistant", Text: "Because."},
	})
	replayed.rebuild()

	for name, text := range map[string]string{"live": live, "replayed": rootTranscriptText(replayed)} {
		if strings.Contains(text, "Opus 5.5") || strings.Contains(text, "bob") || !strings.Contains(text, "∴") {
			t.Errorf("%s transcript %q, want the thought and reply with no name over them", name, text)
		}
	}
}

func TestFSBackToBackMessagesShareABand(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}}), 100, 24)
	m.seedHistory([]HistoryItem{
		{Kind: "user", Text: "this isn't a product decision"},
		{Kind: "user", Text: "how would we make this general?"},
		{Kind: "user", Text: "check the billing service", FromMain: true},
	})
	m.rebuild()
	text := rootTranscriptText(m)
	if strings.Count(text, "> ") != 2 || !strings.Contains(text, "\n  how would we make this general?") {
		t.Fatalf("transcript %q, want the two messages in a row in one band and main's in its own", text)
	}
}
