package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Reusable text-layout helpers for TUI views. These are width-driven and
// styling-agnostic so any view (not just /mcp) can wrap, indent, and truncate
// consistently against the terminal width.

// wrapText word-wraps text to the given display width, preserving existing
// newlines (paragraph breaks) and trimming the trailing padding lipgloss adds.
func wrapText(text string, width int) string {
	if width < 1 {
		width = 1
	}
	lines := strings.Split(lipgloss.NewStyle().Width(width).Render(text), "\n")
	for i, ln := range lines {
		lines[i] = strings.TrimRight(ln, " ")
	}
	return strings.Join(lines, "\n")
}

// indentLines prefixes every line of s with pad.
func indentLines(s, pad string) string {
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		lines[i] = pad + ln
	}
	return strings.Join(lines, "\n")
}

// truncateLine collapses s to one line and truncates it to at most max display
// cells (wide-rune and ANSI aware), including the ellipsis.
func truncateLine(s string, max int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if max < 1 {
		return ""
	}
	return ansi.Truncate(s, max, "…")
}

// clampLines limits s to maxLines, replacing the overflow with a dim "… N more"
// note so a tall view can never exceed the terminal height (which corrupts the
// bubbletea frame and leaves ghosts on resize).
func clampLines(s string, maxLines int) string {
	if maxLines < 1 {
		maxLines = 1
	}
	lines := strings.Split(s, "\n")
	if len(lines) <= maxLines {
		return s
	}
	kept := append(lines[:maxLines-1:maxLines-1],
		dimStyle.Render(fmt.Sprintf("  … %d more (resize terminal to see)", len(lines)-(maxLines-1))))
	return strings.Join(kept, "\n")
}

// shortenPath fits a path in width cells by cutting whole segments from its middle, keeping the last segment, which names the directory; only a last segment too long for that cuts the end.
func shortenPath(path string, width int) string {
	if ansi.StringWidth(path) <= width {
		return path
	}
	sep := string(filepath.Separator)
	i := strings.LastIndex(path, sep)
	if i <= 0 || i == len(path)-1 {
		return truncateLine(path, width)
	}
	tail := "…" + sep + path[i+1:]
	room := width - ansi.StringWidth(tail)
	if room < 0 {
		return truncateLine(path, width)
	}
	keep := ""
	for _, segment := range strings.SplitAfter(path[:i+1], sep) {
		if ansi.StringWidth(keep+segment) > room {
			break
		}
		keep += segment
	}
	return keep + tail
}
