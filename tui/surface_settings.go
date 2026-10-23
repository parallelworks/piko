package tui

import (
	"context"
	"strconv"
	"strings"

	parallelworks "github.com/parallelworks/sdk/go/v7"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type settingKind int

// The zero value is reserved: settingsSurface.editRow uses it for "not editing".
const (
	rowCycle settingKind = iota + 1
	rowToggleAttribution
	rowToggleAutoScroll
	rowToggleReduceMotion
	rowToggleMouseClicks
	rowToggleRecap
	rowToggleSubagents
	rowNumberSubagentConcurrency
	rowNumberSubagentDepth
	rowNumberSessionRetention
	rowNumberAutoCompactWindow
	rowLaunchModel
	rowLaunchSubagentModel
	rowLaunchAllocation
	rowToggleRemoteNewSessions
	rowToggleRemoteStart
	rowCycleRemoteCeiling
)

// settingRow is one setting in the /settings menu.
type settingRow struct {
	kind  settingKind
	label string
	value string
	arrow bool // launcher rows render a trailing arrow
}

func boolOnOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// settingsSurface is the /settings menu; its launcher rows push the model and allocation pickers.
type settingsSurface struct {
	picker
	ctx     context.Context
	client  *parallelworks.Client
	svc     SettingsService
	catalog *modelCatalog
	mouseOn bool
	editRow settingKind // the numeric row in the type-in box
	edit    textinput.Model
	// Read once: the runner loads these from the settings file on every call.
	autoScroll, reduceMotion, mouseClicks, recap bool
	// The widest of all the labels, not just the filtered ones, so the value column holds still while filtering.
	labelWidth int
	// From the last render, which keys and clicks measure against.
	width, maxHeight int
}

func newSettingsSurface(ctx context.Context, client *parallelworks.Client, svc SettingsService, catalog *modelCatalog, mouseOn bool) *settingsSurface {
	s := &settingsSurface{
		picker:       newPickerWithSearch(0),
		ctx:          ctx,
		client:       client,
		svc:          svc,
		catalog:      catalog,
		mouseOn:      mouseOn,
		autoScroll:   svc.AutoScrollEnabled(),
		reduceMotion: svc.ReduceMotionEnabled(),
		mouseClicks:  svc.MouseClicksEnabled(),
		recap:        svc.RecapEnabled(),
	}
	for _, r := range s.items() {
		s.labelWidth = max(s.labelWidth, lipgloss.Width(r.label))
	}
	s.refresh()
	return s
}

// Intents for the TUI state a row changes; the rest goes through SettingsService.
type (
	followMsg       struct{ on bool }
	mouseClicksMsg  struct{ on bool }
	recapSettingMsg struct{ on bool }
	reduceMotionMsg struct{ on bool }
)

func (*settingsSurface) id() string { return "settings" }

func (s *settingsSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	if msg, ok := msg.(tea.KeyPressMsg); ok {
		return s.handleKey(msg)
	}
	return surfaceResult{}, nil
}

func (s *settingsSurface) handleKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	if s.editRow != 0 {
		s.editKey(msg)
		return surfaceResult{}, nil
	}
	switch s.navigate(msg, pickerNav{budget: s.rowBudget()}) {
	case pickerRefilter:
		s.refresh()
	case pickerActivate:
		return s.activate()
	case pickerDismiss:
		return surfaceResult{close: true}, nil
	}
	return surfaceResult{}, nil
}

func (s *settingsSurface) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	// The number editor replaces the row list, so a click would activate a hidden setting.
	if s.editRow != 0 {
		return surfaceResult{}, nil, false
	}
	clicked, took := s.listMouse(msg, row, searchPickerFirstRow(), s.rowBudget())
	if clicked {
		res, cmd := s.activate()
		return res, cmd, true
	}
	return surfaceResult{}, nil, took
}

// items builds the rows from the current values, so a change made in the menu shows at once.
func (s *settingsSurface) items() []settingRow {
	remote := s.svc.RemoteControlStatus()
	return []settingRow{
		{kind: rowCycle, label: "Permission mode", value: s.svc.PermissionModeString()},
		{kind: rowToggleAttribution, label: "Co-authored-by trailer", value: boolOnOff(s.svc.AttributionEnabled())},
		{kind: rowToggleAutoScroll, label: "Auto-scroll", value: boolOnOff(s.autoScroll)},
		{kind: rowToggleReduceMotion, label: "Reduce motion", value: boolOnOff(s.reduceMotion)},
		{kind: rowToggleMouseClicks, label: "Mouse clicks", value: boolOnOff(s.mouseClicks)},
		{kind: rowToggleRecap, label: "Session recap", value: boolOnOff(s.recap)},
		{kind: rowToggleSubagents, label: "Subagents", value: boolOnOff(!s.svc.SubagentsDisabled())},
		{kind: rowNumberSubagentConcurrency, label: "Subagent concurrency", value: strconv.Itoa(s.svc.SubagentConcurrency())},
		{kind: rowNumberSubagentDepth, label: "Subagent nesting depth", value: strconv.Itoa(s.svc.SubagentDepthLimit())},
		{kind: rowLaunchSubagentModel, label: "Subagent model", value: subagentModelValue(s.svc.SubagentModel()), arrow: true},
		{kind: rowNumberSessionRetention, label: "Session retention", value: retentionValue(s.svc.SessionRetentionDays())},
		{kind: rowNumberAutoCompactWindow, label: "Auto-compact window", value: autoCompactValue(s.svc.AutoCompactWindow())},
		{kind: rowLaunchModel, label: "Model", value: s.svc.Model(), arrow: true},
		{kind: rowLaunchAllocation, label: "Allocation", value: s.svc.Allocation(), arrow: true},
		{kind: rowToggleRemoteNewSessions, label: "Remote control for new sessions", value: boolOnOff(remote.NewSessions)},
		{kind: rowToggleRemoteStart, label: "Allow remote session start", value: boolOnOff(remote.RemoteStart)},
		{kind: rowCycleRemoteCeiling, label: "Remote permission ceiling", value: remote.Ceiling},
	}
}

func (s *settingsSurface) filtered() []settingRow {
	all := s.items()
	if s.query() == "" {
		return all
	}
	lower := strings.ToLower(s.query())
	filtered := make([]settingRow, 0, len(all))
	for _, r := range all {
		if strings.Contains(strings.ToLower(r.label), lower) {
			filtered = append(filtered, r)
		}
	}
	return filtered
}

// refresh sizes the list to the rows the filter matches.
func (s *settingsSurface) refresh() {
	s.setRows(len(s.filtered()), func(int) string { return "" })
}

// activate applies the row under the cursor and persists it; a launcher row pushes its picker.
func (s *settingsSurface) activate() (surfaceResult, tea.Cmd) {
	rows := s.filtered()
	if len(rows) == 0 || s.cursor >= len(rows) {
		return surfaceResult{}, nil
	}
	switch kind := rows[s.cursor].kind; kind {
	case rowLaunchModel:
		return s.pushModelPicker(sessionModel)
	case rowLaunchSubagentModel:
		return s.pushModelPicker(subagentModel)
	case rowLaunchAllocation:
		a := newAllocationPickerSurface(s.ctx, s.client, s.svc)
		return surfaceResult{push: a}, a.refresh()
	default:
		// Toggling attribution rebuilds the system prompt, which shells out to git.
		return surfaceResult{intent: s.change(kind)}, clearStrayWrites()
	}
}

func (s *settingsSurface) pushModelPicker(target modelTarget) (surfaceResult, tea.Cmd) {
	p := newModelPickerSurface(s.ctx, s.client, s.svc, target, s.mouseOn && s.mouseClicks)
	return surfaceResult{push: p}, p.start(s.catalog)
}

// change applies a toggle, cycle or numeric row, and returns the intent for any TUI state it moves.
func (s *settingsSurface) change(kind settingKind) tea.Msg {
	switch kind {
	case rowCycle:
		s.svc.CyclePermissionMode(s.ctx)
	case rowToggleAttribution:
		s.svc.SetAttribution(s.ctx, !s.svc.AttributionEnabled())
	case rowToggleAutoScroll:
		s.autoScroll = !s.autoScroll
		s.svc.SetAutoScroll(s.autoScroll)
		return followMsg{on: s.autoScroll}
	case rowToggleReduceMotion:
		s.reduceMotion = !s.reduceMotion
		s.svc.SetReduceMotion(s.reduceMotion)
		return reduceMotionMsg{on: s.reduceMotion}
	case rowToggleMouseClicks:
		s.mouseClicks = !s.mouseClicks
		s.svc.SetMouseClicks(s.mouseClicks)
		return mouseClicksMsg{on: s.mouseClicks}
	case rowToggleRecap:
		s.recap = !s.recap
		s.svc.SetRecap(s.recap)
		return recapSettingMsg{on: s.recap}
	case rowToggleSubagents:
		s.svc.SetSubagentsDisabled(!s.svc.SubagentsDisabled())
	case rowToggleRemoteNewSessions:
		s.svc.SetRemoteControlNewSessions(!s.svc.RemoteControlStatus().NewSessions)
	case rowToggleRemoteStart:
		s.svc.SetRemoteStart(!s.svc.RemoteControlStatus().RemoteStart)
	case rowCycleRemoteCeiling:
		s.svc.CycleRemoteCeiling()
	case rowNumberSubagentConcurrency, rowNumberSubagentDepth, rowNumberSessionRetention, rowNumberAutoCompactWindow:
		// Numeric rows open a type-in box instead of changing anything yet.
		s.editRow = kind
		s.edit = newNumberInput(numberInputLimit(kind))
	}
	return nil
}

// subagentModelValue labels an unset subagent default as inheriting.
func subagentModelValue(model string) string {
	if model == "" {
		return "inherit session"
	}
	return model
}

// retentionValue labels the retention window; unset or negative keeps sessions forever.
func retentionValue(days int) string {
	if days <= 0 {
		return "off"
	}
	return strconv.Itoa(days)
}

// autoCompactValue labels the auto-compaction cap; unset means the model's own window.
func autoCompactValue(tokens int64) string {
	if tokens <= 0 {
		return "auto"
	}
	return strconv.FormatInt(tokens, 10)
}

func numberInputLimit(kind settingKind) int {
	if kind == rowNumberAutoCompactWindow {
		return 7
	}
	return 3
}

// editContext is the label and current value of the numeric row being edited.
func (s *settingsSurface) editContext() (label, current string) {
	switch s.editRow {
	case rowNumberSubagentConcurrency:
		return "Subagent concurrency", strconv.Itoa(s.svc.SubagentConcurrency())
	case rowNumberSessionRetention:
		return "Session retention (days)", retentionValue(s.svc.SessionRetentionDays())
	case rowNumberAutoCompactWindow:
		return "Auto-compact window (tokens)", autoCompactValue(s.svc.AutoCompactWindow())
	}
	return "Subagent nesting depth", strconv.Itoa(s.svc.SubagentDepthLimit())
}

func (s *settingsSurface) editKey(msg tea.KeyPressMsg) {
	switch {
	case key.Matches(msg, pickerKeys.confirm):
		s.applyEdit()
		return
	case key.Matches(msg, pickerKeys.dismiss):
		s.editRow = 0
		s.edit.SetValue("")
		return
	}
	// Digits only; editing keys carry no rune and pass through.
	if t := typedRune(msg); t != "" && (len(t) != 1 || t < "0" || t > "9") {
		return
	}
	s.edit, _ = s.edit.Update(normalizeRuneKey(msg))
}

// applyEdit applies the typed number and closes the box; empty or invalid input keeps the current value.
func (s *settingsSurface) applyEdit() {
	kind := s.editRow
	value := strings.TrimSpace(s.edit.Value())
	s.editRow = 0
	s.edit.SetValue("")
	n, err := strconv.Atoi(value)
	if err != nil {
		return
	}
	switch kind {
	case rowNumberSubagentConcurrency:
		if n >= 1 {
			s.svc.SetSubagentConcurrency(n)
		}
	case rowNumberSubagentDepth:
		if n >= 1 {
			s.svc.SetSubagentDepthLimit(n)
		}
	case rowNumberSessionRetention:
		// 0 turns the sweep off: sessions are kept forever.
		s.svc.SetSessionRetentionDays(n)
	case rowNumberAutoCompactWindow:
		// 0 restores the model's own window.
		s.svc.SetAutoCompactWindow(int64(n))
	}
}

func (s *settingsSurface) editView(width int) string {
	label, current := s.editContext()
	var body strings.Builder
	body.WriteString("  " + label + dimStyle.Render("  (current "+current+")") + "\n")
	s.edit.Placeholder = "type a number, empty keeps " + current
	s.edit.SetWidth(max(width-lipgloss.Width(s.edit.Prompt), 1))
	body.WriteString(searchBoxFocusedStyle.Width(width).Render(s.edit.View()) + "\n")
	return panelView("Settings", body.String(), "enter apply · esc cancel", width)
}

// rowBudget leaves the panel's chrome (rule, title, search box, key hint) inside the host's budget.
func (s *settingsSurface) rowBudget() int {
	return max(s.maxHeight-8, 3)
}

const settingsHint = "type to filter · ↑/↓ move · enter change · esc close"

func (s *settingsSurface) view(width, maxHeight int) string {
	s.width, s.maxHeight = width, maxHeight
	if s.editRow != 0 {
		return strings.TrimSuffix(s.editView(width), "\n")
	}
	rows := s.filtered()
	s.measure(rows)
	chrome := searchPickerChrome{
		title:       "Settings",
		placeholder: "Search settings…",
		hint:        settingsHint,
	}
	return strings.TrimSuffix(searchPickerView(width, &s.picker, chrome, s.rowBudget(), dimStyle.Render("  no matches"), func(itemIdx int, selected bool) string {
		return settingRowView(rows[itemIdx], s.labelWidth, width, selected && !s.onSearch())
	}, nil), "\n")
}

const settingsStackIndent = 4

// measure gives each row its height at the last render's width, so windowing and clicks see wrapped rows.
func (s *settingsSurface) measure(rows []settingRow) {
	s.rowHeight = func(itemIdx int) int {
		if itemIdx < 0 || itemIdx >= len(rows) {
			return 1
		}
		return lipgloss.Height(settingRowView(rows[itemIdx], s.labelWidth, s.width, false))
	}
}

func settingRowView(it settingRow, labelWidth, width int, selected bool) string {
	marker := "  "
	label := it.label
	value := it.value
	if it.arrow {
		value += "  →"
	}
	inlineWidth := 2 + labelWidth + 1 + lipgloss.Width(value)
	if selected {
		marker = boldStyle.Render("> ")
		label = boldStyle.Underline(true).Render(label)
		value = boldStyle.Render(value)
	}
	if width > 0 && inlineWidth > width {
		return stackedSettingRow(marker, label, value, width)
	}
	return marker + label + strings.Repeat(" ", labelWidth-lipgloss.Width(it.label)) + " " + value
}

func stackedSettingRow(marker, label, value string, width int) string {
	labelLines := strings.Split(ansi.Wrap(label, max(width-2, 1), ""), "\n")
	labelLines[0] = marker + labelLines[0]
	for i := 1; i < len(labelLines); i++ {
		labelLines[i] = "  " + labelLines[i]
	}
	indentWidth := min(settingsStackIndent, max(width-1, 1))
	indent := strings.Repeat(" ", indentWidth)
	value = indentLines(ansi.Wrap(value, max(width-indentWidth, 1), ""), indent)
	return strings.Join(labelLines, "\n") + "\n" + value
}
