package code

import "github.com/charmbracelet/lipgloss"

// previewServiceName is the banner service name for pw code: "Code" followed by
// a green "(Preview)" tag. The \x1b[0m resets the banner's dim styling so the
// tag renders as bright green rather than dimmed.
func previewServiceName() string {
	tag := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("2")).Render("(Preview)")
	return "Code \x1b[0m" + tag
}
