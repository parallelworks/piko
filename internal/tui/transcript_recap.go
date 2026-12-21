package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

const recapLabel = "recap:"

type recapItem struct {
	text string
}

func (r *recapItem) render(width int) []string {
	lines := strings.Split(ansi.Wrap(recapLabel+" "+r.text, max(width-2, 1), ""), "\n")
	textStyle := dimStyle.Italic(true)
	out := make([]string, len(lines))
	for i, line := range lines {
		if i == 0 {
			rest := strings.TrimPrefix(strings.TrimPrefix(line, recapLabel), " ")
			out[i] = dimStyle.Render("※ ") + dimStyle.Bold(true).Render(recapLabel) + " " + textStyle.Render(rest)
			continue
		}
		out[i] = "  " + textStyle.Render(line)
	}
	return out
}
