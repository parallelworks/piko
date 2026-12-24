package tui

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// loadedSettings renders the panel once at a terminal's size, as the host does before any key, and returns its list of settings.
func loadedSettings(t *testing.T, svc *stubSettings, width, height int) *settingsListTab {
	t.Helper()
	p := newSettingsSurface(t.Context(), nil, svc, &stubAgent{}, &modelCatalog{}, true)
	var h surfaceHost
	p.view(width, h.budget(height))
	return p.tabs[settingsList].(*settingsListTab)
}

// requireSettingsList fails the test unless the Settings panel holds the footer on its list of settings, and returns that tab.
func requireSettingsList(t *testing.T, m FSModel) *settingsListTab {
	t.Helper()
	p := requireSurface[*settingsSurface](t, m)
	if p.active != settingsList {
		t.Fatalf("the Settings panel shows its %s tab, want the settings", p.tabs[p.active].title())
	}
	return p.tabs[settingsList].(*settingsListTab)
}

// cursorOn puts the cursor on the row of the given kind.
func cursorOn(t *testing.T, s *settingsListTab, kind settingKind) int {
	t.Helper()
	for i, r := range s.filtered() {
		if r.kind == kind {
			s.cursor = i
			return i
		}
	}
	t.Fatalf("no settings row of kind %d", kind)
	return -1
}

func settingsType(s *settingsListTab, text string) {
	for _, r := range text {
		s.update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestSettingsRowsShowLiveValues(t *testing.T) {
	s := loadedSettings(t, &stubSettings{mode: "accept-edits", subConcurrency: 10, subDepth: 1, autoScrollOff: true, reduceMotion: true, mouseClicks: true}, 80, 24)
	want := map[string]string{
		"Permission mode":        "accept-edits",
		"Auto-scroll":            "off",
		"Reduce motion":          "on",
		"Mouse clicks":           "on",
		"Subagents":              "on",
		"Subagent concurrency":   "10",
		"Subagent nesting depth": "1",
		"Subagent model":         "inherit session",
		"Session retention":      "off",
		"Auto-compact window":    "auto",
	}
	for _, r := range s.filtered() {
		if w, ok := want[r.label]; ok && r.value != w {
			t.Errorf("%s = %q, want %q", r.label, r.value, w)
		}
		delete(want, r.label)
	}
	for label := range want {
		t.Errorf("no %s row", label)
	}
}

func TestSettingsTogglesGoThroughTheService(t *testing.T) {
	for name, tc := range map[string]struct {
		kind    settingKind
		changed func(*stubSettings) bool
	}{
		"permission mode":      {rowCycle, func(s *stubSettings) bool { return s.mode != "accept-edits" }},
		"attribution":          {rowToggleAttribution, func(s *stubSettings) bool { return s.attribution }},
		"subagents":            {rowToggleSubagents, func(s *stubSettings) bool { return s.subDisabled }},
		"remote new sessions":  {rowToggleRemoteNewSessions, func(s *stubSettings) bool { return s.remote.NewSessions }},
		"remote session start": {rowToggleRemoteStart, func(s *stubSettings) bool { return s.remote.RemoteStart }},
		"remote shell":         {rowToggleRemoteShell, func(s *stubSettings) bool { return s.remote.RemoteShell }},
		"remote ceiling":       {rowCycleRemoteCeiling, func(s *stubSettings) bool { return s.ceilingCycles == 1 }},
	} {
		svc := &stubSettings{mode: "accept-edits"}
		s := loadedSettings(t, svc, 80, 24)
		cursorOn(t, s, tc.kind)
		res, cmd := s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if !tc.changed(svc) {
			t.Errorf("%s: enter did not change the setting", name)
		}
		if res != (surfaceResult{}) || cmd == nil {
			t.Errorf("%s: result %+v, cmd %v; want the menu kept open and a repaint", name, res, cmd)
		}
	}
}

func TestSettingsTogglesReturnTheTUIStateTheyMove(t *testing.T) {
	for name, tc := range map[string]struct {
		kind  settingKind
		want  tea.Msg
		saved func(*stubSettings) bool
	}{
		"auto-scroll":   {rowToggleAutoScroll, followMsg{on: false}, func(s *stubSettings) bool { return s.autoScrollOff }},
		"mouse clicks":  {rowToggleMouseClicks, mouseClicksMsg{on: true}, func(s *stubSettings) bool { return s.mouseClicks }},
		"reduce motion": {rowToggleReduceMotion, reduceMotionMsg{on: true}, func(s *stubSettings) bool { return s.reduceMotion }},
		"session recap": {rowToggleRecap, recapSettingMsg{on: false}, func(s *stubSettings) bool { return s.recapOff }},
	} {
		svc := &stubSettings{}
		s := loadedSettings(t, svc, 80, 24)
		cursorOn(t, s, tc.kind)
		res, _ := s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if res.intent != tc.want || res.close || !tc.saved(svc) {
			t.Errorf("%s: result %+v, saved %v; want the menu open with intent %+v, and the change saved", name, res, tc.saved(svc), tc.want)
		}
	}
}

func TestSettingsNumberRowsApplyTheTypedValue(t *testing.T) {
	for name, tc := range map[string]struct {
		kind  settingKind
		svc   stubSettings
		typed string
		got   func(*stubSettings) int64
		want  int64
	}{
		"concurrency":               {rowNumberSubagentConcurrency, stubSettings{subConcurrency: 4}, "12", func(s *stubSettings) int64 { return int64(s.subConcurrency) }, 12},
		"concurrency out of range":  {rowNumberSubagentConcurrency, stubSettings{subConcurrency: 4}, "0", func(s *stubSettings) int64 { return int64(s.subConcurrency) }, 4},
		"daily limit five digits":   {rowNumberSubagentDailyLimit, stubSettings{subDailyLimit: 200}, "10000", func(s *stubSettings) int64 { return int64(s.subDailyLimit) }, 10_000},
		"daily limit out of range":  {rowNumberSubagentDailyLimit, stubSettings{subDailyLimit: 200}, "0", func(s *stubSettings) int64 { return int64(s.subDailyLimit) }, 200},
		"depth left empty":          {rowNumberSubagentDepth, stubSettings{subDepth: 1}, "", func(s *stubSettings) int64 { return int64(s.subDepth) }, 1},
		"retention":                 {rowNumberSessionRetention, stubSettings{}, "45", func(s *stubSettings) int64 { return int64(s.retentionDays) }, 45},
		"retention 0 turns it off":  {rowNumberSessionRetention, stubSettings{retentionDays: 45}, "0", func(s *stubSettings) int64 { return int64(s.retentionDays) }, 0},
		"auto-compact seven digits": {rowNumberAutoCompactWindow, stubSettings{}, "1048576", func(s *stubSettings) int64 { return s.autoCompactWin }, 1_048_576},
		"auto-compact 0 restores":   {rowNumberAutoCompactWindow, stubSettings{autoCompactWin: 1_048_576}, "0", func(s *stubSettings) int64 { return s.autoCompactWin }, 0},
	} {
		svc := tc.svc
		svc.mode = "accept-edits"
		s := loadedSettings(t, &svc, 80, 24)
		row := cursorOn(t, s, tc.kind)
		s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if s.editRow != tc.kind || s.edit.Value() != "" {
			t.Fatalf("%s: edit box not opened empty: row %d, value %q", name, s.editRow, s.edit.Value())
		}
		settingsType(s, tc.typed)
		s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if got := tc.got(&svc); got != tc.want {
			t.Errorf("%s: value %d, want %d", name, got, tc.want)
		}
		if s.editRow != 0 || s.cursor != row {
			t.Errorf("%s: after apply the box is %d and the cursor on %d, want closed on %d", name, s.editRow, s.cursor, row)
		}
		// The enter that closes the box must not also activate a row.
		if svc.mode != "accept-edits" {
			t.Errorf("%s: permission mode changed to %q", name, svc.mode)
		}
	}
}

func TestSettingsNumberBoxTakesDigitsOnly(t *testing.T) {
	svc := &stubSettings{subConcurrency: 4}
	s := loadedSettings(t, svc, 80, 24)
	cursorOn(t, s, rowNumberSubagentConcurrency)
	s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	settingsType(s, "12x345")
	if s.edit.Value() != "123" {
		t.Fatalf("edit value = %q, want three digits with the rest ignored", s.edit.Value())
	}
	s.update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if s.edit.Value() != "12" {
		t.Fatalf("after backspace = %q, want 12", s.edit.Value())
	}

	// Esc cancels without applying, and leaves the menu open.
	if res, _ := s.update(tea.KeyPressMsg{Code: tea.KeyEscape}); res.close {
		t.Error("esc in the box closed the menu")
	}
	if svc.subConcurrency != 4 || s.editRow != 0 {
		t.Errorf("esc applied a value: concurrency %d, box %d", svc.subConcurrency, s.editRow)
	}
}

func TestSettingsNumberBoxTakesNoClicks(t *testing.T) {
	svc := &stubSettings{}
	s := loadedSettings(t, svc, 80, 24)
	cursorOn(t, s, rowNumberSubagentConcurrency)
	s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	// The box covers the rows, so a click on where attribution was must not toggle it.
	if _, _, took := s.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, searchListTop()+1); took || svc.attribution {
		t.Errorf("a click under the number box was taken (%v) or toggled attribution (%v)", took, svc.attribution)
	}
}

func TestSettingsLaunchersPushTheirPickers(t *testing.T) {
	for name, tc := range map[string]struct {
		kind   settingKind
		target modelTarget
	}{
		"model":          {rowLaunchModel, sessionModel},
		"subagent model": {rowLaunchSubagentModel, subagentModel},
	} {
		s := loadedSettings(t, &stubSettings{mouseClicks: true}, 80, 24)
		cursorOn(t, s, tc.kind)
		res, cmd := s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
		p, ok := res.push.(*modelPickerSurface)
		if !ok || res.close || p.target != tc.target || !p.clicks {
			t.Fatalf("%s: result %+v, want the menu kept under a model picker for target %d", name, res, tc.target)
		}
		if cmd == nil || !p.loading() {
			t.Errorf("%s: with no catalog the picker should fetch", name)
		}
	}

	s := loadedSettings(t, &stubSettings{model: "org:test/model"}, 80, 24)
	s.catalog.models = []parallelworks.ModelEntry{{ID: "me:cheap/model"}}
	cursorOn(t, s, rowLaunchModel)
	res, cmd := s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if p := res.push.(*modelPickerSurface); cmd != nil || p.loading() || len(p.models) != 1 || p.clicks {
		t.Errorf("with a catalog and clicks off, the picker should open on it without fetching or offering clicks: cmd %v, loading %v, clicks %v", cmd, p.loading(), p.clicks)
	}

	cursorOn(t, s, rowLaunchAllocation)
	res, cmd = s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if _, ok := res.push.(*allocationPickerSurface); !ok || res.close || cmd == nil {
		t.Errorf("allocation: result %+v, want the menu kept under a fetching allocation picker", res)
	}
}

func TestSettingsEnterWithNoMatchesDoesNothing(t *testing.T) {
	svc := &stubSettings{mode: "accept-edits"}
	s := loadedSettings(t, svc, 80, 24)
	settingsType(s, "zzz")
	if res, cmd := s.update(tea.KeyPressMsg{Code: tea.KeyEnter}); res != (surfaceResult{}) || cmd != nil || svc.mode != "accept-edits" {
		t.Errorf("enter on an empty list: result %+v, cmd %v, mode %q", res, cmd, svc.mode)
	}
}

func TestSettingsClickActivatesTheRow(t *testing.T) {
	svc := &stubSettings{}
	s := loadedSettings(t, svc, 80, 24)
	// Rows: [Permission mode][Co-authored-by trailer]...
	if _, _, took := s.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, searchListTop()+1); !took || !svc.attribution {
		t.Errorf("clicking the attribution row: taken %v, attribution %v; want it toggled", took, svc.attribution)
	}
}

// valueColumns maps each drawn row with a value to the column the value starts in.
func valueColumns(s *settingsListTab) map[string]int {
	cols := map[string]int{}
	for line := range strings.SplitSeq(ansi.Strip(s.body(80, 30)), "\n") {
		for _, r := range s.items() {
			for _, marker := range []string{pickerNoPointer, pickerPointer} {
				if r.value == "" || !strings.HasPrefix(line, marker+r.label+" ") {
					continue
				}
				rest := line[len(marker)+len(r.label):]
				cols[r.label] = ansi.StringWidth(line) - ansi.StringWidth(strings.TrimLeft(rest, " "))
			}
		}
	}
	return cols
}

func TestSettingsValuesLineUpWhileFiltering(t *testing.T) {
	s := loadedSettings(t, &stubSettings{mode: "accept-edits", remote: RemoteControlStatus{Ceiling: "accept-edits"}}, 80, 40)
	all := valueColumns(s)
	settingsType(s, "auto-")
	filtered := valueColumns(s)
	// The stub has no model or allocation, so those two rows draw no value.
	if len(all) != len(s.items())-2 || len(filtered) != 2 {
		t.Fatalf("drew %d values unfiltered and %d filtered, want %d and 2", len(all), len(filtered), len(s.items())-2)
	}
	want := all["Remote control for new sessions"]
	for label, col := range all {
		if col != want {
			t.Errorf("%s value starts at column %d, want %d", label, col, want)
		}
	}
	for label, col := range filtered {
		if col != want {
			t.Errorf("filtered: %s value starts at column %d, want %d", label, col, want)
		}
	}
}

func TestSettingsRowStacksWhenTooWide(t *testing.T) {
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
			view := settingRowView(row, len(row.label), tc.width, tc.selected)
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

func TestSettingsLongRowsWrapAndMapClicks(t *testing.T) {
	s := loadedSettings(t, &stubSettings{}, 32, 30)
	target := cursorOn(t, s, rowToggleRemoteNewSessions)
	s.scroll = target
	for i, line := range strings.Split(s.body(32, s.height), "\n") {
		if got := ansi.StringWidth(line); got > 32 {
			t.Errorf("line %d width = %d, want <= 32: %q", i, got, ansi.Strip(line))
		}
	}

	budget := s.rowBudget()
	start, end, moreAbove := s.layout(budget)
	y := searchListTop()
	if moreAbove > 0 {
		y++
	}
	for _, row := range s.drawnRows(start, end) {
		if row.itemIdx == target {
			break
		}
		y += s.lineSpan(row)
	}
	height := s.lineSpan(pickerRow{itemIdx: target})
	if height < 2 {
		t.Fatalf("long row height = %d, want at least 2", height)
	}
	for line := range height {
		s.cursor = 0
		s.mouse(tea.MouseMotionMsg{}, y+line)
		if s.cursor != target {
			t.Errorf("hovering line %d of the long row put the cursor on %d, want %d", line, s.cursor, target)
		}
	}
}

func TestSettingsWheelScrollUsesLineHeights(t *testing.T) {
	s := loadedSettings(t, &stubSettings{}, 32, 20)
	for range len(s.rows) * 2 {
		s.mouse(tea.MouseWheelMsg{Button: tea.MouseWheelDown}, searchListTop())
	}
	budget := s.rowBudget()
	if got, want := s.scroll, s.maxScrollRow(budget); got != want {
		t.Errorf("settings scroll = %d, want max tall-row scroll %d", got, want)
	}
	if start, end, _ := s.layout(budget); end != len(s.rows) {
		t.Errorf("last settings window = [%d,%d), want it to reach %d rows", start, end, len(s.rows))
	}
}

func TestSettingsUsageShowsTheWindowsCostAndTheRootsProviderUsage(t *testing.T) {
	root := &stubAgent{mode: "accept-edits", slashResult: "the root's usage"}
	child := &stubAgent{mode: "accept-edits", slashResult: "the child's cost"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: root}), 80, 24)
	m.sessions = append(m.sessions, &agentSession{id: "task-1", name: "scan", agent: child})
	m.sessionByID["task-1"] = m.sessions[1]
	m.switchSession(1)
	m.composer.textarea.SetValue("/usage")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAll(u.(FSModel), cmd)
	p := requireSurface[*settingsSurface](t, m)
	if body := ansi.Strip(p.tabs[settingsUsage].body(80, 10)); p.active != settingsUsage || body != "the child's cost\n\nthe root's usage" {
		t.Errorf("shows tab %d with %q, want Usage with the child's cost, then the root's usage", p.active, body)
	}
	if !slices.Equal(child.slashCalls, []string{"cost "}) || !slices.Equal(root.slashCalls, []string{"usage "}) {
		t.Errorf("the viewed window answered %v and the root %v, want /cost from the window and /usage from the root", child.slashCalls, root.slashCalls)
	}
}

// A typed /usage refresh reads afresh as ctrl+r does, rather than answering from the cache.
func TestSettingsUsageRefreshTypedOrOnCtrlR(t *testing.T) {
	root := &stubAgent{mode: "accept-edits", slashResult: "usage"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: root}), 80, 24)
	m.composer.textarea.SetValue("/usage refresh")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAll(u.(FSModel), cmd)
	if p := requireSurface[*settingsSurface](t, m); p.active != settingsUsage {
		t.Fatalf("/usage refresh opened tab %d, want Usage", p.active)
	}
	u, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	landAll(u.(FSModel), cmd)
	if want := []string{"cost ", "usage refresh", "cost ", "usage refresh"}; !slices.Equal(root.slashCalls, want) {
		t.Errorf("asked %v, want /usage refresh typed and again on ctrl+r", root.slashCalls)
	}
}

var moreBelow = regexp.MustCompile(`↓ \d+ more`)

// Every tab fits the terminal down to 20 columns, the strip and the whole hint on screen, and a long answer scrolls to its last line.
func TestSettingsPanelFitsNarrowTerminals(t *testing.T) {
	for _, width := range []int{20, 40, 80} {
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", slashResults: settingsAnswers}}), width, 24)
		m.composer.textarea.SetValue("/settings")
		u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = landAll(u.(FSModel), cmd)
		for _, tab := range []string{"Settings", "Status", "Usage"} {
			p := requireSurface[*settingsSurface](t, m)
			requireOnScreen(t, m, append([]string{"Settings", "Status", "Usage"}, strings.Fields(p.tabs[p.active].hint())...)...)
			if tab == "Usage" {
				for range 40 {
					m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
				}
				if screen := ansi.Strip(m.View().Content); moreBelow.MatchString(screen) || !strings.Contains(screen, "CDT") {
					t.Errorf("%d columns: Usage never scrolls to its last line:\n%s", width, screen)
				}
			}
			u, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
			m = landAll(u.(FSModel), cmd)
		}
	}
}
