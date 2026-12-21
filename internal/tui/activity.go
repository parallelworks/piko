package tui

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const activityWordMinWidth = 16

// activityStyle colors the animated status word so it reads as "working".
var activityStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("13"))

// activityWords are the whimsical present-participle status words shown while
// the agent works; one is picked per turn.
var activityWords = []string{
	"Thinking", "Cogitating", "Pondering", "Percolating", "Ruminating",
	"Noodling", "Conjuring", "Simmering", "Marinating", "Tinkering",
	"Brewing", "Wrangling", "Spelunking",
	"Puttering", "Composing", "Synthesizing", "Deliberating", "Mulling",
	"Contemplating", "Vibing", "Whittling", "Formulating",
	"Hatching", "Herding", "Ideating", "Manifesting", "Moseying",
	"Musing", "Percussing", "Reticulating", "Schlepping", "Stewing",
	"Transmuting", "Wibbling", "Crunching", "Cooking",
	"Sautéing", "Braising", "Roasting", "Baking", "Whisking",
	"Kneading", "Basting", "Searing", "Flambéing", "Caramelizing",
	"Julienning", "Blanching", "Glazing", "Proofing",
	"Deglazing", "Seasoning", "Fermenting", "Grilling", "Toasting",
	"Salting", "Peppering", "Steaming", "Dicing",
	"Zesting", "Plating", "Emulsifying", "Tempering",
	"Brining", "Infusing", "Drizzling", "Broiling",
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
func (s *agentSession) renderActivity(spinner string, reduceMotion bool, word string, in, out int64, interruptKey, todoHint string, width int) string {
	if word == "" {
		word = activityWords[0]
	}
	if reduceMotion {
		spinner = staticActivityGlyph
	}
	var meta []string
	waitingForUsageLimit := s.waitingForUsageLimit && !s.stopping()
	if waitingForUsageLimit {
		if s.id == rootSessionID {
			meta = append(meta, "/retry to resume now")
		}
	} else {
		if start := s.activityStart(); !start.IsZero() {
			meta = append(meta, time.Since(start).Truncate(time.Second).String())
		}
		if in > 0 || out > 0 {
			meta = append(meta, fmt.Sprintf("↑%s ↓%s tokens", compactCount(in), compactCount(out)))
		}
	}
	if queued := s.pendingCount(); queued > 0 {
		meta = append(meta, fmt.Sprintf("%d queued", queued))
	}
	if interruptKey != "" {
		meta = append(meta, interruptKey+" to interrupt")
	}
	if todoHint != "" {
		meta = append(meta, todoHint)
	}
	var hints string
	if len(meta) > 0 {
		hints = dimStyle.Render("  (" + strings.Join(meta, " · ") + ")")
	}
	if waitingForUsageLimit {
		return warnStyle.Render("⏸ Waiting for usage limit reset") + hints
	}
	room := max(width-lipgloss.Width(spinner)-lipgloss.Width("…")-lipgloss.Width(hints), activityWordMinWidth)
	return spinner + activityStyle.Render(ansi.Truncate(word, room, "")) + activityStyle.Render("…") + hints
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
