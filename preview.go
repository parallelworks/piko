package code

import "github.com/charmbracelet/lipgloss"

// previewServiceName returns the banner name; \x1b[0m resets dim styling so "(Preview)" renders as bright green.
func previewServiceName() string {
	tag := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("2")).Render("(Preview)")
	return "Code \x1b[0m" + tag
}
