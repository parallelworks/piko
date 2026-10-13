package tui

import "charm.land/lipgloss/v2"

// pickerPointer marks the highlighted row in the interactive pickers;
// pickerNoPointer keeps unselected rows aligned (both two columns wide).
const (
	pickerPointer   = "❯ "
	pickerNoPointer = "  "
)

var (
	boldStyle        = lipgloss.NewStyle().Bold(true)
	userPrefixStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("4"))
	aiPrefixStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("2"))
	toolNameStyle    = lipgloss.NewStyle().Bold(true)
	toolDotStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("4")) // blue status dot
	toolGutterStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	toolArgsStyle    = lipgloss.NewStyle() // header args share the label's color: one line, one weight
	toolResultStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	errorStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
	warnStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true) // yellow — non-fatal warnings
	dimStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	thinkingStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Italic(true)
	todoDoneStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Strikethrough(true) // label only; the tick stays unscored
	statusBarStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	jumpPillStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("15")).Background(lipgloss.Color("8"))
	slashCmdStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true)
	shellPrefixStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("5")).Bold(true) // magenta ! shell prompt
	successStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	goalStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("6")) // teal — a goal still working
	plainStyle       = lipgloss.NewStyle()                                 // identity: for pre-styled notice lines

	// Accent rule atop footer panels (settings, pickers) — matches the focused
	// search-box border so the panel edge reads clearly against the transcript.
	panelRuleStyle = accentStyle
	accentStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("12"))
	linkStyle      = accentStyle.Underline(true)

	remoteControlStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	shellsPillStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))

	centerSelectedStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(lipgloss.Color("12"))
	centerTabActiveStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("8"))
	centerNeedsYouStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	centerReadyStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	centerSearchPromptStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))
	centerDialogStyle       = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("12")).Padding(0, 1)

	// Full-width bordered search input shared by the footer pickers. Focused shows
	// an accent border matching the panel rule; blurred dims to signal that focus
	// has moved to the row list.
	searchBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("8")).
			Padding(0, 1)
	searchBoxFocusedStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(lipgloss.Color("12")).
				Padding(0, 1)

	// Border around a decided plan in the transcript: the same accent box as a
	// focused field, so it reads as the object the approval pane showed.
	planBoxStyle = searchBoxFocusedStyle
)
