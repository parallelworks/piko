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

func (c *composer) clampSettingsCursor() {
	n := len(c.filteredSettings())
	if c.settingsCursor >= n {
		c.settingsCursor = n - 1
	}
	if c.settingsCursor < 0 {
		c.settingsCursor = 0
	}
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

// settingsView renders the settings menu as a full-width footer panel — rule,
// title, bordered search box, windowed rows, and the key hint.
func (c composer) settingsView(cursor, width, height int) string {
	var body strings.Builder
	body.WriteString(searchField(c.searchFocused, c.settingsFilter, width) + "\n")

	rows := c.filteredSettings()
	if len(rows) == 0 {
		body.WriteString(dimStyle.Render("  no matches") + "\n")
		return panelView("Settings", body.String(), settingsHint(c.searchFocused), width)
	}

	start, end := settingsWindow(cursor, len(rows), height)
	if start > 0 {
		body.WriteString(dimStyle.Render(fmt.Sprintf("  ↑ %d more", start)) + "\n")
	}
	for i := start; i < end; i++ {
		body.WriteString(settingRowLine(rows[i], !c.searchFocused && i == cursor) + "\n")
	}
	if end < len(rows) {
		body.WriteString(dimStyle.Render(fmt.Sprintf("  ↓ %d more", len(rows)-end)) + "\n")
	}
	return panelView("Settings", body.String(), settingsHint(c.searchFocused), width)
}

// settingRowLine renders one settings row, highlighted when selected.
func settingRowLine(it settingRow, selected bool) string {
	main := fmt.Sprintf("%-24s %s", it.label, it.value)
	if it.arrow {
		main += "  →"
	}
	line := "  " + main
	if selected {
		line = boldStyle.Render("> " + main)
	}
	if it.note != "" {
		line += dimStyle.Render("  (" + it.note + ")")
	}
	return line
}

// settingsWindow returns the [start,end) slice of rows to show so the panel fits
// the terminal height while keeping the cursor visible. The overhead accounts for
// the top rule, title, bordered search box, hint, status line, and any more-rows
// markers.
func settingsWindow(cursor, total, height int) (int, int) {
	maxRows := total
	if height > 0 {
		maxRows = max(height-14, 3)
	}
	if maxRows >= total {
		return 0, total
	}
	start := max(cursor-maxRows/2, 0)
	if start+maxRows > total {
		start = total - maxRows
	}
	return start, start + maxRows
}

// settingsHint is the key hint shown under the settings menu; it reflects
// whether the search box or the row list has focus.
func settingsHint(searchFocused bool) string {
	if searchFocused {
		return "type to filter · ↓/enter list · esc close"
	}
	return "↑/↓ move · enter/space change · ↑ search · esc close"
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
