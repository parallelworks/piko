package tui

import (
	"image/color"

	"charm.land/lipgloss/v2"
)

// pickerPointer marks the highlighted row in the interactive pickers;
// pickerNoPointer keeps unselected rows aligned (both two columns wide).
const (
	pickerPointer   = "❯ "
	pickerNoPointer = "  "
)

var (
	boldStyle        = lipgloss.NewStyle().Bold(true)
	toolNameStyle    = lipgloss.NewStyle().Bold(true)
	toolDotStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("4")) // blue status dot
	stepDotStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("6")) // cyan, like auto mode
	toolArgsStyle    = lipgloss.NewStyle()                                 // header args share the label's color: one line, one weight
	errorStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	warnStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("3")) // yellow — non-fatal warnings
	jumpPillStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("15")).Background(lipgloss.Color("8"))
	slashCmdStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true)
	shellPrefixStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("5")).Bold(true) // magenta ! shell prompt
	mergedStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("5"))            // magenta, GitHub's merged purple
	successStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	removedStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	goalStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("6")) // teal — a goal still working
	plainStyle       = lipgloss.NewStyle()                                 // identity: for pre-styled notice lines

	// Accent rule atop footer panels (settings, pickers) — matches the focused
	// search-box border so the panel edge reads clearly against the transcript.
	panelRuleStyle = accentStyle
	accentStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("12"))
	linkStyle      = accentStyle.Underline(true)

	remoteControlStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	shellsPillStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	tabActiveStyle     = centerSelectedStyle
	selectedRowStyle   = accentStyle
	panelTitleStyle    = accentStyle.Bold(true)
	groupHeadingStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)

	centerSelectedStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(lipgloss.Color("12"))
	centerNeedsYouStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	centerReadyStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	centerSearchPromptStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))
	centerDialogStyle       = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("12")).Padding(0, 1)

	dangerBoxStyle = centerDialogStyle.BorderForeground(lipgloss.Color("1"))

	// Full-width bordered search input shared by the footer pickers. Focused shows
	// an accent border matching the panel rule; blurred (searchBoxStyle) dims to
	// signal that focus has moved to the row list.
	searchBoxFocusedStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(lipgloss.Color("12")).
				Padding(0, 1)

	// Border around a decided plan in the transcript: the same accent box as a
	// focused field, so it reads as the object the approval pane showed.
	planBoxStyle = searchBoxFocusedStyle

	// Secondary text, in the muted color DetectColorScheme derives from the terminal's own colors.
	dimStyle, toolGutterStyle, toolResultStyle, statusBarStyle    lipgloss.Style
	thinkingStyle, todoDoneStyle, searchBoxStyle, signInCodeStyle lipgloss.Style
	mutedFg                                                       color.Color
)

func init() { setMutedColor(nil) }

// setMutedColor styles secondary text in c, or faint when the terminal's colors are unknown.
// Never ANSI bright black: palettes like Solarized make it the background color.
func setMutedColor(c color.Color) {
	text, border := lipgloss.NewStyle().Faint(true), lipgloss.Color("8") // a border can't be faint
	if c != nil {
		text, border = lipgloss.NewStyle().Foreground(mutedInk{}), mutedInk{}
	}
	mutedFg = c
	dimStyle, toolGutterStyle, toolResultStyle, statusBarStyle = text, text, text, text
	thinkingStyle = text.Italic(true)
	todoDoneStyle = text.Strikethrough(true) // label only; the tick stays unscored
	searchBoxStyle = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).Padding(0, 1)
	signInCodeStyle = searchBoxStyle.Inherit(accentStyle).Bold(true).Padding(0, 2)
}

// mutedInk is the muted color as of each render, so a style copied before a theme change, such as a notice's, follows it.
type mutedInk struct{}

func (mutedInk) RGBA() (r, g, b, a uint32) {
	if mutedFg == nil {
		return color.Gray{Y: 0x80}.RGBA() // mid gray reads on black and on white
	}
	return mutedFg.RGBA()
}

// rowMarker is a list row's cursor marker, blank on the other rows to keep them aligned.
func rowMarker(selected bool) string {
	if selected {
		return selectedRowStyle.Render(pickerPointer)
	}
	return pickerNoPointer
}

// rowText is a list row's main text, lit on the selected row.
func rowText(text string, selected bool) string {
	if selected {
		return selectedRowStyle.Render(text)
	}
	return text
}

// listRow is a list row's marker and main text, lit on the selected row; any detail goes after it.
func listRow(text string, selected bool) string {
	return rowMarker(selected) + rowText(text, selected)
}
