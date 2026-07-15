package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
)

type settingKind int

const (
	rowCycle settingKind = iota
	rowToggleAttribution
	rowToggleAutoScroll
	rowToggleReduceMotion
	rowLaunchModel
	rowLaunchAllocation
)

// settingsAction tells the renderer what follow-up only it can do after a row is
// activated: open a picker, or sync live full-screen state.
type settingsAction int

const (
	settingsHandled settingsAction = iota
	settingsOpenModel
	settingsOpenAllocation
	settingsSyncFollow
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
// filter, clamping the cursor into range.
func (c *composer) refreshSettingsRows() {
	rows := c.filteredSettings()
	c.settingsPicker.cursor = 0
	c.settingsPicker.scroll = 0
	c.settingsPicker.setRows(len(rows), func(int) string { return "" })
}

// settingsActivate applies the change for the given row, persisting to disk, and
// returns any follow-up the renderer must perform.
func (c *composer) settingsActivate(row settingRow) settingsAction {
	switch row.kind {
	case rowCycle:
		c.agent.CyclePermissionMode()
	case rowToggleAttribution:
		c.agent.SetAttribution(!c.agent.AttributionEnabled())
	case rowToggleAutoScroll:
		c.agent.SetAutoScroll(!c.agent.AutoScrollEnabled())
		return settingsSyncFollow
	case rowToggleReduceMotion:
		enabled := !c.agent.ReduceMotionEnabled()
		c.agent.SetReduceMotion(enabled)
		c.reduceMotion = enabled
	case rowLaunchModel:
		c.pickerReturn = stateSettings
		return settingsOpenModel
	case rowLaunchAllocation:
		c.pickerReturn = stateSettings
		return settingsOpenAllocation
	}
	return settingsHandled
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
		pad := 24 - utf8.RuneCountInString(it.label)
		if pad < 0 {
			pad = 0
		}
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
