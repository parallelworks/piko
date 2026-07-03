package tui

import "charm.land/lipgloss/v2"

var (
	boldStyle        = lipgloss.NewStyle().Bold(true)
	userPrefixStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("4"))
	aiPrefixStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("2"))
	toolNameStyle    = lipgloss.NewStyle().Bold(true)
	toolDotStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("4")) // blue status dot
	toolGutterStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	toolArgsStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	toolResultStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	errorStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
	dimStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	statusBarStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	jumpPillStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("15")).Background(lipgloss.Color("8"))
	askChipStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("15")).Background(lipgloss.Color("5")).Bold(true)
	slashCmdStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true)
	shellPrefixStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("5")).Bold(true) // magenta ! shell prompt
	successStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
)
