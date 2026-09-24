package tui

import (
	"context"
	"strconv"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type settingKind int

// The zero value is reserved: composer.settingsEditRow uses it for "not editing".
const (
	rowCycle settingKind = iota + 1
	rowToggleAttribution
	rowToggleAutoScroll
	rowToggleReduceMotion
	rowToggleMouseClicks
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

// settingsAction tells the renderer what follow-up only it can do after a row is
// activated: open a picker, or sync live full-screen state.
type settingsAction int

const (
	settingsHandled settingsAction = iota
	settingsOpenModel
	settingsOpenSubagentModel
	settingsOpenAllocation
	settingsSyncFollow
	settingsSyncMouse
)

// settingRow is one line in the interactive /settings menu.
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

// settingsItems returns the settings menu rows built from the agent's live
// preference values, so the displayed values reflect changes made in the menu.
func (c composer) settingsItems() []settingRow {
	remote := c.agent.RemoteControlStatus()
	rows := []settingRow{
		{kind: rowCycle, label: "Permission mode", value: c.agent.PermissionModeString()},
		{kind: rowToggleAttribution, label: "Co-authored-by trailer", value: boolOnOff(c.agent.AttributionEnabled())},
		{kind: rowToggleAutoScroll, label: "Auto-scroll", value: boolOnOff(c.agent.AutoScrollEnabled())},
	}
	rows = append(rows,
		settingRow{kind: rowToggleReduceMotion, label: "Reduce motion", value: boolOnOff(c.agent.ReduceMotionEnabled())},
		settingRow{kind: rowToggleMouseClicks, label: "Mouse clicks", value: boolOnOff(c.agent.MouseClicksEnabled())},
		settingRow{kind: rowToggleSubagents, label: "Subagents", value: boolOnOff(!c.agent.SubagentsDisabled())},
		settingRow{kind: rowNumberSubagentConcurrency, label: "Subagent concurrency", value: strconv.Itoa(c.agent.SubagentConcurrency())},
		settingRow{kind: rowNumberSubagentDepth, label: "Subagent nesting depth", value: strconv.Itoa(c.agent.SubagentDepthLimit())},
		settingRow{kind: rowLaunchSubagentModel, label: "Subagent model", value: subagentModelValue(c.agent.SubagentModel()), arrow: true},
		settingRow{kind: rowNumberSessionRetention, label: "Session retention", value: retentionValue(c.agent.SessionRetentionDays())},
		settingRow{kind: rowNumberAutoCompactWindow, label: "Auto-compact window", value: autoCompactValue(c.agent.AutoCompactWindow())},
		settingRow{kind: rowLaunchModel, label: "Model", value: c.agent.Model(), arrow: true},
		settingRow{kind: rowLaunchAllocation, label: "Allocation", value: c.agent.Allocation(), arrow: true},
		settingRow{kind: rowToggleRemoteNewSessions, label: "Remote control for new sessions", value: boolOnOff(remote.NewSessions)},
		settingRow{kind: rowToggleRemoteStart, label: "Allow remote session start", value: boolOnOff(remote.RemoteStart)},
		settingRow{kind: rowCycleRemoteCeiling, label: "Remote permission ceiling", value: remote.Ceiling},
	)
	return rows
}

// filteredSettings returns the rows matching the current search filter
// (case-insensitive substring on the label).
func (c composer) filteredSettings() []settingRow {
	all := c.settingsItems()
	if c.settingsPicker.query() == "" {
		return all
	}
	lower := strings.ToLower(c.settingsPicker.query())
	filtered := make([]settingRow, 0, len(all))
	for _, r := range all {
		if strings.Contains(strings.ToLower(r.label), lower) {
			filtered = append(filtered, r)
		}
	}
	return filtered
}

// refreshSettingsRows rebuilds the settings picker's rows from the current
// values, keeping the cursor where it was (setRows clamps it into range) so a
// row's own change cannot slide the selection onto another setting.
func (c *composer) refreshSettingsRows(width int) {
	rows := c.filteredSettings()
	c.settingsPicker.setRows(len(rows), func(int) string { return "" })
	c.layoutSettingsRows(rows, width)
}

// settingsActivate applies the change for the given row, persisting to disk, and
// returns any follow-up the renderer must perform.
func (c *composer) settingsActivate(ctx context.Context, row settingRow) settingsAction {
	switch row.kind {
	case rowCycle:
		c.agent.CyclePermissionMode(ctx)
	case rowToggleAttribution:
		c.agent.SetAttribution(ctx, !c.agent.AttributionEnabled())
	case rowToggleAutoScroll:
		c.agent.SetAutoScroll(!c.agent.AutoScrollEnabled())
		return settingsSyncFollow
	case rowToggleReduceMotion:
		enabled := !c.agent.ReduceMotionEnabled()
		c.agent.SetReduceMotion(enabled)
		c.reduceMotion = enabled
	case rowToggleMouseClicks:
		c.agent.SetMouseClicks(!c.agent.MouseClicksEnabled())
		return settingsSyncMouse
	case rowToggleSubagents:
		c.agent.SetSubagentsDisabled(!c.agent.SubagentsDisabled())
	case rowToggleRemoteNewSessions:
		c.agent.SetRemoteControlNewSessions(!c.agent.RemoteControlStatus().NewSessions)
	case rowToggleRemoteStart:
		c.agent.SetRemoteStart(!c.agent.RemoteControlStatus().RemoteStart)
	case rowCycleRemoteCeiling:
		c.agent.CycleRemoteCeiling()
	case rowNumberSubagentConcurrency, rowNumberSubagentDepth, rowNumberSessionRetention, rowNumberAutoCompactWindow:
		// Numeric rows open a type-in box instead of changing anything yet.
		c.settingsEditRow = row.kind
		c.settingsEdit = newNumberInput(numberInputLimit(row.kind))
		c.settingsPicker.focus = c.settingsPicker.listZone()
	case rowLaunchModel:
		c.pickerReturn = stateSettings
		c.pickerForSubagent = false
		return settingsOpenModel
	case rowLaunchSubagentModel:
		c.pickerReturn = stateSettings
		c.pickerForSubagent = true
		return settingsOpenSubagentModel
	case rowLaunchAllocation:
		c.pickerReturn = stateSettings
		return settingsOpenAllocation
	}
	return settingsHandled
}

// subagentModelValue labels an unset subagent default as inheriting.
func subagentModelValue(model string) string {
	if model == "" {
		return "inherit session"
	}
	return model
}

// retentionValue labels the retention window: unset (or negative) means the
// sweep is off and sessions are kept forever.
func retentionValue(days int) string {
	if days <= 0 {
		return "off"
	}
	return strconv.Itoa(days)
}

// autoCompactValue labels the auto-compaction window cap: unset means the
// model's own window.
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

// settingsEditContext returns the label and current value of the numeric row
// being edited.
func (c composer) settingsEditContext() (label, current string) {
	switch c.settingsEditRow {
	case rowNumberSubagentConcurrency:
		return "Subagent concurrency", strconv.Itoa(c.agent.SubagentConcurrency())
	case rowNumberSessionRetention:
		return "Session retention (days)", retentionValue(c.agent.SessionRetentionDays())
	case rowNumberAutoCompactWindow:
		return "Auto-compact window (tokens)", autoCompactValue(c.agent.AutoCompactWindow())
	}
	return "Subagent nesting depth", strconv.Itoa(c.agent.SubagentDepthLimit())
}

// applySettingsEdit parses and applies the typed number, closing the box.
// Empty or invalid input keeps the current value.
func (c *composer) applySettingsEdit() {
	kind := c.settingsEditRow
	value := strings.TrimSpace(c.settingsEdit.Value())
	c.settingsEditRow = 0
	c.settingsEdit.SetValue("")
	n, err := strconv.Atoi(value)
	if err != nil {
		return
	}
	switch kind {
	case rowNumberSubagentConcurrency:
		if n >= 1 {
			c.agent.SetSubagentConcurrency(n)
		}
	case rowNumberSubagentDepth:
		if n >= 1 {
			c.agent.SetSubagentDepthLimit(n)
		}
	case rowNumberSessionRetention:
		// 0 turns the sweep off: sessions are kept forever.
		c.agent.SetSessionRetentionDays(n)
	case rowNumberAutoCompactWindow:
		// 0 restores the model's own window.
		c.agent.SetAutoCompactWindow(int64(n))
	}
}

// settingsEditView renders the numeric type-in box shown in place of the menu
// while a number row is being edited.
func (c composer) settingsEditView(width int) string {
	label, current := c.settingsEditContext()
	var body strings.Builder
	body.WriteString("  " + label + dimStyle.Render("  (current "+current+")") + "\n")
	c.settingsEdit.Placeholder = "type a number, empty keeps " + current
	c.settingsEdit.SetWidth(max(width-lipgloss.Width(c.settingsEdit.Prompt), 1))
	body.WriteString(searchBoxFocusedStyle.Width(width).Render(c.settingsEdit.View()) + "\n")
	return panelView("Settings", body.String(), "enter apply · esc cancel", width)
}

// settingsMaxRows is the row budget for the settings window, sized so the panel
// (rule, title, bordered search box, hints, key hint, status line) fits the
// terminal height.
func settingsMaxRows(height int) int {
	if height <= 0 {
		return 3
	}
	return max(height-14, 3)
}

// settingsView renders the settings menu as a full-width footer panel — rule,
// title, bordered search box, windowed rows, and the key hint.
func (c composer) settingsView(width, height int) string {
	if c.settingsEditRow != 0 {
		return c.settingsEditView(width)
	}
	rows := c.filteredSettings()
	c.layoutSettingsRows(rows, width)
	chrome := searchPickerChrome{
		title:       "Settings",
		placeholder: "Search settings…",
		hint:        settingsHint(),
	}
	return searchPickerView(width, &c.settingsPicker, chrome, settingsMaxRows(height), dimStyle.Render("  no matches"), func(itemIdx int, selected bool) string {
		return settingRowView(rows[itemIdx], selected && !c.settingsPicker.onSearch(), width)
	}, nil)
}

const (
	settingsLabelWidth  = 24
	settingsStackIndent = 4
)

func (c *composer) layoutSettingsRows(rows []settingRow, width int) {
	c.settingsPicker.rowHeight = func(itemIdx int) int {
		if itemIdx < 0 || itemIdx >= len(rows) {
			return 1
		}
		return lipgloss.Height(settingRowView(rows[itemIdx], false, width))
	}
}

func settingRowView(it settingRow, selected bool, width int) string {
	marker := "  "
	label := it.label
	value := it.value
	if it.arrow {
		value += "  →"
	}
	if selected {
		marker = boldStyle.Render("> ")
		label = boldStyle.Underline(true).Render(label)
		value = boldStyle.Render(value)
	}

	inlineWidth := 2 + max(settingsLabelWidth, lipgloss.Width(it.label)) + 1 + lipgloss.Width(it.value)
	if it.arrow {
		inlineWidth += 3
	}
	var main string
	if width > 0 && inlineWidth > width {
		main = stackedSettingRow(marker, label, value, width)
	} else {
		labelPad := strings.Repeat(" ", max(settingsLabelWidth-lipgloss.Width(it.label), 0))
		main = marker + label + labelPad + " " + value
	}
	return main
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

// settingsHint is the key hint shown under the settings menu.
func settingsHint() string {
	return "type to filter · ↑/↓ move · enter change · esc close"
}

// typedRune extracts a single typed character from a key press for type-ahead
// filters, preferring the UTF-8 Text and falling back to a single-rune String.
func typedRune(msg tea.KeyPressMsg) string {
	if msg.Text != "" {
		return msg.Text
	}
	if s := msg.String(); utf8.RuneCountInString(s) == 1 {
		return s
	}
	return ""
}
