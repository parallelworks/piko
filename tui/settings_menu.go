package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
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
	rowLaunchModel
	rowLaunchSubagentModel
	rowLaunchAllocation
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
	note  string // shown dim after the value, e.g. "next launch"
	arrow bool   // launcher rows render a trailing arrow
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
	rows := []settingRow{
		{kind: rowCycle, label: "Permission mode", value: c.agent.PermissionModeString()},
		{kind: rowToggleAttribution, label: "Co-authored-by trailer", value: boolOnOff(c.agent.AttributionEnabled())},
		{kind: rowToggleAutoScroll, label: "Auto-scroll", value: boolOnOff(c.agent.AutoScrollEnabled())},
	}
	rows = append(rows,
		settingRow{kind: rowToggleReduceMotion, label: "Reduce motion", value: boolOnOff(c.agent.ReduceMotionEnabled())},
		settingRow{kind: rowToggleMouseClicks, label: "Mouse clicks", value: boolOnOff(c.agent.MouseClicksEnabled()), note: "scroll & select always work"},
		settingRow{kind: rowToggleSubagents, label: "Subagents", value: boolOnOff(!c.agent.SubagentsDisabled()), note: "model delegation; /fork still works"},
		settingRow{kind: rowNumberSubagentConcurrency, label: "Subagent concurrency", value: strconv.Itoa(c.agent.SubagentConcurrency())},
		settingRow{kind: rowNumberSubagentDepth, label: "Subagent nesting depth", value: strconv.Itoa(c.agent.SubagentDepthLimit()), note: "1 = no nesting"},
		settingRow{kind: rowLaunchSubagentModel, label: "Subagent model", value: subagentModelValue(c.agent.SubagentModel()), arrow: true, note: "default for delegated tasks"},
		settingRow{kind: rowNumberSessionRetention, label: "Session retention", value: retentionValue(c.agent.SessionRetentionDays()), note: "days before old sessions sweep; 0 = keep forever"},
		settingRow{kind: rowLaunchModel, label: "Model", value: c.agent.Model(), arrow: true},
		settingRow{kind: rowLaunchAllocation, label: "Allocation", value: c.agent.Allocation(), arrow: true},
	)
	return rows
}

// filteredSettings returns the rows matching the current search filter
// (case-insensitive substring on the label).
func (c composer) filteredSettings() []settingRow {
	all := c.settingsItems()
	if c.settingsFilter == "" {
		return all
	}
	lower := strings.ToLower(c.settingsFilter)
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
func (c *composer) refreshSettingsRows() {
	c.settingsPicker.setRows(len(c.filteredSettings()), func(int) string { return "" })
}

// applySettingsFilter narrows the menu and returns to the top: the row under
// the cursor is not the row the user was on once the list changes.
func (c *composer) applySettingsFilter(filter string) {
	c.settingsFilter = filter
	c.settingsPicker.cursor = 0
	c.settingsPicker.scroll = 0
	c.refreshSettingsRows()
}

// settingsActivate applies the change for the given row, persisting to disk, and
// returns any follow-up the renderer must perform.
func (c *composer) settingsActivate(ctx context.Context, row settingRow) settingsAction {
	switch row.kind {
	case rowCycle:
		c.agent.CyclePermissionMode()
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
	case rowNumberSubagentConcurrency, rowNumberSubagentDepth, rowNumberSessionRetention:
		// Numeric rows open a type-in box instead of changing anything yet.
		c.settingsEditRow = row.kind
		c.settingsEditValue = ""
		c.searchFocused = false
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
		return "(inherit session)"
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

// settingsEditContext returns the label and current value of the numeric row
// being edited.
func (c composer) settingsEditContext() (label, current string) {
	switch c.settingsEditRow {
	case rowNumberSubagentConcurrency:
		return "Subagent concurrency", strconv.Itoa(c.agent.SubagentConcurrency())
	case rowNumberSessionRetention:
		return "Session retention (days)", retentionValue(c.agent.SessionRetentionDays())
	}
	return "Subagent nesting depth", strconv.Itoa(c.agent.SubagentDepthLimit())
}

// applySettingsEdit parses and applies the typed number, closing the box.
// Empty or invalid input keeps the current value.
func (c *composer) applySettingsEdit() {
	kind := c.settingsEditRow
	value := strings.TrimSpace(c.settingsEditValue)
	c.settingsEditRow = 0
	c.settingsEditValue = ""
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
	}
}

// settingsEditView renders the numeric type-in box shown in place of the menu
// while a number row is being edited.
func (c composer) settingsEditView(width int) string {
	label, current := c.settingsEditContext()
	var body strings.Builder
	body.WriteString("  " + label + dimStyle.Render("  (current "+current+")") + "\n")
	content := c.settingsEditValue + caretStyle.Render(" ")
	if c.settingsEditValue == "" {
		content = caretStyle.Render(" ") + dimStyle.Render("type a number, empty keeps "+current)
	}
	body.WriteString(searchBoxFocusedStyle.Width(width).Render(content) + "\n")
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
	var body strings.Builder
	body.WriteString(searchField(c.searchFocused, c.settingsFilter, "Search settings…", width) + "\n")

	rows := c.filteredSettings()
	if len(rows) == 0 {
		body.WriteString(dimStyle.Render("  no matches") + "\n")
		return panelView("Settings", body.String(), settingsHint(), width)
	}

	c.settingsPicker.writeRows(&body, settingsMaxRows(height), width, func(itemIdx int, selected bool) string {
		return settingRowLine(rows[itemIdx], selected && !c.searchFocused)
	}, nil)
	return panelView("Settings", body.String(), settingsHint(), width)
}

// settingRowLine renders one settings row, highlighted when selected.
func settingRowLine(it settingRow, selected bool) string {
	main := fmt.Sprintf("%-24s %s", it.label, it.value)
	if it.arrow {
		main += "  →"
	}
	line := "  " + main
	if selected {
		pad := max(24-utf8.RuneCountInString(it.label), 0)
		rest := strings.Repeat(" ", pad) + " " + it.value
		if it.arrow {
			rest += "  →"
		}
		line = boldStyle.Render("> ") + boldStyle.Underline(true).Render(it.label) + boldStyle.Render(rest)
	}
	if it.note != "" {
		line += dimStyle.Render("  (" + it.note + ")")
	}
	return line
}

// settingsHint is the key hint shown under the settings menu.
func settingsHint() string {
	return "type to filter · ↑/↓ move · enter change · esc close"
}

// trimLastRune drops the final UTF-8 rune of s, so backspace deletes a whole
// character rather than one byte of a multi-byte rune.
func trimLastRune(s string) string {
	if s == "" {
		return s
	}
	_, size := utf8.DecodeLastRuneInString(s)
	return s[:len(s)-size]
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
