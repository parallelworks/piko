package tui

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
)

// activityStyle colors the animated status word so it reads as "working".
var activityStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("13"))

// activityWords are the whimsical present-participle status words shown while
// the agent works; one is picked per turn.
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

// randomActivityWord picks the status word for a turn. Chosen once when the
// turn starts and held until it ends.
func randomActivityWord() string {
	return activityWords[rand.IntN(len(activityWords))]
}

// staticActivityGlyph replaces the animated spinner when reduce-motion is on.
var staticActivityGlyph = lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Render("●") + " "

// renderActivity builds the animated "it's working" line: spinner, status
// word, elapsed seconds, ↑/↓ token counts, and an interrupt hint. When
// reduceMotion is set the spinner frame is a static glyph instead of the
// animated one.
func renderActivity(spinner string, reduceMotion bool, start time.Time, word string, in, out int64, queued int, interruptKey string) string {
	if word == "" {
		word = activityWords[0]
	}
	if reduceMotion {
		spinner = staticActivityGlyph
	}
	line := spinner + activityStyle.Render(word) + activityStyle.Render("…")
	var meta []string
	if !start.IsZero() {
		meta = append(meta, time.Since(start).Truncate(time.Second).String())
	}
	if in > 0 || out > 0 {
		meta = append(meta, fmt.Sprintf("↑%s ↓%s tokens", compactCount(in), compactCount(out)))
	}
	if queued > 0 {
		meta = append(meta, fmt.Sprintf("%d queued", queued))
	}
	if interruptKey != "" {
		meta = append(meta, interruptKey+" to interrupt")
	}
	if len(meta) == 0 {
		return line
	}
	return line + dimStyle.Render("  ("+strings.Join(meta, " · ")+")")
}

// renderShellActivity is the spinner line shown while a `!` shell command runs.
func renderShellActivity(spinner string, start time.Time, command string) string {
	line := spinner + shellPrefixStyle.Render("!") + " " + command
	var meta []string
	if !start.IsZero() {
		meta = append(meta, time.Since(start).Truncate(time.Second).String())
	}
	meta = append(meta, "esc to interrupt")
	return line + dimStyle.Render("  ("+strings.Join(meta, " · ")+")")
}

// shellHintLine is the shell-mode hint shown below the input while a `!`
// shortcut is being typed, in place of the permission indicator.
func shellHintLine() string {
	return shellPrefixStyle.Render("! shell mode") +
		dimStyle.Render("  enter runs it locally; output is added to the conversation")
}

// compactCount formats a token count compactly: 512, 1.2k, 3.4M.
func compactCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}
