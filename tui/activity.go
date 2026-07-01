package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
)

// activityStyle colors the animated status word so it reads as "working".
var activityStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("13"))

// activityWords are the whimsical present-participle status words shown while
// the agent works, rotating over the course of a turn.
var activityWords = []string{
	"Thinking", "Cogitating", "Pondering", "Percolating", "Ruminating",
	"Noodling", "Conjuring", "Simmering", "Marinating", "Tinkering",
	"Scheming", "Brewing", "Wrangling", "Finagling", "Spelunking",
	"Puttering", "Composing", "Synthesizing", "Deliberating", "Mulling",
	"Contemplating", "Vibing", "Whittling", "Concocting", "Formulating",
	"Hatching", "Herding", "Ideating", "Manifesting", "Moseying",
	"Musing", "Percussing", "Reticulating", "Schlepping", "Stewing",
	"Transmuting", "Wibbling", "Crunching", "Forging", "Cooking",
}

// activityWord returns the status word for a turn, rotating roughly every few
// seconds. seed varies the starting word so consecutive turns differ.
func activityWord(start time.Time, seed int) string {
	if seed < 0 {
		seed = -seed
	}
	idx := seed
	if !start.IsZero() {
		idx += int(time.Since(start).Seconds()) / 3
	}
	return activityWords[idx%len(activityWords)]
}

// renderActivity builds the animated "it's working" line: spinner, rotating
// word, elapsed seconds, ↑/↓ token counts, and an interrupt hint. Shared by the
// inline and full-screen renderers.
func renderActivity(spinner string, start time.Time, seed int, in, out int64, queued int) string {
	line := spinner + activityStyle.Render(activityWord(start, seed)) + activityStyle.Render("…")
	var meta []string
	if !start.IsZero() {
		meta = append(meta, fmt.Sprintf("%ds", int(time.Since(start).Seconds())))
	}
	if in > 0 || out > 0 {
		meta = append(meta, fmt.Sprintf("↑%s ↓%s tokens", compactCount(in), compactCount(out)))
	}
	if queued > 0 {
		meta = append(meta, fmt.Sprintf("%d queued", queued))
	}
	meta = append(meta, "esc to interrupt")
	return line + dimStyle.Render("  ("+strings.Join(meta, " · ")+")")
}

// compactCount formats a token count compactly: 512, 1.2k, 3.4M.
func compactCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}
